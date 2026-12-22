package main

// 수집: 이 서버에 설치된 패키지 목록과 OS 정보를 읽기만 합니다. 아무것도 바꾸지 않습니다.

import (
	"bufio"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net"
	"net/http"
	"os"
	"os/exec"
	"runtime"
	"sort"
	"strings"
	"time"
)

type Package struct {
	Type    string `json:"type"` // deb | rpm | apk
	Name    string `json:"name"`
	Version string `json:"version"`
	Source  string `json:"source,omitempty"`
}

type Image struct {
	Ref string `json:"ref"`
	ID  string `json:"id"`
}

type Container struct {
	Image string `json:"image"`
}

type OSInfo struct {
	ID        string `json:"id"`
	VersionID string `json:"versionId"`
	Pretty    string `json:"pretty"`
	Kernel    string `json:"kernel"`
	Arch      string `json:"arch"`
}

type Report struct {
	AgentVersion string      `json:"agentVersion"`
	Hostname     string      `json:"hostname"`
	MachineID    string      `json:"machineId"`
	CollectedAt  string      `json:"collectedAt"`
	OS           OSInfo      `json:"os"`
	Packages     []Package   `json:"packages"`
	Images       []Image     `json:"images"`
	Containers   []Container `json:"containers"`
	Notes        []string    `json:"notes,omitempty"`
}

func readOSRelease() map[string]string {
	kv := map[string]string{}
	for _, p := range []string{"/etc/os-release", "/usr/lib/os-release"} {
		b, err := os.ReadFile(p)
		if err != nil {
			continue
		}
		for _, line := range strings.Split(string(b), "\n") {
			k, v, ok := strings.Cut(line, "=")
			if ok {
				kv[strings.TrimSpace(k)] = strings.Trim(strings.TrimSpace(v), `"'`)
			}
		}
		break
	}
	return kv
}

func kernel() string {
	b, _ := os.ReadFile("/proc/sys/kernel/osrelease")
	return strings.TrimSpace(string(b))
}

// 머신 ID는 원본 대신 해시 앞 16자리만 보냅니다.
func machineID() string {
	b, err := os.ReadFile("/etc/machine-id")
	if err != nil {
		return ""
	}
	h := sha256.Sum256([]byte(strings.TrimSpace(string(b))))
	return hex.EncodeToString(h[:])[:16]
}

func run(name string, args ...string) (string, bool) {
	if _, err := exec.LookPath(name); err != nil {
		return "", false
	}
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, name, args...).Output()
	return string(out), err == nil
}

func collectPackages() []Package {
	var pkgs []Package
	if out, ok := run("dpkg-query", "-W", "-f=${db:Status-Status}\t${Package}\t${Version}\t${source:Package}\n"); ok {
		for _, l := range strings.Split(out, "\n") {
			f := strings.Split(l, "\t")
			if len(f) >= 3 && f[0] == "installed" {
				p := Package{Type: "deb", Name: f[1], Version: f[2]}
				if len(f) > 3 && f[3] != f[1] {
					p.Source = f[3]
				}
				pkgs = append(pkgs, p)
			}
		}
	}
	if out, ok := run("rpm", "-qa", "--qf", "%{NAME}\t%{EPOCHNUM}:%{VERSION}-%{RELEASE}\t%{SOURCERPM}\n"); ok {
		for _, l := range strings.Split(out, "\n") {
			f := strings.Split(l, "\t")
			if len(f) >= 2 && f[0] != "" {
				p := Package{Type: "rpm", Name: f[0], Version: strings.TrimPrefix(f[1], "0:")}
				if len(f) > 2 {
					p.Source = f[2]
				}
				pkgs = append(pkgs, p)
			}
		}
	}
	if f, err := os.Open("/lib/apk/db/installed"); err == nil {
		defer f.Close()
		var cur Package
		flush := func() {
			if cur.Name != "" {
				cur.Type = "apk"
				pkgs = append(pkgs, cur)
			}
			cur = Package{}
		}
		sc := bufio.NewScanner(f)
		sc.Buffer(make([]byte, 1024*1024), 1024*1024)
		for sc.Scan() {
			l := sc.Text()
			switch {
			case l == "":
				flush()
			case strings.HasPrefix(l, "P:"):
				cur.Name = l[2:]
			case strings.HasPrefix(l, "V:"):
				cur.Version = l[2:]
			case strings.HasPrefix(l, "o:"):
				cur.Source = l[2:]
			}
		}
		flush()
	}
	sort.Slice(pkgs, func(i, j int) bool {
		if pkgs[i].Name != pkgs[j].Name {
			return pkgs[i].Name < pkgs[j].Name
		}
		return pkgs[i].Version < pkgs[j].Version
	})
	return pkgs
}

