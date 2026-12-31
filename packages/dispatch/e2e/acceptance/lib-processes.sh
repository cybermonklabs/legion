# shellcheck shell=bash

# shellcheck source-path=SCRIPTDIR source=lib-baseline.sh
. "$(dirname "${BASH_SOURCE[0]}")/lib-baseline.sh"

e2e_dir="$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")/.." && pwd)"
readonly e2e_dir
readonly listen_limit=180

pids=()
server_pid=""
broker_port=""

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

fail_with_log() {
  fail "$1" "$2" "$3; the last lines of its log: $(tail -n 20 "$4" 2>/dev/null)"
}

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

start_fakes() {
  start_fake "fake Envoy" fake-envoy.ts
  envoy_port="$fake_port"
  start_fake "fake GitHub" fake-github.ts
  github_port="$fake_port"
}

# Dispatch takes a daemon's role holders only from a broker token that proves the daemon
# session (hold_roles in lib.sh). A driver that calls hold_roles starts this broker before
# boot_server, and each server it boots then reads it.
start_fake_broker() {
  start_fake "fake secrets broker" fake-broker.ts
  broker_port="$fake_port"
}

record_fixture_repository_id() {
  local project_key="$1" repo="$2" id="$3" path actual
  path="/api/v2/projects/$project_key"
  person_send PATCH "$path" "$(jq -cn --arg repo "$repo" '{default_repository: $repo}')"
  want_status 200 setup "record $repo as $project_key's default repository"
  person_send PATCH "$path" '{"default_repository": null}'
  want_status 200 setup "clear $project_key's default repository so the issue uses its explicit repository"
  psql_run setup "read the GitHub repository ID recorded for $repo" -v project="$project_key" -v repo="$repo" <<'SQL'
select repository_id from project_repository_ids where project = :'project' and repo = lower(:'repo');
SQL
  actual="$(<"$work/psql.out")"
  [[ "$actual" == "$id" ]] ||
    fail setup "Dispatch records GitHub repository ID $id for $project_key's $repo" "read '${actual:-no ID}'"
  pass setup "Dispatch recorded GitHub repository ID $id for $project_key's $repo"
}

start_nats() {
  local pid line
  mkdir -p "$work/bin" "$work/nats-store"
  go -C "$e2e_dir/../../envoy" build $("$e2e_dir/../../envoy/scripts/nats-server-stamp.sh") -o "$work/bin/natsd" ./internal/testnats/cmd/natsd >"$work/natsd-build.log" 2>&1 ||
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

start_ci_listener() {
  local pid healthy_by
  mkdir -p "$work/bin"
  { go -C "$e2e_dir/../../envoy" build -o "$work/bin/" ./cmd/listener &&
    go -C "$e2e_dir/../../envoy" build $("$e2e_dir/../../envoy/scripts/nats-server-stamp.sh") -o "$work/bin/" ./internal/testnats/cmd/fixturebuckets; } >"$work/listener-build.log" 2>&1 ||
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

boot_server() {
  local waited=0 addr broker=(DISPATCH_E2E_AGENT_SECRETS_URL=)
  [[ -z "$broker_port" ]] || broker=(FAKE_BROKER_PORT="$broker_port")
  env -u DISPATCH_E2E_PORT -u DISPATCH_E2E_PROCESSES -u DISPATCH_E2E_SIGNIN -u DISPATCH_E2E_LISTEN_FROM \
    -u DISPATCH_E2E_AGENT_SECRETS_URL \
    DATABASE_URL="$database_url" FAKE_ENVOY_PORT="$envoy_port" FAKE_GITHUB_PORT="$github_port" \
    "${broker[@]}" DISPATCH_E2E_SERVER_BIN="$3" \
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

stop_processes() {
  local pid
  baseline_stop_pid "$server_pid"
  server_pid=""
  for pid in "${pids[@]}"; do
    baseline_stop_pid "$pid"
  done
}
