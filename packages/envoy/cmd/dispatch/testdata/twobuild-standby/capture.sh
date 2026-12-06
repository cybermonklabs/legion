#!/usr/bin/env bash
# Capture the standby lines a Dispatch process writes when it starts beside a process of this tree
# that holds both delivery durables: once for the previous release (P) and once for this tree's own
# build (the same-build pairing). Run to capture these fixtures; the processes are started as
# cmd/dispatch's startDispatchProcessWith and githubAppEnv start them, on a database migrated in
# production's order (P first, then this tree), with one NATS server.
#
# Build this tree's server, in packages/envoy:
#
#   go build -buildvcs=false -o <path> ./cmd/dispatch
#
# and the previous release's, in packages/envoy of that release's `git archive`:
#
#   go build -ldflags "-X main.buildCommit=<commit>" -o <path> ./cmd/dispatch
#
# Then, with the pod's test Postgres at 127.0.0.1:5433, run:
#
#   H_BIN=<this tree's server> P_BIN=<the previous release's server> \
#     H_COMMIT=<this tree's commit> P_COMMIT=<the previous release's commit> ./capture.sh
#
# The script keeps its scratch (the NATS store, the app key, each process's home and log) in one
# directory under $TMPDIR, removes it on exit, and writes only previous-<P_COMMIT:0:12>.txt and
# same-<H_COMMIT:0:12>.txt beside itself.
set -u
D=$(cd "$(dirname "$0")" && pwd)
: "${H_BIN:?set H_BIN to the server binary of this tree}"
: "${P_BIN:?set P_BIN to the server binary of the previous release}"
: "${H_COMMIT:?set H_COMMIT to the commit the server of this tree was built at}"
: "${P_COMMIT:?set P_COMMIT to the commit the server of the previous release was built at}"
ROOT=$(git -C "$D" rev-parse --show-toplevel) || exit 1
NPORT=14731
MPORT=18731
# The agent bearer the harness gives every process: dispatchTestAgentToken in cmd/dispatch's
# shutdown_test.go, read from there so the two stay one value.
AGENT_BEARER=$(sed -n 's/^const dispatchTestAgentToken = "\(.*\)"$/\1/p' "$ROOT/packages/envoy/cmd/dispatch/shutdown_test.go")
[[ -n "$AGENT_BEARER" ]] || { echo "no dispatchTestAgentToken in shutdown_test.go"; exit 1; }
W=$(mktemp -d "${TMPDIR:-/tmp}/capture-standby.XXXXXX") || exit 1
pids=()
cleanup() {
  for pid in "${pids[@]}"; do kill -TERM "$pid" 2>/dev/null; done
  for pid in "${pids[@]}"; do wait "$pid" 2>/dev/null; done
  [[ -n "${DB:-}" ]] && dropdb -h 127.0.0.1 -p 5433 -U legion_test --if-exists "$DB"
  rm -rf -- "$W"
}
trap cleanup EXIT

mkdir -p "$W/nats"
(cd "$ROOT/packages/envoy" && exec go run github.com/nats-io/nats-server/v2@v2.15.1 -js -p "$NPORT" -m "$MPORT" -sd "$W/nats") >"$W/nats.log" 2>&1 &
pids+=($!)
for _ in $(seq 120); do curl -fsS "http://127.0.0.1:$MPORT/healthz" >/dev/null 2>&1 && break; sleep 1; done
curl -fsS "http://127.0.0.1:$MPORT/healthz" >/dev/null || { echo "nats did not start"; cat "$W/nats.log"; exit 1; }

DB=capture_standby_$(date +%s)
createdb -h 127.0.0.1 -p 5433 -U legion_test "$DB" || exit 1
DBURL="postgres://legion_test@127.0.0.1:5433/$DB?sslmode=disable"

openssl genrsa -traditional -out "$W/app.pem" 2048 2>/dev/null || exit 1
PEM_B64=$(base64 -w0 "$W/app.pem")

# start <name> <binary> <port>: starts one process, its output in $W/<name>.log, and adds its pid
# to pids, last.
start() {
  local name=$1 bin=$2 port=$3 home=$W/home-$1
  mkdir -p "$home/web"
  env -i PATH="$PATH" HOME="$home" XDG_CONFIG_HOME="$home" XDG_DATA_HOME="$home" \
    DATABASE_URL="$DBURL" DISPATCH_AGENT_TOKEN="$AGENT_BEARER" \
    DISPATCH_IDENTITY=header:X-Dispatch-User DISPATCH_IDENTITY_HEADER_TRUSTED=1 \
    DISPATCH_LISTEN_HOST=127.0.0.1 DISPATCH_PORT="$port" DISPATCH_WEB_DIST="$home/web" \
    DISPATCH_TEST_HOOKS=1 NATS_URLS="nats://127.0.0.1:$NPORT" DISPATCH_SIGNING_KEY=multiprocess-signing-key \
    DISPATCH_APP_CLIENT_ID=Iv1.multiprocess DISPATCH_APP_ID=4242 DISPATCH_APP_SLUG=multiprocess \
    DISPATCH_APP_PEM_B64="$PEM_B64" DISPATCH_GITHUB_API_BASE=http://127.0.0.1:9 \
    "$bin" >"$W/$name.log" 2>&1 &
  pids+=($!)
}

healthy() { # healthy <port> <name>
  for _ in $(seq 180); do
    curl -fsS "http://127.0.0.1:$1/healthz" >/dev/null 2>&1 && return 0
    sleep 1
  done
  echo "$2 never answered /healthz"; tail -n 40 "$W/$2.log"; return 1
}

has_lines() { # has_lines <log> <message>: the message for both delivery durables
  grep -F "$2" "$1" | grep -q 'name=delivery-events' && grep -F "$2" "$1" | grep -q 'name=delivery-jobs'
}

wait_lines() { # wait_lines <name> <message>
  for _ in $(seq 120); do has_lines "$W/$1.log" "$2" && return 0; sleep 1; done
  echo "$1 never logged '$2' for both delivery durables"; tail -n 60 "$W/$1.log"; return 1
}

# 1. The previous release migrates the empty database, as production's order has it, and stops.
start migrate-p "$P_BIN" 18901
migrate_pid=${pids[-1]}
healthy 18901 migrate-p || exit 1
kill -TERM "$migrate_pid"; wait "$migrate_pid" 2>/dev/null
# 2. This tree migrates it forward, creates and holds both delivery durables.
start holder-h "$H_BIN" 18902
healthy 18902 holder-h || exit 1
wait_lines holder-h 'NATS consumer bound' || exit 1
# 3. The previous release starts beside it and stands by.
start standby-p "$P_BIN" 18903
healthy 18903 standby-p || exit 1
wait_lines standby-p 'standing by' || exit 1
# 4. This tree's own build starts beside it and stands by (the same-build pairing).
start standby-h "$H_BIN" 18904
healthy 18904 standby-h || exit 1
wait_lines standby-h 'standing by' || exit 1

previous=$D/previous-${P_COMMIT:0:12}.txt
same=$D/same-${H_COMMIT:0:12}.txt
grep -F 'dispatch delivery:' "$W/standby-p.log" >"$previous"
grep -F 'dispatch delivery:' "$W/standby-h.log" >"$same"
echo "captured:"; wc -l "$previous" "$same"
