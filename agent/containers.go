package main

// 컨테이너 점검: 도커 소켓이나 docker 그룹 없이, 도커가 디스크에 둔 컨테이너 파일을 읽기만 합니다.
//
// 권한: systemd 서비스에 CAP_DAC_READ_SEARCH(모든 파일 읽기) 하나만 줍니다.
//       쓰기·실행·컨테이너 조작은 못 합니다. (docker 그룹은 컨테이너를 띄워 root가 될 수 있어 쓰지 않음)
// 읽는 것: 컨테이너 설정(이름·이미지), 레이어 안의 패키지 목록 파일
//         (dpkg status, apk installed, node_modules/*/package.json, Python *.dist-info/METADATA)

import (
	"bufio"
	"bytes"
	"encoding/json"
	"io"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strings"
)

type CPackage = Package

// 겹쳐진 레이어(위가 먼저)를 하나의 파일 시스템처럼 읽기
type layered struct{ dirs []string }

func isWhiteout(fi os.FileInfo) bool { return fi.Mode()&os.ModeCharDevice != 0 }

// 경로를 레이어에서 찾고, 컨테이너 안 심볼릭 링크는 컨테이너 기준으로 따라감
func (l *layered) lstat(rel string) (string, os.FileInfo, bool) {
	for _, d := range l.dirs {
		p := filepath.Join(d, rel)
		fi, err := os.Lstat(p)
		if err == nil {
			if isWhiteout(fi) {
				return "", nil, false
			}
			return p, fi, true
		}
	}
	return "", nil, false
}

func (l *layered) resolve(rel string) (string, os.FileInfo, bool) {
	for i := 0; i < 8; i++ {
		p, fi, ok := l.lstat(rel)
		if !ok {
			return "", nil, false
		}
		if fi.Mode()&os.ModeSymlink == 0 {
			return p, fi, true
		}
		t, err := os.Readlink(p)
		if err != nil {
			return "", nil, false
		}
		if path.IsAbs(t) {
			rel = path.Clean(t)
		} else {
			rel = path.Clean(path.Join(path.Dir(rel), t))
		}
	}
	return "", nil, false
}

func (l *layered) read(rel string, max int64) ([]byte, bool) {
	p, fi, ok := l.resolve(rel)
	if !ok || !fi.Mode().IsRegular() {
		return nil, false
	}
	f, err := os.Open(p)
	if err != nil {
		return nil, false
	}
	defer f.Close()
	b, err := io.ReadAll(io.LimitReader(f, max))
	return b, err == nil
}

// 디렉터리 내용(레이어 합집합, 지워진 것 제외). 심볼릭 링크 디렉터리는 따라가지 않음
func (l *layered) list(rel string) []os.FileInfo {
	seen := map[string]bool{}
	var out []os.FileInfo
	for _, d := range l.dirs {
		ents, err := os.ReadDir(filepath.Join(d, rel))
		if err != nil {
			continue
		}
		for _, e := range ents {
			if seen[e.Name()] {
				continue
			}
			seen[e.Name()] = true
			fi, err := e.Info()
			if err != nil || isWhiteout(fi) || strings.HasPrefix(e.Name(), ".wh.") {
				continue
			}
			out = append(out, fi)
		}
	}
	return out
}

func osOf(l *layered) OSInfo {
	b, ok := l.read("/etc/os-release", 64<<10)
	if !ok {
		b, _ = l.read("/usr/lib/os-release", 64<<10)
	}
	m := parseOSRelease(string(b))
	return OSInfo{ID: m["ID"], VersionID: m["VERSION_ID"], Pretty: m["PRETTY_NAME"]}
}

func parseOSRelease(s string) map[string]string {
	m := map[string]string{}
	for _, line := range strings.Split(s, "\n") {
		k, v, ok := strings.Cut(strings.TrimSpace(line), "=")
		if ok {
			m[k] = strings.Trim(v, `"'`)
		}
	}
	return m
}

func parseDpkg(b []byte, needStatus bool) []CPackage {
	var out []CPackage
	for _, para := range strings.Split(string(b), "\n\n") {
		f := map[string]string{}
		for _, line := range strings.Split(para, "\n") {
			if k, v, ok := strings.Cut(line, ": "); ok && !strings.HasPrefix(line, " ") {
				f[k] = v
			}
		}
		if f["Package"] == "" || f["Version"] == "" {
			continue
		}
		if needStatus && !strings.HasSuffix(f["Status"], " installed") {
			continue
		}
		p := CPackage{Type: "deb", Name: f["Package"], Version: f["Version"]}
		if s := strings.Fields(f["Source"]); len(s) > 0 && s[0] != p.Name {
			p.Source = s[0]
		}
		out = append(out, p)
	}
	return out
}

