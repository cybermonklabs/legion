#!/usr/bin/env bash
# Run in a disposable fixture network and filesystem, with the server image's user and mounts.
set -euo pipefail
set +x

entry=${2:-/opt/s7a/serve-seeded.sh}
fail() { printf 'seeded-runtime-smoke: %s\n' "$1" >&2; exit 1; }
control() {
  local expected=$1 output status=0
  shift
  output=$(timeout --kill-after=2 5 env "$@" bash "$entry" 2>&1) || status=$?
  if [[ $status != 2 || $output != *"PREVIEW-FAILED $expected"* || $output == *PREVIEW-RESTORED* ]]; then
    printf 'seeded-runtime-smoke: expected preflight refusal %s (exit 2, no restore); exit was %s\n' "$expected" "$status" >&2
    return 1
  fi
  printf 'seeded-runtime-smoke: refused %s before restore\n' "$expected"
}

case ${1:-} in
  deadline)
    failed=0
    control 'deadline: PREVIEW_DEADLINE must be the original UTC expiry' -u PREVIEW_DEADLINE || failed=1
    control 'deadline: expired' PREVIEW_DEADLINE=2000-01-01T00:00:00Z || failed=1
    exit "$failed"
    ;;
  receipt)
    : "${PREVIEW_DEADLINE:?supply the unexpired original fixture deadline}"
    : "${ARCHIVE_SHA256:?supply the exact archive checksum}"
    first=0
    [[ ${ARCHIVE_SHA256:0:1} != 0 ]] || first=1
    control 'receipt: image head or archive checksum does not match' "ARCHIVE_SHA256=$first${ARCHIVE_SHA256:1}"
    exit
    ;;
  missing-loader)
    control 'seed: packaged going-eval executable is missing'
    exit
    ;;
  serve) ;;
  *) fail 'usage: seeded-runtime-smoke.sh {deadline|receipt|missing-loader|serve} [entrypoint]' ;;
esac

# An independent caller must see both the signed-in application and the same stamped build.
: "${COMMIT:?}" "${ARCHIVE_SHA256:?}" "${PREVIEW_DEADLINE:?}" "${PREVIEW_SERVICE:?}" "${PREVIEW_POD_IP:?}"
base="http://$PREVIEW_SERVICE.svc.cluster.local"
http=(curl -q --noproxy '*' -fsS --max-time 4 --connect-to "$PREVIEW_SERVICE.svc.cluster.local:80:$PREVIEW_POD_IP:8768")
coproc PREVIEW { exec bash "$entry"; }
pid=$PREVIEW_PID
exec 3<&"${PREVIEW[0]}"
trap 'if [[ -n $pid ]]; then kill -TERM "$pid" 2>/dev/null || true; wait "$pid" || true; fi' EXIT
restored=0
serving=0
done_by=$((SECONDS + 180))
while (( SECONDS < done_by )) && IFS= read -r -t "$((done_by - SECONDS))" line <&3; do
  case $line in
    "PREVIEW-RESTORED source=image commit=$COMMIT archive_sha256=$ARCHIVE_SHA256 "*) restored=1 ;;
    "PREVIEW-SERVING commit=$COMMIT deadline=$PREVIEW_DEADLINE issue="*)
      key=${line##* issue=}
      serving=1
      break
      ;;
  esac
done
[[ $restored == 1 && $serving == 1 && $key == DEMO-1 ]] || fail 'no matching eval seed startup before the smoke timeout'
"${http[@]}" "$base/healthz" | jq -e --arg commit "$COMMIT" '.ok == true and .commit == $commit' >/dev/null
unauth=$(curl -q --noproxy '*' -sS --max-time 4 -o /dev/null -w '%{http_code}' \
  --connect-to "$PREVIEW_SERVICE.svc.cluster.local:80:$PREVIEW_POD_IP:8768" "$base/api/v1/issues/$key")
[[ $unauth == 401 ]] || fail "the unsigned Service request returned $unauth instead of 401"
# Feed the session cookie back over stdin, never into the log or the process arguments.
if ! "${http[@]}" -c - -o /dev/null "$base/auth/_dev/signin?login=ana%40example.com&next=/" |
  "${http[@]}" -b /dev/stdin "$base/api/v1/issues/$key" | jq -e --arg key "$key" '.key == $key' >/dev/null; then
  fail 'the signed-in Service path could not read the seeded issue'
fi
socket=/run/s7a-preview/run/pg/.s.PGSQL.55432
[[ -S $socket ]] || fail 'no live owned database socket'
kill -TERM "$pid"
status=0
wait "$pid" || status=$?
pid=''
[[ $status == 143 ]] || fail "shutdown returned $status instead of 143"
IFS= read -r -t 1 line <&3 || fail 'no shutdown result'
[[ $line == 'PREVIEW-STOPPED status=143' ]] || fail 'no clean shutdown receipt'
[[ ! -S $socket ]] || fail 'the owned database socket remains after shutdown'
for endpoint in 127.0.0.1:8766 127.0.0.1:8767 "$PREVIEW_POD_IP:8768"; do
  if timeout 2 bash -s -- "${endpoint%:*}" "${endpoint##*:}" 2>/dev/null <<'BASH'
exec 4<>"/dev/tcp/$1/$2"
BASH
  then
    fail "a listener still answers at $endpoint after shutdown"
  fi
done
printf 'seeded-runtime-smoke: verified seeded Dispatch through the Service address and stopped the owned listeners\n'
