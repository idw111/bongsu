#!/bin/sh
# bongsu 설치 스크립트 (봉수(bongsu))
#
# 한 줄 설치:
#   curl -fsSL https://github.com/<OWNER>/<REPO>/releases/latest/download/install.sh | sudo sh -s -- [옵션]
# 옵션 (그대로 bongsu install 에 전달):
#   --server https://...  --token XXX   수집 서버로 보내기
#   (옵션 없음)                         수집 서버 없이 /var/lib/bongsu/reports 에 파일로 저장
#   --with-docker                       도커 이미지 이름도 수집 (docker 그룹 = root와 같은 권한)
#   --uninstall                         설치한 것을 모두 지움
#
# 이 스크립트가 하는 일 (전부):
#   1. 이 서버의 CPU 종류(amd64/arm64)를 확인합니다.
#   2. 그에 맞는 bongsu 실행 파일과 SHA256SUMS 를 아래 BONGSU_BASE_URL 에서 임시 폴더로 받습니다.
#   3. 체크섬이 맞지 않으면 아무것도 설치하지 않고 멈춥니다.
#   4. 받은 실행 파일의 "bongsu install" 을 실행합니다. 그 단계가 바꾸는 것:
#        - 시스템 계정 bongsu (로그인 불가, 홈 없음)
#        - /usr/local/bin/bongsu, /etc/bongsu/agent.conf, /var/lib/bongsu/
#        - systemd 타이머 bongsu.timer (없으면 /etc/cron.d/bongsu), 1시간마다 확인
#   5. 임시 폴더를 지웁니다.
# 하지 않는 일: 다른 패키지 설치, 방화벽·네트워크 설정 변경, 들어오는 포트 열기.
# 제거: sudo bongsu uninstall

set -eu

BONGSU_REPO="${BONGSU_REPO:-OWNER/REPO}"   # 릴리스할 GitHub 리포 (릴리스 때 채움)
BONGSU_BASE_URL="${BONGSU_BASE_URL:-https://github.com/${BONGSU_REPO}/releases/latest/download}"

say() { printf 'bongsu-install: %s\n' "$*" >&2; }
die() { say "오류: $*"; exit 1; }

if [ "${1:-}" = "--uninstall" ]; then
  [ -x /usr/local/bin/bongsu ] || die "설치된 bongsu 가 없습니다"
  exec /usr/local/bin/bongsu uninstall
fi

[ "$(id -u)" -eq 0 ] || die "root 권한이 필요합니다. 'sudo sh' 로 실행하세요"
[ "$(uname -s)" = "Linux" ] || die "리눅스만 지원합니다"

case "$BONGSU_BASE_URL" in
  https://*) ;;
  http://127.0.0.1*|http://localhost*) ;;   # 같은 서버 안 시험용
  *) die "내려받기 주소는 https:// 여야 합니다: $BONGSU_BASE_URL" ;;
esac

case "$(uname -m)" in
  x86_64|amd64) ARCH=amd64 ;;
  aarch64|arm64) ARCH=arm64 ;;
  *) die "지원하지 않는 CPU 종류입니다: $(uname -m) (amd64, arm64 만 지원)" ;;
esac
FILE="bongsu-linux-${ARCH}"

if command -v curl >/dev/null 2>&1; then
  fetch() { curl -fsSL --proto '=https,http' -o "$2" "$1"; }
elif command -v wget >/dev/null 2>&1; then
  fetch() { wget -q -O "$2" "$1"; }
else
  die "curl 또는 wget 이 필요합니다"
fi

TMP="$(mktemp -d)"
trap 'rm -rf "$TMP"' EXIT INT TERM

say "받는 중: ${BONGSU_BASE_URL}/${FILE}"
fetch "${BONGSU_BASE_URL}/${FILE}" "$TMP/$FILE" || die "실행 파일을 받지 못했습니다"
fetch "${BONGSU_BASE_URL}/SHA256SUMS" "$TMP/SHA256SUMS" || die "SHA256SUMS 를 받지 못했습니다"

EXPECTED="$(awk -v f="$FILE" '$2==f || $2=="*"f {print $1}' "$TMP/SHA256SUMS")"
[ -n "$EXPECTED" ] || die "SHA256SUMS 에 $FILE 항목이 없습니다"
if command -v sha256sum >/dev/null 2>&1; then
  ACTUAL="$(sha256sum "$TMP/$FILE" | awk '{print $1}')"
elif command -v shasum >/dev/null 2>&1; then
  ACTUAL="$(shasum -a 256 "$TMP/$FILE" | awk '{print $1}')"
else
  die "sha256sum 이 필요합니다"
fi
[ "$EXPECTED" = "$ACTUAL" ] || die "체크섬이 맞지 않습니다. 설치하지 않고 멈춥니다 (기대 $EXPECTED, 실제 $ACTUAL)"
say "체크섬 확인: $ACTUAL"

chmod 0755 "$TMP/$FILE"
"$TMP/$FILE" install "$@"
say "끝. 보낼 내용 보기: bongsu show  |  지금 실행: sudo -u bongsu bongsu run --force  |  제거: sudo bongsu uninstall"