func parseApk(b []byte) []CPackage {
	var out []CPackage
	var cur CPackage
	flush := func() {
		if cur.Name != "" && cur.Version != "" {
			cur.Type = "apk"
			out = append(out, cur)
		}
		cur = CPackage{}
	}
	sc := bufio.NewScanner(bytes.NewReader(b))
	sc.Buffer(make([]byte, 1<<20), 1<<20)
	for sc.Scan() {
		t := sc.Text()
		switch {
		case t == "":
			flush()
		case strings.HasPrefix(t, "P:"):
			cur.Name = t[2:]
		case strings.HasPrefix(t, "V:"):
			cur.Version = t[2:]
		case strings.HasPrefix(t, "o:"):
			cur.Source = t[2:]
		}
	}
	flush()
	return out
}

// 운영체제 패키지 (deb, apk). rpm 기반 이미지는 아직 읽지 않음
func osPackages(l *layered) ([]CPackage, string) {
	var out []CPackage
	if b, ok := l.read("/var/lib/dpkg/status", 64<<20); ok {
		out = append(out, parseDpkg(b, true)...)
	}
	for _, fi := range l.list("/var/lib/dpkg/status.d") { // distroless
		if b, ok := l.read("/var/lib/dpkg/status.d/"+fi.Name(), 1<<20); ok && !strings.HasSuffix(fi.Name(), ".md5sums") {
			out = append(out, parseDpkg(b, false)...)
		}
	}
	if b, ok := l.read("/lib/apk/db/installed", 64<<20); ok {
		out = append(out, parseApk(b)...)
	}
	note := ""
	if len(out) == 0 {
		if _, _, ok := l.resolve("/var/lib/rpm"); ok {
			note = "rpm 기반 이미지라 OS 패키지는 아직 읽지 못함"
		}
	}
	return out, note
}

var skipDirs = map[string]bool{"/proc": true, "/sys": true, "/dev": true, "/run": true, "/tmp": true, "/var/cache": true, "/var/log": true,
	"/usr/share/doc": true, "/usr/share/man": true, "/usr/share/locale": true, "/usr/include": true, "/boot": true, "/var/lib/dpkg": true, "/var/lib/apt": true}

// 앱 패키지 (npm, PyPI): 파일 시스템을 훑어 node_modules 와 site-packages 를 찾음
func appPackages(l *layered) []CPackage {
	seen := map[string]bool{}
	var out []CPackage
	add := func(t, n, v string) {
		k := t + "|" + n + "|" + v
		if n == "" || v == "" || seen[k] || len(out) >= 20000 {
			return
		}
		seen[k] = true
		out = append(out, CPackage{Type: t, Name: n, Version: v})
	}
	budget := 300000 // 훑을 디렉터리 수 상한
	var npmDir func(dir string)
	npmDir = func(dir string) { // dir = .../node_modules
		for _, fi := range l.list(dir) {
			if !fi.IsDir() || strings.HasPrefix(fi.Name(), ".") {
				continue
			}
			pkgs := []string{dir + "/" + fi.Name()}
			if strings.HasPrefix(fi.Name(), "@") {
				pkgs = nil
				for _, s := range l.list(dir + "/" + fi.Name()) {
					if s.IsDir() {
						pkgs = append(pkgs, dir+"/"+fi.Name()+"/"+s.Name())
					}
				}
			}
			for _, pd := range pkgs {
				if b, ok := l.read(pd+"/package.json", 2<<20); ok {
					var pj struct{ Name, Version string }
					if json.Unmarshal(b, &pj) == nil {
						add("npm", pj.Name, pj.Version)
					}
				}
				budget--
				if budget > 0 {
					if _, fi, ok := l.lstat(pd + "/node_modules"); ok && fi.IsDir() {
						npmDir(pd + "/node_modules")
					}
				}
			}
		}
	}
	pyDir := func(dir string) {
		for _, fi := range l.list(dir) {
			n := fi.Name()
			var meta string
			switch {
			case strings.HasSuffix(n, ".dist-info"):
				meta = dir + "/" + n + "/METADATA"
			case strings.HasSuffix(n, ".egg-info") && fi.IsDir():
				meta = dir + "/" + n + "/PKG-INFO"
			case strings.HasSuffix(n, ".egg-info"):
				meta = dir + "/" + n
			default:
				continue
			}
			b, ok := l.read(meta, 256<<10)
			if !ok {
				continue
			}
			var name, ver string
			for _, line := range strings.Split(string(b), "\n") {
				if line == "" || line == "\r" {
					break
				}
				if v, ok := strings.CutPrefix(line, "Name: "); ok {
					name = strings.TrimSpace(v)
				} else if v, ok := strings.CutPrefix(line, "Version: "); ok {
					ver = strings.TrimSpace(v)
				}
			}
			add("pypi", name, ver)
		}
	}
	var walk func(dir string)
	walk = func(dir string) {
		if budget <= 0 {
			return
		}
		budget--
		for _, fi := range l.list(dir) {
			if !fi.IsDir() {
				continue
			}
			p := path.Join(dir, fi.Name())
			switch {
			case skipDirs[p]:
			case fi.Name() == "node_modules":
				npmDir(p)
			case fi.Name() == "site-packages" || fi.Name() == "dist-packages":
				pyDir(p)
			default:
				walk(p)
			}
		}
	}
	walk("/")
	return out
}

// ---- 도커 디스크 구조 읽기 ----

