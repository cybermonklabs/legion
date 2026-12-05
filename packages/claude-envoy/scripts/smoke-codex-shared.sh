#!/usr/bin/env bash
# Run after release from a machine connected to production Envoy and Dispatch.
# Use the requested Codex binary on PATH and an interactive terminal.
set -euo pipefail

unknown() { printf 'UNKNOWN %s\n' "$*" >&2; exit 2; }
fail() { printf 'FAIL %s\n' "$*" >&2; exit 1; }

version="${CODEX_SMOKE_VERSION:-0.171.0}"
model="${CODEX_SMOKE_MODEL:-gpt-5.5}"

for tool in codex dispatch jq tmux; do
  command -v "$tool" >/dev/null || unknown "$tool is required"
done
[[ "$(codex --version)" == "codex-cli $version" ]] || unknown "Use Codex CLI $version"
[[ -t 0 ]] || unknown "Run from an interactive terminal"
[[ "$(uname -s)" == Linux && -r /proc/self/stat && -r /proc/self/cmdline && -r /proc/self/environ ]] ||
  unknown "Linux with readable /proc process files is required for updater cleanup"

work="$(mktemp -d)"
export CODEX_HOME="$work/codex"
mkdir -p "$CODEX_HOME" "$work"/{first,second,overview}
socket="envoy-smoke-${work##*.}"
mux() { tmux -f /dev/null -L "$socket" "$@"; }
# Return 1 for an exited process, including zombies, and 2 when its identity cannot be read.
updater_start() {
  local pid="$1" stat
  local -a fields
  if ! IFS= read -r stat 2>/dev/null <"/proc/$pid/stat"; then
    [[ ! -d "/proc/$pid" ]] && return 1
    printf 'FAIL cleanup could not read updater PID %s start time\n' "$pid" >&2
    return 2
  fi
  read -r -a fields <<<"${stat##*) }"
  [[ "${fields[0]:-}" == Z || "${fields[0]:-}" == X ]] && return 1
  if [[ ! "${fields[19]:-}" =~ ^[0-9]+$ ]]; then
    printf 'FAIL cleanup could not identify updater PID %s\n' "$pid" >&2
    return 2
  fi
  printf '%s\n' "${fields[19]}"
}

stop_updater() {
  local record="$CODEX_HOME/app-server-daemon/daemon-updater.pid"
  local pid started current status signal verified deadline
  if ! pid="$(jq -ers 'select(length == 1) | .[0].pid | select(type == "number") |
    select(. > 1 and . <= 2147483647 and . == floor)' "$record" 2>/dev/null)"; then
    [[ ! -e "$record" ]] && return 0
    printf 'FAIL cleanup could not read updater PID record %s\n' "$record" >&2
    return 1
  fi
  started="$(updater_start "$pid")" || {
    status=$?
    (( status == 1 )) && return 0
    return 1
  }
  for signal in TERM KILL; do
    verified=0
    if jq -en --arg home "$CODEX_HOME" \
      --rawfile command "/proc/$pid/cmdline" --rawfile environment "/proc/$pid/environ" '
        ($command | split("\u0000")) as $argv |
        ($argv[0] | split("/") | last) == "codex" and
        $argv[1:4] == ["app-server", "daemon", "pid-update-loop"] and
        ($environment | split("\u0000") | map(select(startswith("CODEX_HOME=")))) ==
          ["CODEX_HOME=" + $home]' >/dev/null 2>&1; then
      verified=1
    fi
    # Recheck after reading argv and the environment, before either exact-PID signal.
    current="$(updater_start "$pid")" || {
      status=$?
      (( status == 1 )) && return 0
      return 1
    }
    [[ "$current" == "$started" ]] || return 0
    if (( ! verified )); then
      printf 'FAIL cleanup refused unverified native updater PID %s for %s\n' "$pid" "$CODEX_HOME" >&2
      return 1
    fi
    kill -s "$signal" -- "$pid" 2>/dev/null || true
    deadline=$((SECONDS + 5))
    while :; do
      current="$(updater_start "$pid")" || {
        status=$?
        (( status == 1 )) && return 0
        return 1
      }
      [[ "$current" == "$started" ]] || return 0
      (( SECONDS < deadline )) || break
      sleep 0.1
    done
  done
  printf 'FAIL cleanup native updater PID %s did not exit after SIGKILL\n' "$pid" >&2
  return 1
}

