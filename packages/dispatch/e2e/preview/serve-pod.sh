#!/usr/bin/env bash
# The preview's serving pod, which serve-job.yaml runs from the tree build.sh archived (README.md,
# "Serve"): a Postgres on loopback, the browser suite's harness with its dev sign-in on
# 127.0.0.1:8766 (preview-instance.ts), and a tailnet node, tag:dispatch-preview by the pod's own
# ServiceAccount token (tailnet-join.sh), that serves it at https://$PREVIEW_HOSTNAME.<tailnet>/
# through preview-proxy.ts. Lines a reader acts on start with PREVIEW-: PREVIEW-OPEN is the
# address, PREVIEW-FAILED names what stopped the pod.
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

# A port-forward reaches each port the pod listens on, loopback ports included, and team accounts
# may port-forward to this pod. Postgres's superuser can run a command (COPY ... FROM PROGRAM) and
# read a file (pg_read_file), the tailnet token among them, so a TCP connection needs a password
# made here, which only the pod's own environment holds. The socket under $W/pg, which no port
# reaches, stays trust.
pg_umask=$(umask)
umask 077
pg_password=$(head -c 32 /dev/urandom | base64 | tr -dc 'A-Za-z0-9')
printf '%s\n' "$pg_password" > "$W/pg/password"
"$PG/initdb" -D "$W/pg/data" --username postgres --auth-local=trust --auth-host=scram-sha-256 --pwfile="$W/pg/password" --encoding=UTF8 --no-sync > "$LOGS/initdb.log"
rm -f "$W/pg/password"
umask "$pg_umask"
pg_options="-p 55432 -k $W/pg -c listen_addresses=127.0.0.1 -c fsync=off -c synchronous_commit=off -c full_page_writes=off"
"$PG/pg_ctl" -D "$W/pg/data" -l "$LOGS/postgres.log" --wait --timeout 120 -o "$pg_options" start
psql -X -q -v ON_ERROR_STOP=1 "postgres://postgres:$pg_password@127.0.0.1:55432/postgres?sslmode=disable" -c 'create database dispatch_preview'
export DATABASE_URL="postgres://postgres:$pg_password@127.0.0.1:55432/dispatch_preview?sslmode=disable"
unset pg_password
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
echo "PREVIEW-TAILNET-UP name=$name at=$(stamp)"
echo "PREVIEW-OPEN https://$name/"

# A process that stops by itself ends the pod, with its logs.
wait -n "${pids[@]}" || true
fail "a preview process stopped by itself"