type ctrConfig struct {
	ID     string `json:"ID"`
	Name   string `json:"Name"`
	Image  string `json:"Image"`
	Driver string `json:"Driver"`
	Config struct {
		Image string `json:"Image"`
	} `json:"Config"`
	State struct {
		Running bool `json:"Running"`
	} `json:"State"`
}

// 컨테이너의 레이어 디렉터리 목록 (위가 먼저)
func layerDirs(root string, c *ctrConfig) []string {
	if c.Driver == "overlay2" {
		b, err := os.ReadFile(filepath.Join(root, "image/overlay2/layerdb/mounts", c.ID, "mount-id"))
		if err == nil {
			base := filepath.Join(root, "overlay2", strings.TrimSpace(string(b)))
			dirs := []string{filepath.Join(base, "diff")}
			if lb, err := os.ReadFile(filepath.Join(base, "lower")); err == nil {
				for _, s := range strings.Split(strings.TrimSpace(string(lb)), ":") {
					if t, err := os.Readlink(filepath.Join(root, "overlay2", s)); err == nil {
						dirs = append(dirs, filepath.Clean(filepath.Join(root, "overlay2", "l", t)))
					}
				}
			}
			return dirs
		}
	}
	// 도커 29부터 기본인 containerd 저장 방식(overlayfs): 실행 중인 컨테이너의 루트만 읽을 수 있음
	for _, p := range []string{filepath.Join(root, "rootfs", c.Driver, c.ID), filepath.Join(root, "rootfs", "overlayfs", c.ID),
		"/run/containerd/io.containerd.runtime.v2.task/moby/" + c.ID + "/rootfs"} {
		if fi, err := os.Stat(p); err == nil && fi.IsDir() {
			return []string{p}
		}
	}
	return nil
}

func collectContainers(root string) ([]Image, []Container, string) {
	ents, err := os.ReadDir(filepath.Join(root, "containers"))
	if err != nil {
		if os.IsPermission(err) {
			return nil, nil, "도커 폴더를 읽을 권한이 없어 컨테이너 점검을 건너뜀 (systemd 서비스로 실행해야 함)"
		}
		return nil, nil, "도커 폴더(" + root + ")가 없어 컨테이너 점검을 건너뜀"
	}
	var cs []Container
	var notes []string
	for _, e := range ents {
		b, err := os.ReadFile(filepath.Join(root, "containers", e.Name(), "config.v2.json"))
		if err != nil {
			continue
		}
		var c ctrConfig
		if json.Unmarshal(b, &c) != nil || c.ID == "" {
			continue
		}
		ct := Container{ID: c.ID[:12], Name: strings.TrimPrefix(c.Name, "/"), Image: c.Config.Image, ImageID: c.Image, State: "stopped", Packages: []Package{}}
		if c.State.Running {
			ct.State = "running"
		}
		dirs := layerDirs(root, &c)
		if c.State.Running && dirs != nil && c.Driver != "overlay2" {
			if ents, err := os.ReadDir(dirs[0]); err != nil || len(ents) == 0 {
				dirs = nil // 마운트가 보이지 않음
			}
		}
		if dirs == nil {
			ct.Note = "이 컨테이너의 파일을 읽지 못함"
			if !c.State.Running {
				ct.Note += " (멈춘 컨테이너. 도커의 containerd 저장 방식에서는 실행 중인 컨테이너만 읽음)"
			}
		} else {
			l := &layered{dirs: dirs}
			oi := osOf(l)
			ct.OS = &oi
			pk, note := osPackages(l)
			ct.Packages = append(append([]Package{}, pk...), appPackages(l)...)
			ct.Note = note
			sort.Slice(ct.Packages, func(i, j int) bool {
				a, b := ct.Packages[i], ct.Packages[j]
				if a.Type != b.Type {
					return a.Type < b.Type
				}
				if a.Name != b.Name {
					return a.Name < b.Name
				}
				return a.Version < b.Version
			})
		}
		cs = append(cs, ct)
	}
	sort.Slice(cs, func(i, j int) bool { return cs[i].Name < cs[j].Name })
	// 이미지 이름 목록 (repositories.json)
	var imgs []Image
	if b, err := os.ReadFile(filepath.Join(root, "image/overlay2/repositories.json")); err == nil {
		var r struct{ Repositories map[string]map[string]string }
		if json.Unmarshal(b, &r) == nil {
			for _, m := range r.Repositories {
				for ref, id := range m {
					if !strings.Contains(ref, "@sha256:") {
						imgs = append(imgs, Image{Ref: ref, ID: id})
					}
				}
			}
		}
	}
	if len(imgs) == 0 { // containerd 저장 방식: 컨테이너가 쓰는 이미지 이름만
		seen := map[string]bool{}
		for _, c := range cs {
			if !seen[c.Image] {
				seen[c.Image] = true
				imgs = append(imgs, Image{Ref: c.Image, ID: c.ImageID})
			}
		}
	}
	sort.Slice(imgs, func(i, j int) bool { return imgs[i].Ref < imgs[j].Ref })
	return imgs, cs, strings.Join(notes, "; ")
}
