#!/usr/bin/env bash
# Capture the standby lines a Dispatch process writes when it starts beside a process of this tree
# that holds both delivery durables: once for the previous release (P) and once for this tree's own
# build (the same-build pairing). Run to capture these fixtures; the processes are started as
# cmd/dispatch's startDispatchProcessWith and githubAppEnv start them, on a database migrated in
# production's order (P first, then this tree), with one NATS server.
set -u
D=$(cd "$(dirname "$0")" && pwd)
H_BIN=$D/h-envoy-dispatch
P_BIN=$D/p-envoy-dispatch
P_COMMIT=60de74e9deec4bd95d3b11e6efc097ec19223efe
NPORT=14731
MPORT=18731
# The agent bearer the harness gives every process: dispatchTestAgentToken in cmd/dispatch's
# shutdown_test.go, read from there so the two stay one value.
AGENT_BEARER=$(sed -n 's/^const dispatchTestAgentToken = "\(.*\)"$/\1/p' "$LEGION_WORKSPACE/packages/envoy/cmd/dispatch/shutdown_test.go")
[[ -n "$AGENT_BEARER" ]] || { echo "no dispatchTestAgentToken in shutdown_test.go"; exit 1; }
pids=()
cleanup() {
  for pid in "${pids[@]}"; do kill -TERM "$pid" 2>/dev/null; done
  for pid in "${pids[@]}"; do wait "$pid" 2>/dev/null; done
  [[ -n "${DB:-}" ]] && dropdb -h 127.0.0.1 -p 5433 -U legion_test --if-exists "$DB"
}
trap cleanup EXIT

mkdir -p "$D/nats"
(cd "$LEGION_WORKSPACE/packages/envoy" && exec go run github.com/nats-io/nats-server/v2@v2.15.1 -js -p "$NPORT" -m "$MPORT" -sd "$D/nats") >"$D/nats.log" 2>&1 &
pids+=($!)
for _ in $(seq 120); do curl -fsS "http://127.0.0.1:$MPORT/healthz" >/dev/null 2>&1 && break; sleep 1; done
curl -fsS "http://127.0.0.1:$MPORT/healthz" >/dev/null || { echo "nats did not start"; cat "$D/nats.log"; exit 1; }

DB=infra7859_cap_$(date +%s)
createdb -h 127.0.0.1 -p 5433 -U legion_test "$DB" || exit 1
DBURL="postgres://legion_test@127.0.0.1:5433/$DB?sslmode=disable"

openssl genrsa -traditional -out "$D/app.pem" 2048 2>/dev/null || exit 1
PEM_B64=$(base64 -w0 "$D/app.pem")

# start <name> <binary> <port>: starts one process, its output in $D/<name>.log, and echoes its pid.
start() {
  local name=$1 bin=$2 port=$3 home=$D/home-$1
  mkdir -p "$home/web"
  env -i PATH="$PATH" HOME="$home" XDG_CONFIG_HOME="$home" XDG_DATA_HOME="$home" \
    DATABASE_URL="$DBURL" DISPATCH_AGENT_TOKEN="$AGENT_BEARER" \
    DISPATCH_IDENTITY=header:X-Dispatch-User DISPATCH_IDENTITY_HEADER_TRUSTED=1 \
    DISPATCH_LISTEN_HOST=127.0.0.1 DISPATCH_PORT="$port" DISPATCH_WEB_DIST="$home/web" \
    DISPATCH_TEST_HOOKS=1 NATS_URLS="nats://127.0.0.1:$NPORT" DISPATCH_SIGNING_KEY=multiprocess-signing-key \
    DISPATCH_APP_CLIENT_ID=Iv1.multiprocess DISPATCH_APP_ID=4242 DISPATCH_APP_SLUG=multiprocess \
    DISPATCH_APP_PEM_B64="$PEM_B64" DISPATCH_GITHUB_API_BASE=http://127.0.0.1:9 \
    "$bin" >"$D/$name.log" 2>&1 &
  pids+=($!)
  echo $!
}

healthy() { # healthy <port> <name>
  for _ in $(seq 180); do
    curl -fsS "http://127.0.0.1:$1/healthz" >/dev/null 2>&1 && return 0
    sleep 1
  done
  echo "$2 never answered /healthz"; tail -n 40 "$D/$2.log"; return 1
}

has_lines() { # has_lines <log> <message>: the message for both delivery durables
  grep -F "$2" "$1" | grep -q 'name=delivery-events' && grep -F "$2" "$1" | grep -q 'name=delivery-jobs'
}

wait_lines() { # wait_lines <name> <message>
  for _ in $(seq 120); do has_lines "$D/$1.log" "$2" && return 0; sleep 1; done
  echo "$1 never logged '$2' for both delivery durables"; tail -n 60 "$D/$1.log"; return 1
}

# 1. The previous release migrates the empty database, as production's order has it, and stops.
pid=$(start migrate-p "$P_BIN" 18901)
healthy 18901 migrate-p || exit 1
kill -TERM "$pid"; wait "$pid" 2>/dev/null
# 2. This tree migrates it forward, creates and holds both delivery durables.
start holder-h "$H_BIN" 18902 >/dev/null
healthy 18902 holder-h || exit 1
wait_lines holder-h 'NATS consumer bound' || exit 1
# 3. The previous release starts beside it and stands by.
start standby-p "$P_BIN" 18903 >/dev/null
healthy 18903 standby-p || exit 1
wait_lines standby-p 'standing by' || exit 1
# 4. This tree's own build starts beside it and stands by (the same-build pairing).
start standby-h "$H_BIN" 18904 >/dev/null
healthy 18904 standby-h || exit 1
wait_lines standby-h 'standing by' || exit 1

grep -F 'dispatch delivery:' "$D/standby-p.log" >"$D/previous-${P_COMMIT:0:12}.txt"
grep -F 'dispatch delivery:' "$D/standby-h.log" >"$D/same.txt"
echo "captured:"; wc -l "$D/previous-${P_COMMIT:0:12}.txt" "$D/same.txt"