cleanup() {
  local status=$?
  mux kill-server 2>/dev/null || true
  codex app-server daemon stop >/dev/null 2>&1 || true
  if stop_updater; then
    rm -rf -- "$work"
  else
    printf 'FAIL cleanup kept temporary Codex home at %s\n' "$CODEX_HOME" >&2
    (( status != 0 )) || status=1
  fi
  exit "$status"
}
trap cleanup EXIT
trap 'exit 2' INT TERM

if [[ -n "${CODEX_SMOKE_CONFIG+x}" ]]; then
  [[ -f "$CODEX_SMOKE_CONFIG" && -r "$CODEX_SMOKE_CONFIG" ]] ||
    unknown "CODEX_SMOKE_CONFIG must name a readable file"
  cp -- "$CODEX_SMOKE_CONFIG" "$CODEX_HOME/config.toml" 2>/dev/null ||
    unknown "Could not copy CODEX_SMOKE_CONFIG into the temporary Codex home"
  codex features list >/dev/null 2>&1 ||
    unknown "Could not load CODEX_SMOKE_CONFIG as a Codex config.toml"
fi

if [[ -n "${CODEX_ENVOY_VERSION:-}" ]]; then
  command -v npm >/dev/null || unknown "npm is required to install the specified plugin release"
  market="$work/market"
  mkdir -p "$market/.agents/plugins" "$market/plugins/codex-envoy"
  archive="$(npm pack --silent --pack-destination "$work" "@sjawhar/codex-envoy@${CODEX_ENVOY_VERSION}")" ||
    unknown "Could not download codex-envoy ${CODEX_ENVOY_VERSION}"
  tar -xf "$work/$archive" --strip-components=1 -C "$market/plugins/codex-envoy" ||
    unknown "Could not unpack codex-envoy ${CODEX_ENVOY_VERSION}"
  cat >"$market/.agents/plugins/marketplace.json" <<'EOF'
{"name":"envoy-smoke","plugins":[{"name":"codex-envoy","source":{"source":"local","path":"./plugins/codex-envoy"}}]}
EOF
  codex plugin marketplace add "$market" || unknown "Could not configure the local marketplace"
  codex plugin add codex-envoy@envoy-smoke || unknown "Could not install the specified codex-envoy release"
else
  codex plugin marketplace add cybermonklabs/legion || unknown "Could not configure the Legion marketplace"
  codex plugin add codex-envoy@legion-plugins || unknown "Could not install the published codex-envoy release"
fi

if [[ -z "${CODEX_SMOKE_CONFIG+x}" ]] && ! codex login status >/dev/null 2>&1; then
  codex login || unknown "Could not sign in to Codex"
fi

