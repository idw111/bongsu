# bongsu — 리눅스 에이전트 (Go 단일 실행 파일)

런타임 설치 없이 파일 하나(약 6~7MB, 정적 링크)로 돌아갑니다. amd64(x86_64)와 arm64(aarch64)용이 `dist/`에 있습니다.

## 하는 일 / 하지 않는 일

- **하는 일:** 설치된 OS 패키지 목록(dpkg·rpm·apk)과 OS 정보를 읽어 JSON으로 만들고, 수집 서버로 HTTPS 전송하거나 파일로 저장합니다. 1시간마다 확인하고, 목록이 바뀌었거나 24시간이 지났을 때만 보냅니다.
- **선택:** `--with-docker`를 주면 도커 컨테이너 안의 패키지도 읽습니다. docker 그룹이나 소켓은 쓰지 않고, systemd 서비스에 파일 읽기 권한(`CAP_DAC_READ_SEARCH`) 하나만 줍니다.
- **하지 않는 일:** 패키지 설치·삭제, 설정 변경, 포트 열기. 수집 서버의 응답 본문을 읽지 않으며 원격 명령을 받는 기능이 없습니다. 파일 내용·코드·데이터·환경 변수는 보내지 않습니다.
- 보낼 내용은 `bongsu show`로 미리 볼 수 있습니다.

## 설치하면 바뀌는 것 (제거하면 모두 지워짐)

| 항목 | 위치 |
|---|---|
| 시스템 계정 | `bongsu` (로그인 불가, 홈 디렉터리 없음) |
| 실행 파일 | `/usr/local/bin/bongsu` |
| 설정 | `/etc/bongsu/agent.conf` (bongsu 계정만 읽기, 토큰 포함) |
| 상태·리포트 | `/var/lib/bongsu/` |
| 주기 실행 | systemd `bongsu.timer`(+ `.service`, 권한 상승 금지·CPU 10%·메모리 64MB 제한). systemd가 없으면 `/etc/cron.d/bongsu` |

제거: `sudo bongsu uninstall`

## 한 줄 설치 (GitHub 릴리스에 올린 뒤)

```bash
# 파일 모드 (수집 서버 없이)
curl -fsSL https://github.com/<OWNER>/<REPO>/releases/latest/download/install.sh | sudo sh -s --
# 수집 서버로 보내기
curl -fsSL https://github.com/<OWNER>/<REPO>/releases/latest/download/install.sh | sudo sh -s -- --server https://수집서버 --token 토큰
# 제거
sudo bongsu uninstall
```

`install.sh`는 CPU 종류(amd64/arm64)를 보고 맞는 파일과 SHA256SUMS를 받아 체크섬을 확인한 뒤 `bongsu install`을 실행합니다. 체크섬이 다르면 아무것도 설치하지 않습니다. GitHub에서 릴리스를 만들어 공개하거나(태그 예: `agent-v0.1.0`) 그 태그를 push 하면 `.github/workflows/release-agent.yml`이 파일을 빌드해 릴리스에 붙입니다. 로그인 없이 받으려면 리포가 공개여야 합니다.

## 서버 한 대에 써 보기 (수신 서버 없이, 파일 모드)

1. 서버에서 종류 확인: `uname -m` (x86_64 → amd64, aarch64 → arm64), `cat /etc/os-release`
2. 내 PC에서 파일 보내기:
   ```bash
   scp dist/bongsu-linux-arm64 사용자@서버주소:/tmp/bongsu
   ```
3. 서버에서 확인 후 설치:
   ```bash
   sha256sum /tmp/bongsu        # dist/SHA256SUMS 값과 같은지 확인
   chmod +x /tmp/bongsu
   /tmp/bongsu show | head -40  # 무엇을 읽는지 먼저 보기
   sudo /tmp/bongsu install     # 파일 모드로 설치
   sudo -u bongsu /usr/local/bin/bongsu run --force
   sudo cat /var/lib/bongsu/reports/latest.json > ~/latest.json
   ```
4. 수신 서버를 쓰지 않으면 결과는 `/var/lib/bongsu/reports/latest.json` 에 남습니다.

## 수신 서버로 보내기

```bash
sudo ./bongsu install --server https://수신서버주소 --token 수신-서버가-준-토큰
```

에이전트는 `https://`로만 보냅니다(같은 서버 안 시험용 `http://127.0.0.1`만 예외).

## 지원 범위와 한계 (0.1.0)

- 수신 서버가 OS 패키지 취약점을 대조할 수 있는 배포판은 Ubuntu, Debian, Alpine, Rocky Linux, AlmaLinux입니다. Amazon Linux와 Oracle Linux는 아직 연결하지 않았습니다.
- 도커 컨테이너는 `--with-docker` 를 줄 때만 읽습니다. rpm 기반 이미지의 OS 패키지와, containerd 저장 방식의 멈춘 컨테이너는 아직 읽지 않습니다.
- 애플리케이션 의존성은 컨테이너 안의 npm·Python 패키지만 읽습니다. 서버 본체의 애플리케이션 폴더는 읽지 않습니다.
- 배포본 서명은 아직 없습니다. 지금은 SHA256SUMS로 확인합니다.

## 빌드

```bash
CGO_ENABLED=0 GOOS=linux GOARCH=arm64 go build -trimpath -ldflags "-s -w" -o dist/bongsu-linux-arm64 .
```
