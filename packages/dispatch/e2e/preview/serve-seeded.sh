#!/bin/bash
# Entrypoint for the disposable image, not for the shared tailnet serving Job.
set -euo pipefail
set +x
umask 077

readonly R=/work/runtime T=/opt/s7a W=/run/s7a-preview/run PG=/usr/lib/postgresql/18/bin
readonly BUN=$R/.preview/home/.bun/bin/bun NATIVE=$R/packages/envoy/dispatch-e2e
readonly LOCAL=http://127.0.0.1:8766
export PATH="$R/.preview/node/bin:$R/.preview/home/.bun/bin:/usr/bin:/bin"
export LC_ALL=C

refuse() { printf 'PREVIEW-FAILED %s\n' "$1" >&2; exit 2; }
fail() { printf 'PREVIEW-FAILED %s\n' "$1" >&2; exit 1; }

# The controller gives the first session's absolute deadline to every replacement. Do not
# accept a duration, renew it on startup, or expose the archive proxy's session/update controls.
if ! [[ ${PREVIEW_DEADLINE:-} =~ ^[0-9]{4}-[0-9]{2}-[0-9]{2}T[0-9]{2}:[0-9]{2}:[0-9]{2}(\.[0-9]{1,9})?Z$ ]] ||
  ! deadline=$(date -u -d "$PREVIEW_DEADLINE" +%s 2>/dev/null); then
  refuse 'deadline: PREVIEW_DEADLINE must be the original UTC expiry'
fi
(( deadline > EPOCHSECONDS )) || refuse 'deadline: expired'
[[ $(id -u) == 1000 && $(id -g) == 1000 ]] || refuse 'runtime: expected uid and gid 1000'
[[ ${COMMIT:-} =~ ^[0-9a-f]{40}$ && ${ARCHIVE_SHA256:-} =~ ^[0-9a-f]{64}$ ]] || refuse 'receipt: need full commit and archive checksum'
[[ -r $T/build-inputs.json ]] || refuse 'receipt: missing packaged build-inputs.json'
jq -e --arg head "$COMMIT" --arg sha "$ARCHIVE_SHA256" \
  '.head == $head and .archive_sha256 == $sha' "$T/build-inputs.json" >/dev/null ||
  refuse 'receipt: image head or archive checksum does not match'
[[ $(uname -s)/$(uname -m) == Linux/x86_64 ]] || refuse 'runtime: expected linux/amd64'

label='[a-z]([a-z0-9-]*[a-z0-9])?'
[[ ${DISPATCH_AGENT_NAMESPACE:-} =~ ^$label$ && ${DISPATCH_AGENT_SERVICE_ACCOUNT:-} == dispatch-command-worker &&
  ${PREVIEW_SERVICE:-} == "dispatch-preview.$DISPATCH_AGENT_NAMESPACE" &&
  ${PREVIEW_POD_IP:-} =~ ^([0-9]{1,3}\.){3}[0-9]{1,3}$ && $PREVIEW_POD_IP != 127.* && $PREVIEW_POD_IP != 0.0.0.0 ]] ||
  refuse 'network: need the disposable Service name, pod address and worker identity'
