// bongsu — 봉수(bongsu) 리눅스 에이전트
//
// 하는 일 (전부):
//   - 설치된 OS 패키지 목록(dpkg / rpm / apk)과 OS 정보를 읽습니다.
//   - 설정에서 켠 경우에만 도커 소켓에서 이미지·컨테이너 "이름"을 읽습니다.
//   - 그 목록을 JSON으로 만들어 수집 서버로 HTTPS POST 하거나, 로컬 파일로 저장합니다.
//     목록이 바뀌었을 때, 또는 마지막 전송 후 MAX_AGE_HOURS(기본 24)시간이 지났을 때만 보냅니다.
//
// 하지 않는 일:
//   - 패키지 설치·삭제, 설정 변경, 포트 열기를 하지 않습니다.
//   - 수집 서버의 응답 본문을 읽지 않습니다. 원격 명령을 받는 기능이 없습니다.
//   - 파일 내용, 소스 코드, 고객 데이터, 환경 변수, 비밀값을 보내지 않습니다.
package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

const Version = "0.1.0"

var (
	confPath = envOr("BONGSU_CONF", "/etc/bongsu/agent.conf")
	stateDir = envOr("BONGSU_STATE", "/var/lib/bongsu")
)

func envOr(k, d string) string {
	if v := os.Getenv(k); v != "" {
		return v
	}
	return d
}

type Config struct {
	ServerURL    string
	Token        string
	OutputDir    string
	SendDocker   bool
	DockerSocket string
	MaxAgeHours  int
}

// 설정 파일은 KEY=VALUE 만 읽습니다 (실행하지 않음).
func loadConfig() (Config, error) {
	c := Config{DockerSocket: "/var/run/docker.sock", MaxAgeHours: 24}
	b, err := os.ReadFile(confPath)
	if err != nil {
		return c, err
	}
	for _, line := range strings.Split(string(b), "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		k, v, ok := strings.Cut(line, "=")
		if !ok {
			continue
		}
		v = strings.Trim(strings.TrimSpace(v), `"'`)
		switch strings.TrimSpace(k) {
		case "SERVER_URL":
			c.ServerURL = v
		case "TOKEN":
			c.Token = v
		case "OUTPUT_DIR":
			c.OutputDir = v
		case "SEND_DOCKER":
			c.SendDocker = v == "yes" || v == "true"
		case "DOCKER_SOCKET":
			c.DockerSocket = v
		case "MAX_AGE_HOURS":
			if n, err := strconv.Atoi(v); err == nil && n > 0 {
				c.MaxAgeHours = n
			}
		}
	}
	return c, nil
}

// https 만 허용. 같은 서버 안 시험용으로 http://127.0.0.1, http://localhost 만 예외.
func checkServerURL(s string) error {
	u, err := url.Parse(s)
	if err != nil || u.Host == "" {
		return fmt.Errorf("수집 서버 주소가 올바르지 않습니다: %q", s)
	}
	if u.Scheme == "https" {
		return nil
	}
	h := u.Hostname()
	if u.Scheme == "http" && (h == "127.0.0.1" || h == "localhost" || h == "::1") {
		return nil
	}
	return fmt.Errorf("수집 서버 주소는 https:// 여야 합니다: %s", s)
}

