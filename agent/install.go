package main

// 설치·제거. 바꾸는 것은 아래 목록이 전부이고, 제거할 때 모두 되돌립니다.
//   계정   bongsu (시스템 계정, 로그인 불가, 홈 디렉터리 없음)
//   파일   /usr/local/bin/bongsu        실행 파일
//          /etc/bongsu/agent.conf       설정 (수집 서버 주소·토큰, bongsu 계정만 읽기)
//          /var/lib/bongsu/             상태와 (파일 모드일 때) 리포트
//   주기   systemd: /etc/systemd/system/bongsu.service, bongsu.timer (1시간마다 확인)
//          systemd가 없으면 /etc/cron.d/bongsu
//   선택   --with-docker: bongsu 계정을 docker 그룹에 추가

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/user"
	"strings"
)

const (
	agentUser = "bongsu"
	binPath   = "/usr/local/bin/bongsu"
	confDir   = "/etc/bongsu"
	unitDir   = "/etc/systemd/system"
	cronPath  = "/etc/cron.d/bongsu"
)

const serviceUnit = `[Unit]
Description=bongsu security agent (package inventory)
After=network-online.target
Wants=network-online.target

[Service]
Type=oneshot
User=bongsu
Group=bongsu
ExecStart=/usr/local/bin/bongsu run
# 보호 설정: 권한 상승 금지, 시스템 파일 읽기 전용, 홈 디렉터리 접근 금지
NoNewPrivileges=yes
ProtectSystem=strict
ReadWritePaths=/var/lib/bongsu %s
ProtectHome=yes
PrivateTmp=yes
PrivateDevices=yes
ProtectKernelTunables=yes
ProtectKernelModules=yes
ProtectControlGroups=yes
RestrictSUIDSGID=yes
LockPersonality=yes
CapabilityBoundingSet=
# 자원 제한: 서비스에 영향 주지 않도록
CPUQuota=10%%
MemoryMax=64M
Nice=10
IOSchedulingClass=idle
`

const timerUnit = `[Unit]
Description=Run bongsu hourly (sends only when packages change, or once a day)

[Timer]
OnBootSec=5min
OnUnitActiveSec=1h
RandomizedDelaySec=10min
Persistent=true

[Install]
WantedBy=timers.target
`

func sh(name string, args ...string) error {
	cmd := exec.Command(name, args...)
	cmd.Stdout, cmd.Stderr = os.Stderr, os.Stderr
	return cmd.Run()
}

func have(name string) bool { _, err := exec.LookPath(name); return err == nil }

func hasSystemd() bool { _, err := os.Stat("/run/systemd/system"); return err == nil }

