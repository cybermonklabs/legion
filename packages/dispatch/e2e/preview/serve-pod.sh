#!/usr/bin/env bash
set -euo pipefail
R=/work/legion
T=$R/.preview
W=/work/run
LOGS=$W/logs
PG=/usr/lib/postgresql/18/bin
PORT=8766
PROXY_PORT=8767
mkdir -p "$LOGS" "$W/tmp" "$W/pg" "$W/tailscale"
export PATH="$T/bin:$PATH" TMPDIR=$W/tmp
stamp() { date -u +%FT%TZ; }
TAILSCALE_SOCKET=$W/tailscale/sock
ts() { tailscale --socket="$TAILSCALE_SOCKET" "$@"; }
# shellcheck source=packages/dispatch/e2e/preview/tailnet-join.sh
. "$R/packages/dispatch/e2e/preview/tailnet-join.sh"
# shellcheck source=packages/dispatch/e2e/preview/postgres.sh
. "$R/packages/dispatch/e2e/preview/postgres.sh"
pids=()
stop() {
  trap - TERM INT
  echo "PREVIEW-STOPPING at=$(stamp)"
  timeout 10 tailscale --socket="$TAILSCALE_SOCKET" logout 2> /dev/null || true
  for pid in "${pids[@]}"; do kill "$pid" 2> /dev/null || true; done
  wait || true
  "$PG/pg_ctl" -D "$W/pg/data" --mode fast --timeout 20 stop > /dev/null || true
  echo "PREVIEW-STOPPED at=$(stamp) status=$1"
  exit "$1"
}
fail() {
  echo "PREVIEW-FAILED $1"
  for log in "$LOGS"/*.log; do echo "--- $log"; tail -n 60 "$log"; done
  stop 1
}
trap 'stop 0' TERM INT

preview_postgres "$PG" "$W/pg" 55432 "$LOGS"
psql -X -q -v ON_ERROR_STOP=1 "$DATABASE_URL" -c 'create extension vector'

(cd "$R/packages/dispatch" && DISPATCH_E2E_PORT=$PORT DISPATCH_E2E_AGENT_SECRETS_URL='' \
  DISPATCH_E2E_SERVER_BIN="$T/bin/dispatch-server" PREVIEW_LOG_DIR="$LOGS" \
  exec bun e2e/preview/preview-instance.ts) > "$LOGS/instance.log" 2>&1 &
pids+=($!)
for _ in $(seq 600); do
  grep -q '^PREVIEW-DISPATCH ' "$LOGS/instance.log" && break
  kill -0 "${pids[0]}" 2> /dev/null || fail "the harness stopped before it served"
  sleep 1
done
grep -q '^PREVIEW-DISPATCH ' "$LOGS/instance.log" || fail "the harness did not serve within 600 s"
curl -fsS "http://127.0.0.1:$PORT/healthz" | jq -e --arg c "$COMMIT" '.ok == true and .commit == $c' > /dev/null ||
  fail "healthz does not answer ok for $COMMIT"
echo "PREVIEW-SERVING commit=$COMMIT at=$(stamp)"

tailscaled --tun=userspace-networking --state=mem: --statedir="$W/tailscale" --socket="$W/tailscale/sock" \
  > "$LOGS/tailscaled.log" 2>&1 &
pids+=($!)
for _ in $(seq 50); do ts status --json > /dev/null 2>&1 && break; sleep 0.2; done
tailnet_join || fail "the pod could not join the tailnet with its ServiceAccount token: the PREVIEW-TAILSCALE-JOIN line above names the step"
name=$(ts status --json | jq -r '.Self.DNSName | rtrimstr(".")')
(cd "$R/packages/dispatch" && PREVIEW_TARGET="http://127.0.0.1:$PORT" PREVIEW_HOST="$name" \
  PREVIEW_PROXY_PORT=$PROXY_PORT exec bun e2e/preview/preview-proxy.ts) > "$LOGS/proxy.log" 2>&1 &
pids+=($!)
ts serve --bg --https=443 "http://127.0.0.1:$PROXY_PORT" > "$LOGS/serve.log" 2>&1 || fail "tailscale serve was refused"
# Tailscale asks for the certificate on the first visit, which can outlast the browser's handshake.
certified=no
for try in 1 2 3; do
  began=$SECONDS
  if timeout 120 tailscale --socket="$TAILSCALE_SOCKET" cert --cert-file "$W/tailscale/cert.pem" \
    --key-file "$W/tailscale/key.pem" "$name" > "$LOGS/cert.log" 2>&1; then
    certified=yes
    break
  fi
  echo "PREVIEW-CERTIFICATE-RETRY try=$try seconds=$((SECONDS - began)): $(tail -n 3 "$LOGS/cert.log" | tr '\n' ' ')"
  sleep 5
done
[[ $certified == yes ]] || fail "no certificate for $name, so every visit would hang in the handshake"
echo "PREVIEW-CERTIFICATE name=$name seconds=$((SECONDS - began))"
timeout 30 tailscale --socket="$TAILSCALE_SOCKET" netcheck 2>&1 | sed 's/^/PREVIEW-NETCHECK /' || true
(tail -n +1 -F "$LOGS/tailscaled.log" 2> /dev/null | sed -u 's/^/TAILSCALED /') &
echo "PREVIEW-TAILNET-UP name=$name at=$(stamp)"
echo "PREVIEW-OPEN https://$name/"

wait -n "${pids[@]}" || true
fail "a preview process stopped by itself"