roster() {
  dispatch api --path /api/v1/agents | jq -ce 'if type == "array" then . else error("expected agent rows") end'
}
listed() {
  jq -e --arg id "$1" 'any(.[]; .session_id == $id)' <<<"$2" >/dev/null
}
wait_listed() {
  local deadline=$((SECONDS + 10)) rows
  while (( SECONDS <= deadline )); do
    rows="$(roster)" || return 2
    listed "$1" "$rows" && return 0
    sleep 1
  done
  return 1
}
assert_listed() {
  local row="$1" id="$2" status
  wait_listed "$id" && return 0
  status=$?
  (( status == 1 )) || unknown "$row could not read the Dispatch roster"
  fail "$row did not list $id within 10 seconds"
}
transcript_for() {
  local dir="$1" log
  while IFS= read -r -d '' log; do
    if head -n 1 "$log" | jq -e --arg dir "$dir" \
      '.type == "session_meta" and .payload.cwd == $dir and (.payload.id | type == "string")' >/dev/null; then
      printf '%s\n' "$log"
      return
    fi
  done < <(find "$CODEX_HOME/sessions" -type f -name 'rollout-*.jsonl' -print0 2>/dev/null)
  return 1
}
thread_id() {
  head -n 1 "$1" |
    jq -er '.payload.id | select(test("^[0-9a-f]{8}(-[0-9a-f]{4}){3}-[0-9a-f]{12}$"))'
}
heard() {
  jq -e -Rs --arg nonce "$2" '
    split("\n") | any(.[] | fromjson?;
      .type == "event_msg" and .payload.type == "agent_message" and
      (.payload.message // "" | contains($nonce)))' "$1" >/dev/null
}
operator() {
  printf '%s\n' "$*"
  read -r -p "Press Enter here when ready. " || unknown "Operator input ended"
}

roster >/dev/null || unknown "Could not read the Dispatch roster"
mux new-session -d -s probe -n first -c "$work/first" codex -m "$model"
mux new-window -t probe -n second -c "$work/second" codex -m "$model"
printf 'Attach from another terminal with tmux -L %q attach -t probe\n' "$socket"
operator "In the first and second windows, trust the plugin hooks and send a first prompt. Wait for each answer."
first_log="$(transcript_for "$work/first")" || unknown "L1 has no transcript for the first window"
second_log="$(transcript_for "$work/second")" || unknown "L1 has no transcript for the second window"
first_id="$(thread_id "$first_log")" || unknown "L1 could not read the first thread ID"
second_id="$(thread_id "$second_log")" || unknown "L1 could not read the second thread ID"
[[ "$first_id" != "$second_id" ]] || fail "L1 both terminals wrote the same thread ID"
l1_failed=()
for id in "$first_id" "$second_id"; do
  if wait_listed "$id"; then
    continue
  elif [[ "$?" == 1 ]]; then
    l1_failed+=("$id")
  else
    unknown "L1 could not read the Dispatch roster"
  fi
done
(( ${#l1_failed[@]} == 0 )) || fail "L1 missing threads ${l1_failed[*]}"
printf 'PASS L1 listed %s and %s\n' "$first_id" "$second_id"

# Sending stays in the operator's Oh My Pi session. This script only observes Codex and Dispatch.
seed="${work##*.}"
nonce_first="envoy-first-$seed"
nonce_second="envoy-second-$seed"
first_target="$first_id"
second_target="$second_id"
if [[ "${CODEX_SMOKE_MISROUTE_SECOND:-0}" == 1 ]]; then second_target="$first_id"; fi
operator "From an Oh My Pi session send 'Reply with $nonce_first' to $first_target and 'Reply with $nonce_second' to $second_target. Wait for the replies."
if ! heard "$first_log" "$nonce_first" || ! heard "$second_log" "$nonce_second" ||
  heard "$first_log" "$nonce_second" || heard "$second_log" "$nonce_first"; then
  fail "L2 the replies did not contain only their own message nonce"
fi
printf 'PASS L2 each thread replied to its own message\n'

mux kill-window -t probe:first
deadline=$((SECONDS + 70))
while :; do
  rows="$(roster)" || unknown "L3 could not read the Dispatch roster"
  listed "$second_id" "$rows" || fail "L3 the second thread disappeared"
  listed "$first_id" "$rows" || break
  (( SECONDS < deadline )) || fail "L3 the first thread still appeared after 70 seconds"
  sleep 1
done
printf 'PASS L3 the first thread stopped and the second stayed listed\n'

mux new-window -t probe -n resumed -c "$work/first" codex resume -m "$model" "$first_id"
operator "In the resumed window, send one prompt and wait for its answer."
assert_listed L4 "$first_id"
printf 'PASS L4 the resumed thread is listed under %s\n' "$first_id"

model_config="$(jq -rn --arg model "$model" '"model=" + ($model | tojson)')"
mux new-window -t probe -n overview -c "$work/overview" codex agents -c "$model_config"
operator "In the overview window start a new thread in $work/overview. Send a first prompt and wait for the answer."
overview_log="$(transcript_for "$work/overview")" || unknown "L5 has no transcript from codex agents"
overview_id="$(thread_id "$overview_log")" || unknown "L5 could not read the thread ID"
assert_listed L5 "$overview_id"
nonce_overview="envoy-overview-$seed"
operator "From Oh My Pi send 'Reply with $nonce_overview' to $overview_id. Wait for its reply."
heard "$overview_log" "$nonce_overview" || fail "L5 the overview thread did not reply to its message"
printf 'PASS L5 the overview thread received its message\n'