func cmdInstall(args []string) error {
	fs := flag.NewFlagSet("install", flag.ExitOnError)
	server := fs.String("server", "", "수집 서버 주소 (https://...)")
	token := fs.String("token", "", "등록 토큰")
	outDir := fs.String("output-dir", "", "파일로만 저장할 폴더")
	withDocker := fs.Bool("with-docker", false, "도커 이미지 이름도 수집")
	noSchedule := fs.Bool("no-schedule", false, "주기 실행 등록 안 함")
	fs.Parse(args)

	if os.Geteuid() != 0 {
		return errors.New("설치는 root 권한이 필요합니다: sudo bongsu install ...")
	}
	if *server == "" && *outDir == "" {
		*outDir = "/var/lib/bongsu/reports"
		fmt.Fprintln(os.Stderr, "수집 서버를 주지 않아 파일 모드로 설치합니다:", *outDir)
	}
	if *server != "" {
		if err := checkServerURL(*server); err != nil {
			return err
		}
		if *token == "" {
			return errors.New("--server 를 쓸 때는 --token 도 필요합니다")
		}
	}

	// 1) 시스템 계정
	if _, err := user.Lookup(agentUser); err != nil {
		nologin := "/usr/sbin/nologin"
		if _, err := os.Stat(nologin); err != nil {
			nologin = "/sbin/nologin"
		}
		if have("useradd") {
			err = sh("useradd", "--system", "--no-create-home", "--home-dir", "/var/lib/bongsu", "--shell", nologin, "--user-group", agentUser)
		} else if have("adduser") { // Alpine/BusyBox
			err = sh("adduser", "-S", "-D", "-H", "-h", "/var/lib/bongsu", "-s", nologin, "-G", agentUser, agentUser)
			if err != nil {
				_ = sh("addgroup", "-S", agentUser)
				err = sh("adduser", "-S", "-D", "-H", "-h", "/var/lib/bongsu", "-s", nologin, "-G", agentUser, agentUser)
			}
		} else {
			err = errors.New("useradd/adduser 를 찾지 못했습니다")
		}
		if err != nil {
			return fmt.Errorf("계정 생성 실패: %w", err)
		}
		fmt.Fprintln(os.Stderr, "계정 생성:", agentUser)
	}
	u, err := user.Lookup(agentUser)
	if err != nil {
		return err
	}

	// 2) 실행 파일 복사
	self, err := os.Executable()
	if err != nil {
		return err
	}
	if self != binPath {
		if err := copyFile(self, binPath, 0o755); err != nil {
			return fmt.Errorf("실행 파일 복사 실패: %w", err)
		}
	}
	fmt.Fprintln(os.Stderr, "실행 파일:", binPath)

	// 3) 설정과 상태 폴더
	if err := os.MkdirAll(confDir, 0o755); err != nil {
		return err
	}
	conf := "# bongsu 설정 (sudo bongsu install 이 만듦)\n"
	if *server != "" {
		conf += "SERVER_URL=" + *server + "\nTOKEN=" + *token + "\n"
	}
	if *outDir != "" {
		conf += "OUTPUT_DIR=" + *outDir + "\n"
	}
	if *withDocker {
		conf += "SEND_DOCKER=yes\n"
	} else {
		conf += "SEND_DOCKER=no\n"
	}
	conf += "MAX_AGE_HOURS=24\n"
	if err := os.WriteFile(confPath, []byte(conf), 0o600); err != nil {
		return err
	}
	if err := chownName(confPath, u); err != nil {
		return err
	}
	for _, d := range []string{stateDir, *outDir} {
		if d == "" {
			continue
		}
		if err := os.MkdirAll(d, 0o700); err != nil {
			return err
		}
		if err := chownName(d, u); err != nil {
			return err
		}
	}
	fmt.Fprintln(os.Stderr, "설정:", confPath)

	// 4) 도커 (선택)
	if *withDocker {
		if err := sh("usermod", "-aG", "docker", agentUser); err != nil {
			if err2 := sh("addgroup", agentUser, "docker"); err2 != nil {
				return fmt.Errorf("docker 그룹 추가 실패 (docker 그룹이 있는지 확인하세요): %w", err)
			}
		}
		fmt.Fprintln(os.Stderr, "주의: bongsu 계정을 docker 그룹에 넣었습니다. docker 그룹은 root와 같은 권한입니다.")
	}

	// 5) 주기 실행
	switch {
	case *noSchedule:
		fmt.Fprintln(os.Stderr, "주기 실행은 등록하지 않았습니다 (--no-schedule).")
	case hasSystemd():
		extra := ""
		if *outDir != "" && !strings.HasPrefix(*outDir, "/var/lib/bongsu") {
			extra = *outDir
		}
		if *withDocker {
			extra += " -/run/docker.sock"
		}
		if err := os.WriteFile(unitDir+"/bongsu.service", []byte(fmt.Sprintf(serviceUnit, extra)), 0o644); err != nil {
			return err
		}
		if err := os.WriteFile(unitDir+"/bongsu.timer", []byte(timerUnit), 0o644); err != nil {
			return err
		}
		_ = sh("systemctl", "daemon-reload")
		if err := sh("systemctl", "enable", "--now", "bongsu.timer"); err != nil {
			return fmt.Errorf("타이머 등록 실패: %w", err)
		}
		fmt.Fprintln(os.Stderr, "주기 실행: systemd 타이머 bongsu.timer (1시간마다 확인)")
	case dirExists("/etc/cron.d"):
		line := "# bongsu: 1시간마다 확인 (바뀌었거나 24시간 지났을 때만 전송)\n17 * * * * bongsu /usr/local/bin/bongsu run >/dev/null 2>&1\n"
		if err := os.WriteFile(cronPath, []byte(line), 0o644); err != nil {
			return err
		}
		fmt.Fprintln(os.Stderr, "주기 실행:", cronPath)
	default:
		fmt.Fprintln(os.Stderr, "systemd와 cron을 찾지 못해 주기 실행을 등록하지 않았습니다. 직접 'bongsu run'을 예약하세요.")
	}
	fmt.Fprintln(os.Stderr, "설치 완료. 보낼 내용 확인: bongsu show  / 지금 한 번 실행: sudo -u bongsu bongsu run --force")
	return nil
}

func cmdUninstall() error {
	if os.Geteuid() != 0 {
		return errors.New("제거는 root 권한이 필요합니다: sudo bongsu uninstall")
	}
	if hasSystemd() {
		_ = sh("systemctl", "disable", "--now", "bongsu.timer")
	}
	for _, p := range []string{unitDir + "/bongsu.service", unitDir + "/bongsu.timer", cronPath} {
		_ = os.Remove(p)
	}
	if hasSystemd() {
		_ = sh("systemctl", "daemon-reload")
	}
	_ = os.RemoveAll(confDir)
	_ = os.RemoveAll(stateDir)
	if _, err := user.Lookup(agentUser); err == nil {
		if have("userdel") {
			_ = sh("userdel", agentUser)
		} else {
			_ = sh("deluser", agentUser)
		}
		if _, err := user.LookupGroup(agentUser); err == nil && have("groupdel") {
			_ = sh("groupdel", agentUser)
		}
	}
	_ = os.Remove(binPath)
	fmt.Fprintln(os.Stderr, "제거 완료: 계정, 실행 파일, 설정, 상태 폴더, 주기 실행을 모두 지웠습니다.")
	return nil
}

func dirExists(p string) bool { st, err := os.Stat(p); return err == nil && st.IsDir() }

func copyFile(src, dst string, mode os.FileMode) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	tmp := dst + ".new"
	out, err := os.OpenFile(tmp, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, mode)
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, in); err != nil {
		out.Close()
		return err
	}
	if err := out.Close(); err != nil {
		return err
	}
	return os.Rename(tmp, dst)
}

func chownName(p string, u *user.User) error {
	var uid, gid int
	fmt.Sscan(u.Uid, &uid)
	fmt.Sscan(u.Gid, &gid)
	return os.Chown(p, uid, gid)
}