// 도커: CLI 없이 도커 소켓 API로 이미지·컨테이너 이름만 읽습니다 (설정에서 켰을 때만).
func collectDocker(sock string) ([]Image, []Container, string) {
	if _, err := os.Stat(sock); err != nil {
		return nil, nil, "도커 소켓이 없어 도커 점검을 건너뜀"
	}
	cl := &http.Client{Timeout: 20 * time.Second, Transport: &http.Transport{
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			return (&net.Dialer{}).DialContext(ctx, "unix", sock)
		},
	}}
	var imgs []struct {
		ID       string   `json:"Id"`
		RepoTags []string `json:"RepoTags"`
	}
	var ctrs []struct {
		Image string `json:"Image"`
	}
	if err := getJSON(cl, "http://docker/images/json", &imgs); err != nil {
		return nil, nil, "도커 소켓에 접근하지 못함 (docker 그룹 권한 필요): " + err.Error()
	}
	_ = getJSON(cl, "http://docker/containers/json", &ctrs)
	var outI []Image
	for _, im := range imgs {
		for _, t := range im.RepoTags {
			if !strings.Contains(t, "<none>") {
				outI = append(outI, Image{Ref: t, ID: im.ID})
			}
		}
	}
	var outC []Container
	for _, c := range ctrs {
		outC = append(outC, Container{Image: c.Image})
	}
	sort.Slice(outI, func(i, j int) bool { return outI[i].Ref < outI[j].Ref })
	sort.Slice(outC, func(i, j int) bool { return outC[i].Image < outC[j].Image })
	return outI, outC, ""
}

func getJSON(cl *http.Client, url string, v any) error {
	res, err := cl.Get(url)
	if err != nil {
		return err
	}
	defer res.Body.Close()
	if res.StatusCode != 200 {
		return &httpErr{res.StatusCode}
	}
	return json.NewDecoder(res.Body).Decode(v)
}

type httpErr struct{ code int }

func (e *httpErr) Error() string { return "HTTP " + http.StatusText(e.code) }

func collect(cfg Config) Report {
	osr := readOSRelease()
	host, _ := os.Hostname()
	r := Report{
		AgentVersion: Version, Hostname: host, MachineID: machineID(),
		CollectedAt: time.Now().UTC().Format(time.RFC3339),
		OS:          OSInfo{ID: osr["ID"], VersionID: osr["VERSION_ID"], Pretty: osr["PRETTY_NAME"], Kernel: kernel(), Arch: runtime.GOARCH},
		Packages:    collectPackages(), Images: []Image{}, Containers: []Container{},
	}
	if len(r.Packages) == 0 {
		r.Notes = append(r.Notes, "패키지 관리자(dpkg/rpm/apk)를 찾지 못함")
	}
	if cfg.SendDocker {
		imgs, ctrs, note := collectDocker(cfg.DockerSocket)
		if imgs != nil {
			r.Images = imgs
		}
		if ctrs != nil {
			r.Containers = ctrs
		}
		if note != "" {
			r.Notes = append(r.Notes, note)
		}
	}
	return r
}

// 변경 감지용 해시: 시각·호스트 정보는 빼고 목록만
func contentHash(r Report) string {
	b, _ := json.Marshal(struct {
		P []Package
		I []Image
		C []Container
	}{r.Packages, r.Images, r.Containers})
	h := sha256.Sum256(b)
	return hex.EncodeToString(h[:])
}