func send(c Config, body []byte) error {
	if err := checkServerURL(c.ServerURL); err != nil {
		return err
	}
	cl := &http.Client{Timeout: 60 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	var last error
	for attempt := 1; attempt <= 3; attempt++ {
		req, _ := http.NewRequest("POST", strings.TrimRight(c.ServerURL, "/")+"/v1/agent/report", bytes.NewReader(body))
		req.Header.Set("Authorization", "Bearer "+c.Token)
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("User-Agent", "bongsu/"+Version)
		res, err := cl.Do(req)
		if err == nil {
			io.Copy(io.Discard, io.LimitReader(res.Body, 64*1024)) // 응답 본문은 읽어서 버립니다
			res.Body.Close()
			if res.StatusCode/100 == 2 {
				return nil
			}
			last = fmt.Errorf("수집 서버 응답 HTTP %d", res.StatusCode)
			if res.StatusCode/100 == 4 {
				return last // 인증 오류 등은 재시도하지 않음
			}
		} else {
			last = err
		}
		time.Sleep(time.Duration(attempt*5) * time.Second)
	}
	return last
}

func logf(format string, a ...any) {
	fmt.Fprintf(os.Stderr, "%s bongsu: %s\n", time.Now().UTC().Format(time.RFC3339), fmt.Sprintf(format, a...))
}

func cmdRun(force bool) error {
	c, err := loadConfig()
	if err != nil {
		return fmt.Errorf("설정 파일을 읽지 못했습니다 (%s): %w", confPath, err)
	}
	if c.ServerURL == "" && c.OutputDir == "" {
		return errors.New("SERVER_URL 또는 OUTPUT_DIR 중 하나는 설정해야 합니다")
	}
	if err := os.MkdirAll(stateDir, 0o700); err != nil {
		return err
	}
	r := collect(c)
	hash := contentHash(r)
	lastHash, _ := os.ReadFile(filepath.Join(stateDir, "last_hash"))
	lastSentB, _ := os.ReadFile(filepath.Join(stateDir, "last_sent"))
	lastSent, _ := strconv.ParseInt(strings.TrimSpace(string(lastSentB)), 10, 64)
	age := time.Since(time.Unix(lastSent, 0))
	if !force && string(lastHash) == hash && age < time.Duration(c.MaxAgeHours)*time.Hour {
		logf("변경 없음, 전송 생략 (패키지 %d개)", len(r.Packages))
		return nil
	}
	body, _ := json.Marshal(r)
	if c.OutputDir != "" {
		if err := os.MkdirAll(c.OutputDir, 0o700); err != nil {
			return err
		}
		p := filepath.Join(c.OutputDir, "latest.json")
		if err := os.WriteFile(p+".tmp", body, 0o600); err != nil {
			return err
		}
		if err := os.Rename(p+".tmp", p); err != nil {
			return err
		}
		logf("파일 저장: %s (패키지 %d개)", p, len(r.Packages))
	}
	if c.ServerURL != "" {
		if err := send(c, body); err != nil {
			return fmt.Errorf("전송 실패: %w", err)
		}
		logf("전송 완료: 패키지 %d개, 이미지 %d개", len(r.Packages), len(r.Images))
	}
	os.WriteFile(filepath.Join(stateDir, "last_hash"), []byte(hash), 0o600)
	os.WriteFile(filepath.Join(stateDir, "last_sent"), []byte(strconv.FormatInt(time.Now().Unix(), 10)), 0o600)
	return nil
}

func usage() {
	fmt.Fprint(os.Stderr, `bongsu `+Version+` — 봉수(bongsu) 에이전트

  bongsu show                        보낼 내용을 화면에 출력 (전송·저장 안 함)
  bongsu run [--force]               수집해서 바뀌었으면 전송/저장
  sudo bongsu install [옵션]          이 서버에 설치
      --server https://...  --token XXX  수집 서버로 보내기
      --output-dir DIR                   수집 서버 없이 파일로만 저장 (기본 /var/lib/bongsu/reports)
      --with-docker                      도커 이미지 이름도 수집 (docker 그룹 권한 = root와 같은 권한)
      --no-schedule                      주기 실행 등록 안 함
  sudo bongsu uninstall              설치한 것을 모두 지움
  bongsu version
`)
}

func main() {
	if len(os.Args) < 2 {
		usage()
		os.Exit(2)
	}
	var err error
	switch os.Args[1] {
	case "show":
		c, _ := loadConfig()
		b, _ := json.MarshalIndent(collect(c), "", "  ")
		fmt.Println(string(b))
	case "run":
		fs := flag.NewFlagSet("run", flag.ExitOnError)
		force := fs.Bool("force", false, "바뀌지 않아도 전송")
		fs.Parse(os.Args[2:])
		err = cmdRun(*force)
	case "install":
		err = cmdInstall(os.Args[2:])
	case "uninstall":
		err = cmdUninstall()
	case "version", "--version":
		fmt.Println("bongsu", Version)
	default:
		usage()
		os.Exit(2)
	}
	if err != nil {
		logf("오류: %v", err)
		os.Exit(1)
	}
}
