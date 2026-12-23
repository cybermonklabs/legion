# shellcheck shell=bash
# The processes a driver starts itself over a database of the run's own: the two fakes
# e2e/run-server.sh needs and each server it runs, and, for a driver that needs them, a NATS server
# with JetStream (start_nats) and the real GitHub webhook listener over it (start_ci_listener),
# every one on a port the kernel chooses. Sourced, never run. It sources lib-baseline.sh, whose
# baseline_stop_pid stops each process, and through it lib.sh, whose `fail` and `pass` every
# function here prints with.
#
# It reads the caller's `driver`, `work` and `database_url`. It keeps the pid of each fake, of the
# NATS server and of the listener in `pids` and that of the server boot_server started last in
# `server_pid`, which stop_processes, called from the caller's cleanup trap, stops.

# shellcheck source-path=SCRIPTDIR source=lib-baseline.sh
. "$(dirname "${BASH_SOURCE[0]}")/lib-baseline.sh"

# The directory that holds run-server.sh and the fakes.
e2e_dir="$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")/.." && pwd)"
readonly e2e_dir
# How long a process gets to print the line that says it listens. A server's first boot migrates a
# whole schema from empty, the longest this wait covers.
readonly listen_limit=180

pids=()
server_pid=""

# require_local_database sets $database_host to the host DATABASE_URL names, and refuses one that is
# not this machine: a server's dev sign-in refuses it, and the driver writes rows of its store.
require_local_database() {
  database_host="${database_url#*://}"
  database_host="${database_host#*@}"
  database_host="${database_host%%[:/?]*}"
  case "$database_host" in
    127.0.0.1 | ::1 | localhost) ;;
    *)
      printf 'DATABASE_URL names the host %s, which is not this machine: a server'"'"'s dev sign-in refuses it, and %s writes rows of its store\n' \
        "$database_host" "$driver" >&2
      exit 2
      ;;
  esac
}

# fail_with_log SECTION WHAT OBSERVED LOG: fail, with the last lines of LOG after OBSERVED.
fail_with_log() {
  fail "$1" "$2" "$3; the last lines of its log: $(tail -n 20 "$4" 2>/dev/null)"
}

# await_line SECTION WHAT PID LOG PATTERN: waits for PATTERN in LOG while PID lives, for up to
# $listen_limit seconds, and sets $line to the first line holding it.
await_line() {
  local waited=0
  until line="$(grep -m 1 -E "$5" "$4" 2>/dev/null)"; do
    kill -0 "$3" 2>/dev/null || fail_with_log "$1" "$2" "the process stopped before it printed /$5/" "$4"
    [[ "$waited" -lt $((listen_limit * 2)) ]] ||
      fail_with_log "$1" "$2" "no line /$5/ after $listen_limit s" "$4"
    sleep 0.5
    waited=$((waited + 1))
  done
}

# await_entry SECTION WHAT PID LOG CONDITION: waits as await_line does for a line of a Dispatch
# server's LOG that CONDITION, a jq condition over the line's fields, holds for, in either form a
# build writes (lib.sh's line_fields), and sets $line to the first such line. A server binary a
# driver is handed can be another build than this tree's, so LOG can hold either form.
await_entry() {
  local waited=0
  until line="$(jq -Rrn "$entry_fields"'first(inputs | . as $raw | line_fields | select('"$5"') | $raw)' "$4" 2>/dev/null)" &&
    [[ -n "$line" ]]; do
    kill -0 "$3" 2>/dev/null || fail_with_log "$1" "$2" "the process stopped before it logged a line where $5" "$4"
    [[ "$waited" -lt $((listen_limit * 2)) ]] ||
      fail_with_log "$1" "$2" "no line where $5 after $listen_limit s" "$4"
    sleep 0.5
    waited=$((waited + 1))
  done
}

# start_fake NAME FILE: starts the fake e2e/FILE on a port the OS chooses, which its own line
# reports, and sets $fake_port to it.
start_fake() {
  env -u FAKE_ENVOY_PORT -u FAKE_GITHUB_PORT -u FAKE_BROKER_PORT -u FAKE_EMBEDDER_PORT \
    -u DISPATCH_E2E_STACKS -u DISPATCH_E2E_STACK_COUNT -u DATABASE_URL \
    bun "$e2e_dir/$2" >"$work/$1.log" 2>&1 &
  pids+=("$!")
  await_line setup "start the $1" "$!" "$work/$1.log" "listener on 127\.0\.0\.1:[0-9]+"
  fake_port="${line##*:}"
  [[ "$fake_port" =~ ^[0-9]+$ ]] || fail setup "start the $1" "its line reads: $line"
  printf '%s: the %s listens on 127.0.0.1:%s\n' "$driver" "$1" "$fake_port"
}