[[ ${DISPATCH_AGENT_LISTEN_ADDR:-} == 0.0.0.0:8767 &&
  ${DISPATCH_AGENT_OIDC_AUDIENCE:-} =~ ^https://([a-z0-9.-]+):8767$ ]] ||
  refuse 'private TLS: need the worker bind address and its dedicated HTTPS audience'
tls_name=${BASH_REMATCH[1]}
[[ ${DISPATCH_AGENT_OIDC_ISSUER:-} == https://?* && $DISPATCH_AGENT_OIDC_ISSUER != "$DISPATCH_AGENT_OIDC_AUDIENCE" ]] ||
  refuse 'private TLS: need the tested HTTPS issuer for the projected worker token'
readonly tls_dir=/etc/s7a-private
[[ -d $tls_dir && -r $tls_dir && -x $tls_dir && ! -w $tls_dir &&
  $(realpath -e -- "$tls_dir" 2>/dev/null) == "$tls_dir" &&
  $(stat -c '%u:%g:%a' -- "$tls_dir" 2>/dev/null) == 1000:1000:700 ]] &&
  mountpoint -q -- "$tls_dir" || refuse 'private TLS: need the read-only mount of the private TLS directory'
[[ ${DISPATCH_AGENT_TLS_CERT_FILE:-} == "$tls_dir/tls.crt" &&
  ${DISPATCH_AGENT_TLS_KEY_FILE:-} == "$tls_dir/tls.key" ]] ||
  refuse 'private TLS: certificate and key must come from the private TLS directory'
for path in "$DISPATCH_AGENT_TLS_CERT_FILE" "$DISPATCH_AGENT_TLS_KEY_FILE"; do
  [[ -f $path && ! -L $path && -r $path && -s $path && ! -w $path ]] ||
    refuse 'private TLS: certificate and key must be readable regular files on the read-only mount'
done
path=${DISPATCH_AGENT_CHAT_TOKEN_FILE:-}
[[ $path == /* && -f $path && -r $path && -s $path && ! -w $path ]] ||
  refuse 'private TLS: DISPATCH_AGENT_CHAT_TOKEN_FILE must name a mounted read-only file'
ca=()
if [[ -n ${S7A_PRIVATE_TLS_CA_FILE:-} ]]; then
  [[ $S7A_PRIVATE_TLS_CA_FILE == "$tls_dir/ca.crt" && -f $S7A_PRIVATE_TLS_CA_FILE &&
    ! -L $S7A_PRIVATE_TLS_CA_FILE && -r $S7A_PRIVATE_TLS_CA_FILE && -s $S7A_PRIVATE_TLS_CA_FILE ]] ||
    refuse 'private TLS: CA must be a readable regular file on the read-only mount'
  ca=(-CAfile "$S7A_PRIVATE_TLS_CA_FILE")
fi

step='' pg='' harness='' proxy='' timer=''
# Called by stop from the EXIT trap.
# shellcheck disable=SC2329
stop_child() {
  local pid=$1 signal=$2 limit=$((SECONDS + $3)) rc=0
  [[ -n $pid ]] || return 0
  [[ -z $signal ]] || kill -s "$signal" "$pid" 2>/dev/null || true
  while kill -0 "$pid" 2>/dev/null && (( SECONDS < limit )); do sleep 0.1; done
  if kill -0 "$pid" 2>/dev/null; then
    kill -KILL "$pid" 2>/dev/null || true
    rc=1
  fi
  wait "$pid" 2>/dev/null || true
  return "$rc"
}
# Called by the EXIT trap, including after a signal.
# shellcheck disable=SC2329
stop() {
  local status=$? clean=0
  trap '' TERM INT ALRM
  # Start closing both serving paths now, before waiting on the timer or a startup step.
  [[ -z $proxy ]] || kill -TERM "$proxy" 2>/dev/null || true
  [[ -z $harness ]] || kill -TERM "$harness" 2>/dev/null || true
  stop_child "$timer" TERM 2 || clean=1
  stop_child "$step" TERM 3 || clean=1
  stop_child "$proxy" '' 2 || clean=1
  stop_child "$harness" '' 10 || clean=1
  # SIGINT asks this postmaster to perform a fast shutdown, not to drop its children.
  stop_child "$pg" INT 10 || clean=1
  if (( clean == 0 )); then
    printf 'PREVIEW-STOPPED status=%s\n' "$status"
  else
    printf 'PREVIEW-FAILED shutdown: a child did not stop in its grace period\n' >&2
    status=1
  fi
  exit "$status"
}
trap stop EXIT
trap 'exit 143' TERM
trap 'exit 130' INT
trap 'echo "PREVIEW-EXPIRED deadline=$PREVIEW_DEADLINE"; exit 124' ALRM

supervisor=$$
(
  left=$((deadline - EPOCHSECONDS))
  if (( left <= 0 )); then kill -ALRM "$supervisor"; exit; fi
  sleep "$left" &
  sleeper=$!
  trap 'kill -TERM "$sleeper" 2>/dev/null || true; wait "$sleeper" || true; exit 0' TERM
  wait "$sleeper"
  kill -ALRM "$supervisor"
) &
timer=$!

# A signal interrupts the Bash wait even during checksum verification or initdb.
run() {
  local limit=$1 result=0
  shift
  timeout --kill-after=2 "$limit" "$@" &
  step=$!
  wait "$step" || result=$?
  step=''
  return "$result"
}
check_deadline() { (( EPOCHSECONDS < deadline )) || kill -ALRM "$supervisor"; }

# Build-time validation binds the complete file inventory to the archive checksum. Re-read
# its bytes and link destinations in the installed image; never unpack system.tar here.
[[ -s $R/.preview/contents.sha256 ]] || refuse 'runtime: missing packaged content manifest'
run 120 env -C "$R" sha256sum --check --strict --status .preview/contents.sha256 ||
  refuse 'runtime: packaged content check failed'
run 30 env -C "$R" python3 -c '
import json, os
from pathlib import Path
links = json.loads(Path(".preview/links.json").read_text())
if not isinstance(links, dict) or not links:
    raise SystemExit(1)
for name, target in links.items():
    path = Path(name)
    if not path.is_symlink() or os.readlink(path) != target or not path.exists():
        raise SystemExit(1)
' 2>/dev/null || refuse 'runtime: packaged link check failed'
for executable in "$NATIVE" "$BUN" "$R/.preview/node/bin/node" "$PG/postgres" "$PG/initdb" "$PG/psql" "$PG/pg_isready" "$T/dispatch-native-exec.sh"; do
  [[ -x $executable ]] || refuse 'runtime: a pinned launch executable is missing'
done
if ! run 5 "$BUN" --version >/dev/null 2>&1 || ! run 5 node --version >/dev/null 2>&1; then
  refuse 'runtime: packaged interpreters cannot run'
fi
[[ -s /usr/share/postgresql/18/extension/pg_textsearch.control && -s /usr/lib/postgresql/18/lib/pg_textsearch.so ]] ||
  refuse 'runtime: packaged PostgreSQL 18 pg_textsearch is unavailable'
getent passwd 1000 >/dev/null || refuse 'runtime: image must provide a passwd entry for uid 1000'

# This mount belongs only to this server. A fresh database is not exposed over TCP.
mkdir "$W" || refuse 'runtime: need fresh writable server scratch'
mkdir "$W/home" "$W/tmp" "$W/pg" "$W/logs" || fail 'runtime: could not initialize server scratch'
export HOME="$W/home" TMPDIR="$W/tmp"
readonly LOGS=$W/logs
readonly DSN="postgres://postgres@localhost/dispatch_preview?host=$W/pg&port=55432&sslmode=disable"
run 30 env -i PATH="$PATH" HOME="$HOME" TMPDIR="$TMPDIR" LC_ALL=C "$PG/initdb" -D "$W/pg/data" \
  --username=postgres --auth-local=trust --auth-host=reject --encoding=UTF8 --no-sync \
  >"$LOGS/initdb.log" 2>&1 || fail 'postgres: initdb failed'
env -i PATH="$PATH" HOME="$HOME" TMPDIR="$TMPDIR" LC_ALL=C "$PG/postgres" -D "$W/pg/data" \
  -k "$W/pg" -p 55432 -c listen_addresses= -c shared_preload_libraries=pg_textsearch \
  -c dynamic_shared_memory_type=mmap \
  >"$LOGS/postgres.log" 2>&1 &
pg=$!
for _ in {1..100}; do
  kill -0 "$pg" 2>/dev/null || fail 'postgres: server stopped during startup'
  env -i PATH="$PATH" "$PG/pg_isready" -q -h "$W/pg" -p 55432 -U postgres && break
  sleep 0.1
done
sql() {
  run 10 env -i PATH="$PATH" HOME="$HOME" LC_ALL=C "$PG/psql" -Xq -v ON_ERROR_STOP=1 \
    -h "$W/pg" -p 55432 -U postgres -d "$1" -c "$2" >>"$LOGS/postgres.log" 2>&1
}
if ! sql postgres 'create database dispatch_preview' ||
  ! sql dispatch_preview 'create extension vector' ||
  ! sql dispatch_preview 'create extension pg_textsearch'; then
  fail 'postgres: could not create the database and required extensions'
fi

# The ordinary browser harness deliberately scrubs DISPATCH_AGENT_*. Pass only these reviewed
# stage inputs to its prebuilt-executable seam; the adapter execs the archive's native binary.
env -i -C "$R/packages/dispatch" PATH="$PATH" HOME="$HOME" TMPDIR="$TMPDIR" LC_ALL=C \
  DATABASE_URL="$DSN" PREVIEW_LOG_DIR="$LOGS" DISPATCH_E2E_PORT=8766 DISPATCH_E2E_AGENT_SECRETS_URL= \
  DISPATCH_E2E_SERVER_BIN="$T/dispatch-native-exec.sh" \
  PREVIEW_MAIN_SEEDS='seedConversationState seedWholeIssueAdvancing seedWholeIssue' \
  S7A_LISTEN_ADDR="$DISPATCH_AGENT_LISTEN_ADDR" S7A_CERT_FILE="$DISPATCH_AGENT_TLS_CERT_FILE" \
  S7A_KEY_FILE="$DISPATCH_AGENT_TLS_KEY_FILE" S7A_ISSUER="$DISPATCH_AGENT_OIDC_ISSUER" \
  S7A_AUDIENCE="$DISPATCH_AGENT_OIDC_AUDIENCE" S7A_NAMESPACE="$DISPATCH_AGENT_NAMESPACE" \
  S7A_WORKER="$DISPATCH_AGENT_SERVICE_ACCOUNT" S7A_CHAT_TOKEN_FILE="$DISPATCH_AGENT_CHAT_TOKEN_FILE" \
  "$BUN" e2e/preview-instance.ts >"$LOGS/instance.log" 2>&1 &
harness=$!

boot_limit=$((SECONDS + 120))
while ! seed=$(grep -m1 '^PREVIEW-SEEDED ' "$LOGS/instance.log"); do
  kill -0 "$harness" 2>/dev/null || fail 'seed: harness stopped before seeding'
  (( SECONDS < boot_limit )) || fail 'seed: no startup receipt before timeout'
  sleep 0.2
done
key=$(jq -er --arg base "$LOCAL" 'select(.baseUrl == $base and .layoutSeeds == true and .kept != true) | .main.key | select(test("^[A-Z]+-[0-9]+$"))' <<<"${seed#PREVIEW-SEEDED }") ||
  fail 'seed: startup receipt does not identify a newly seeded issue'

env -i -C "$R/packages/dispatch" PATH="$PATH" HOME="$HOME" TMPDIR="$TMPDIR" LC_ALL=C \
  PREVIEW_TARGET="$LOCAL" PREVIEW_PROXY_PORT=8768 PREVIEW_PROXY_LISTEN=0.0.0.0 PREVIEW_SERVICE="$PREVIEW_SERVICE" \
  "$BUN" e2e/preview-proxy.ts >"$LOGS/proxy.log" 2>&1 &
proxy=$!

http() { curl -q --noproxy '*' -fsS --max-time 2 "$@"; }
check_http() {
  local url=$1 jar=$2
  shift 2
  http "$@" "$url/healthz" | jq -e --arg head "$COMMIT" '.ok == true and .commit == $head' >/dev/null &&
    http "$@" -c "$jar" -o /dev/null "$url/auth/_dev/signin?login=alice&next=/" &&
    http "$@" -b "$jar" "$url/auth/whoami" | jq -e '.login == "alice"' >/dev/null &&
    http "$@" -b "$jar" "$url/api/v1/issues/$key" | jq -e --arg key "$key" '.key == $key' >/dev/null
}
check_http "$LOCAL" "$W/local.cookies" 2>/dev/null || fail 'local HTTP: commit, sign-in or seeded issue check failed'
svc="$PREVIEW_SERVICE.svc.cluster.local"
while ! check_http "http://$svc" "$W/service.cookies" --connect-to "$svc:80:$PREVIEW_POD_IP:8768" 2>/dev/null; do
  kill -0 "$proxy" 2>/dev/null || fail 'Service HTTP: proxy stopped before sign-in'
  (( SECONDS < boot_limit )) || fail 'Service HTTP: commit, sign-in or seeded issue check failed'
  sleep 0.2
done
run 5 openssl s_client -brief -connect "$PREVIEW_POD_IP:8767" -servername "$tls_name" \
  -verify_hostname "$tls_name" -verify_return_error "${ca[@]}" </dev/null >/dev/null 2>&1 ||
  fail 'private TLS: Dispatch listener did not complete a verified handshake'
check_deadline
for pid in "$pg" "$harness" "$proxy"; do kill -0 "$pid" 2>/dev/null || fail 'a server process stopped during startup'; done
printf 'PREVIEW-RESTORED source=image commit=%s archive_sha256=%s at=%s\n' "$COMMIT" "$ARCHIVE_SHA256" "$(date -u +%FT%TZ)"
printf 'PREVIEW-SERVING commit=%s deadline=%s issue=%s\n' "$COMMIT" "$PREVIEW_DEADLINE" "$key"
wait -n "$pg" "$harness" "$proxy" || true
fail 'a server process stopped unexpectedly'
