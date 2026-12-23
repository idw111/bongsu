# 봉수 (bongsu)

리눅스 서버에 설치된 패키지를 모아 알려진 보안 취약점과 대조하고, 무엇을 먼저 고쳐야 하는지 쉬운 한국어로 알려 주는 도구입니다.

이 저장소에는 점검할 서버에 설치하는 **에이전트**가 공개돼 있습니다. 서버에 무엇을 하는지 누구나 코드로 확인할 수 있게 하려는 것입니다. 결과를 받아 분석하고 보여 주는 수신 서버는 별도로 제공합니다.

이름은 봉화와 연기로 먼 곳에 위험을 알리던 옛 통신 제도인 봉수(烽燧)에서 따왔습니다.

## 동작 방식

1. **에이전트(`bongsu`)** 가 서버의 패키지 목록(dpkg·rpm·apk)과 OS 정보를 읽습니다. `--with-docker`를 주면 도커 컨테이너 안의 패키지(OS 패키지, npm, Python)도 읽습니다.
2. 목록이 바뀌었거나 하루가 지나면 **수신 서버**로 내보내기만 합니다. 점검할 서버에 들어오는 포트를 열 필요가 없습니다.
3. 수신 서버가 목록을 공개 취약점 DB와 대조하고, 심각도와 고쳐진 버전 유무로 우선순위를 매긴 뒤 한국어 설명과 조치 방법을 붙여 웹 화면으로 보여 줍니다.

에이전트가 하지 않는 일:

- 패키지 설치·삭제, 설정 변경, 포트 열기
- 원격 명령 실행 (수신 서버의 응답 본문을 읽지 않습니다)
- 파일 내용, 소스 코드, 데이터, 환경 변수, 비밀값 전송

보낼 내용은 설치 전에 `bongsu show`로 그대로 볼 수 있습니다.

## 설치

첫 릴리스가 공개되면 아래 한 줄로 설치합니다.

```bash
curl -fsSL https://github.com/idw111/bongsu/releases/latest/download/install.sh | sudo sh -s --
```

설치 스크립트는 CPU 종류(amd64·arm64)에 맞는 실행 파일과 `SHA256SUMS`를 받아 체크섬을 확인한 뒤 설치합니다. 체크섬이 맞지 않으면 아무것도 설치하지 않습니다.

옵션:

| 옵션 | 뜻 |
|---|---|
| (없음) | 수신 서버 없이 `/var/lib/bongsu/reports/latest.json` 에 파일로만 저장 |
| `--server https://... --token 토큰` | 수신 서버로 보내기 |
| `--with-docker` | 도커 컨테이너 안의 패키지도 점검 (아래 "컨테이너 점검" 참고) |
| `--no-schedule` | 주기 실행을 등록하지 않음 |

예: `curl -fsSL .../install.sh | sudo sh -s -- --server https://수신서버 --token 토큰`

## 설치하면 바뀌는 것

| 항목 | 위치 |
|---|---|
| 시스템 계정 | `bongsu` (로그인 불가, 홈 디렉터리 없음, root 아님) |
| 실행 파일 | `/usr/local/bin/bongsu` (Go 정적 실행 파일 하나, 약 7MB) |
| 설정 | `/etc/bongsu/agent.conf` (bongsu 계정만 읽기 가능) |
| 상태·리포트 | `/var/lib/bongsu/` |
| 주기 실행 | systemd `bongsu.timer` (1시간마다 확인, CPU 10%·메모리 64MB 제한, 권한 상승 금지). systemd가 없으면 `/etc/cron.d/bongsu` |

## 컨테이너 점검 (`--with-docker`)

도커 소켓이나 docker 그룹을 쓰지 않습니다. docker 그룹은 컨테이너를 띄워 root가 될 수 있기 때문입니다.

대신 systemd 서비스에 **파일 읽기 권한(`CAP_DAC_READ_SEARCH`) 하나만** 주고, 도커가 디스크에 둔 컨테이너 파일을 읽기만 합니다.

- 읽는 것: 컨테이너 설정의 이름·이미지, 레이어 안의 패키지 목록 파일(`/var/lib/dpkg/status`, `/lib/apk/db/installed`, `node_modules/*/package.json`, Python `*.dist-info/METADATA`)
- 보내는 것: 컨테이너 이름·이미지·상태·OS와 패키지 이름·버전. 환경 변수나 파일 내용은 보내지 않습니다.
- 할 수 없는 것: 파일 쓰기, 컨테이너 조작, 프로그램 실행 권한 얻기. `/etc/shadow`, `/etc/ssh`, `/etc/sudoers`, 홈 폴더는 서비스에서 아예 보이지 않게 막습니다.
- 도커 저장 방식: 기존 overlay2는 멈춘 컨테이너까지, 도커 29부터 기본인 containerd 방식(overlayfs)은 실행 중인 컨테이너만 읽습니다.
- rpm 기반 이미지의 OS 패키지는 아직 읽지 않습니다.
- systemd로 실행할 때만 됩니다. cron으로 실행하면 권한이 없어 건너뜁니다.

## 제거

```bash
sudo bongsu uninstall
```

계정, 실행 파일, 설정, 상태 폴더, 주기 실행을 모두 지웁니다.

## 자주 쓰는 명령

```bash
sudo bongsu show                     # 보낼 내용 보기 (전송하지 않음)
sudo systemctl start bongsu.service  # 지금 한 번 실행 (cron 서버: sudo -u bongsu bongsu run --force)
bongsu version
```

## 현재 상태 (0.1.0)

- **에이전트:** 동작합니다. 설치·실행·제거와 수신 서버로 보내기, 컨테이너 점검(overlay2, containerd 저장 방식)을 확인했습니다. systemd 타이머 경로는 아직 실제 systemd 서버에서 확인하지 않았습니다.
- **릴리스:** GitHub에서 릴리스를 공개하면 `.github/workflows/release-agent.yml`이 실행 파일을 빌드해 붙입니다.
- **OS 패키지 대조 지원 배포판:** Ubuntu, Debian, Alpine, Rocky Linux, AlmaLinux. Amazon Linux와 Oracle Linux는 아직 지원하지 않습니다.

## 폴더

| 폴더 | 내용 |
|---|---|
| `agent/` | 에이전트 (Go, 표준 라이브러리만 사용), 설치 스크립트 |
| `.github/workflows/` | 릴리스 빌드 |

## 빌드

```bash
cd agent && CGO_ENABLED=0 GOOS=linux GOARCH=arm64 go build -trimpath -ldflags "-s -w" -o bongsu .
```