# start_fakes: starts the fake Envoy and the fake GitHub, which run-server.sh requires, and sets
# $envoy_port and $github_port. No secrets broker is started: boot_server turns the credential
# feature off, which no driver here reads.
start_fakes() {
  start_fake "fake Envoy" fake-envoy.ts
  envoy_port="$fake_port"
  start_fake "fake GitHub" fake-github.ts
  github_port="$fake_port"
}

# start_nats: builds natsd, packages/envoy's one nats-server for a shell script
# (internal/testnats/cmd/natsd, the nats-server its go.mod pins, with JetStream on, on a loopback
# address it claims for itself, 127.0.0.1 off Linux), as scripts/e2e/dispatch-claimant-delivery.sh
# builds it for its Dispatch, and starts it on a port the kernel picks (-p -1), its store under
# $work, with -envoy-stream, so ENVOY_NOTIFICATIONS exists before Dispatch starts. It sets
# $nats_url from the <address>:<port> natsd names on its client line, and its pid joins the fakes'
# (pids), so stop_processes stops it with them. run-server.sh starts a server's events outbox only
# for a server it hands a NATS (DISPATCH_E2E_NATS_URLS), and that publisher is the one writer of a
# role's node and its page beside the row that addresses the role (outbox.deliveredGraph).
start_nats() {
  local pid line
  mkdir -p "$work/bin" "$work/nats-store"
  go -C "$e2e_dir/../../envoy" build -o "$work/bin/natsd" ./internal/testnats/cmd/natsd >"$work/natsd-build.log" 2>&1 ||
    fail setup "build packages/envoy's ./internal/testnats/cmd/natsd" "go build exited non-zero: $(tail -n 20 "$work/natsd-build.log")"
  "$work/bin/natsd" -envoy-stream -p -1 -store_dir "$work/nats-store" >"$work/nats.log" 2>&1 &
  pid="$!"
  pids+=("$pid")
  await_line setup "start the NATS server" "$pid" "$work/nats.log" 'natsd: provisioned ENVOY_NOTIFICATIONS'
  line="$(grep -m 1 -E 'Listening for client connections on [^ ]+:[0-9]+$' "$work/nats.log")" ||
    fail_with_log setup "start the NATS server" "it logged no client address" "$work/nats.log"
  nats_url="nats://${line##* }"
  [[ "$nats_url" =~ ^nats://127(\.[0-9]+){3}:[0-9]+$ ]] || fail setup "start the NATS server" "its line reads: $line"
  readonly nats_url
  printf '%s: natsd, a NATS server with JetStream, listens on %s (pid %s)\n' "$driver" "$nats_url" "$pid"
}

# start_ci_listener: starts the real GitHub webhook listener over the run's NATS ($nats_url, which
# start_nats sets), as a deployment's envoy-listener takes GitHub's check deliveries: it builds
# the listener (./cmd/listener) and fixturebuckets (./internal/testnats/cmd/fixturebuckets) from
# packages/envoy into $work/bin in one go build, since e2e/run-github-listener.sh looks for
# fixturebuckets beside the listener, makes a throwaway webhook secret ($listener_secret), and
# starts e2e/run-github-listener.sh, which provisions every bucket the listener copies,
# envoy_ci_state among them, before the listener starts, logging to $work/listener.log. Its pid
# joins the fakes' (pids). It sets $listener_url from the address of the listener's line
# `envoy-listener listening`, and then waits, polling GET /healthz every 0.5 s for at most 30 s,
# until the listener answers `"status":"healthy"`, as e2e/github-events.ts's waitForListener does:
# the listener logs its listening line before it connects to NATS, and its webhook route answers
# 503 until then. A listener not healthy by then fails setup with its log's last lines.
start_ci_listener() {
  local pid healthy_by
  mkdir -p "$work/bin"
  go -C "$e2e_dir/../../envoy" build -o "$work/bin/" ./cmd/listener ./internal/testnats/cmd/fixturebuckets >"$work/listener-build.log" 2>&1 ||
    fail setup "build packages/envoy's ./cmd/listener and ./internal/testnats/cmd/fixturebuckets" "go build exited non-zero: $(tail -n 20 "$work/listener-build.log")"
  listener_secret="$(openssl rand -hex 32)"
  readonly listener_secret
  DISPATCH_E2E_LISTENER_BIN="$work/bin/listener" DISPATCH_E2E_NATS_URLS="$nats_url" \
    DISPATCH_E2E_GITHUB_WEBHOOK_SECRET="$listener_secret" \
    bash "$e2e_dir/run-github-listener.sh" >"$work/listener.log" 2>&1 &
  pid="$!"
  pids+=("$pid")
  await_line setup "start the GitHub webhook listener" "$pid" "$work/listener.log" '"msg":"envoy-listener listening"'
  [[ "$line" =~ \"addr\":\"(127\.0\.0\.1:[0-9]+)\" ]] ||
    fail_with_log setup "start the GitHub webhook listener" "its line names no address: $line" "$work/listener.log"
  listener_url="http://${BASH_REMATCH[1]}"
  readonly listener_url
  healthy_by=$((SECONDS + 30))
  until curl -sS --max-time 1 "$listener_url/healthz" 2>/dev/null | grep -q '"status":"healthy"'; do
    kill -0 "$pid" 2>/dev/null || fail_with_log setup "the GitHub webhook listener answers healthy" "the listener stopped" "$work/listener.log"
    [[ "$SECONDS" -lt "$healthy_by" ]] ||
      fail_with_log setup "the GitHub webhook listener answers healthy" "GET $listener_url/healthz did not answer healthy in 30 s" "$work/listener.log"
    sleep 0.5
  done
  printf '%s: envoy-listener serves GitHub webhooks at %s/webhook/github, healthy (pid %s)\n' "$driver" "$listener_url" "$pid"
}

# post_github_webhook EVENT DELIVERY BODY: posts BODY to the listener's webhook route
# ($listener_url/webhook/github, start_ci_listener) as GitHub delivers it, with X-GitHub-Event
# EVENT, X-GitHub-Delivery DELIVERY and X-Hub-Signature-256, BODY's HMAC-SHA256 under
# $listener_secret, which python3 reads from its environment, so the key is on no command line. It
# fails the section `webhook` unless the listener answers 200.
post_github_webhook() {
  local signature status
  printf '%s' "$3" >"$work/webhook-body"
  signature="$(LISTENER_SECRET="$listener_secret" python3 -c 'import hashlib, hmac, os, sys
print(hmac.new(os.environ["LISTENER_SECRET"].encode(), sys.stdin.buffer.read(), hashlib.sha256).hexdigest())' <"$work/webhook-body")" ||
    fail webhook "sign the $1 delivery $2" "python3 exited non-zero"
  status="$(curl -sS --max-time 30 -o "$work/webhook-answer" -w '%{http_code}' -X POST \
    -H 'Content-Type: application/json' -H "X-GitHub-Event: $1" -H "X-GitHub-Delivery: $2" \
    -H "X-Hub-Signature-256: sha256=$signature" --data-binary "@$work/webhook-body" \
    "$listener_url/webhook/github" 2>"$work/curl")" || status="curl failed: $(<"$work/curl")"
  [[ "$status" == 200 ]] ||
    fail webhook "the listener takes the signed $1 delivery $2" "it answered $status: $(cat "$work/webhook-answer" 2>/dev/null)"
  pass webhook "the listener took the signed $1 delivery $2"
}

# boot_server SECTION NAME BINARY: starts BINARY with e2e/run-server.sh over the run's database, on a
# port the kernel chooses and held-port.py holds until the server serves on it, with no secrets
# broker and with the dev sign-in key baseline_start made where it made one, so every server of a
# run signs cookies with one key. It sets $server_pid and $base, the server's address, which its
# own listening line names, in either form (listening_addr): BINARY can be a base build.
boot_server() {
  local waited=0 addr
  env -u DISPATCH_E2E_PORT -u DISPATCH_E2E_PROCESSES -u DISPATCH_E2E_SIGNIN -u DISPATCH_E2E_LISTEN_FROM \
    DATABASE_URL="$database_url" FAKE_ENVOY_PORT="$envoy_port" FAKE_GITHUB_PORT="$github_port" \
    DISPATCH_E2E_AGENT_SECRETS_URL= DISPATCH_E2E_SERVER_BIN="$3" \
    DISPATCH_E2E_DEV_SIGNIN_SHARED_KEY="$baseline_signin_key" \
    bash "$e2e_dir/run-server.sh" >"$work/$2.log" 2>&1 &
  server_pid="$!"
  until addr="$(listening_addr "$work/$2.log")"; do
    kill -0 "$server_pid" 2>/dev/null ||
      fail_with_log "$1" "start $2" "the process stopped before it printed its listening line" "$work/$2.log"
    [[ "$waited" -lt $((listen_limit * 2)) ]] ||
      fail_with_log "$1" "start $2" "no listening line after $listen_limit s" "$work/$2.log"
    sleep 0.5
    waited=$((waited + 1))
  done
  base="http://$addr"
  printf '%s: %s, %s, serves %s (pid %s)\n' "$driver" "$2" "$3" "$base" "$server_pid"
}

# stop_processes: stops the server boot_server started last and every fake, for the caller's
# cleanup trap.
stop_processes() {
  local pid
  baseline_stop_pid "$server_pid"
  server_pid=""
  for pid in "${pids[@]}"; do
    baseline_stop_pid "$pid"
  done
}
