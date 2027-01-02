#!/usr/bin/env bash
set -euo pipefail

server_note() {
  local server="${1-${baseline:-}}"
  [[ -z "$server" ]] || printf ' (app server %s)' "${server##* }"
}
unknown_now() { printf 'UNKNOWN %s%s\n' "$1" "$(server_note "${@:2}")" >&2; exit 2; }
unknown() {
  local message="$*"
  [[ -z "${baseline:-}" ]] || same_server "${message%% *}"
  unknown_now "$message"
}
fail() {
  local message="$*"
  [[ -z "${baseline:-}" ]] || same_server "${message%% *}"
  printf 'FAIL %s%s\n' "$message" "$(server_note)" >&2
  exit 1
}
pass() {
  local message="$*"
  same_server "${message%% *}"
  printf 'PASS %s%s\n' "$message" "$(server_note)"
}
same_server() {
  local row="$1" now
  now="$(app_server)" || unknown_now "$row could not read the shared app server" unknown
  [[ "$now" == "$baseline" ]] ||
    unknown_now "$row was served by app server ${now##* } (pid ${now%% *}), not the app server ${baseline##* } (pid ${baseline%% *}) that served L1" "$now"
}

mux() { tmux -f /dev/null -L "$socket" "$@"; }
process_start() {
  local pid="$1" lead="$2" name="$3" stat
  local -a fields
  if ! IFS= read -r stat 2>/dev/null <"/proc/$pid/stat"; then
    [[ ! -d "/proc/$pid" ]] && return 1
    printf '%s could not read %s PID %s start time\n' "$lead" "$name" "$pid" >&2
    return 2
  fi
  read -r -a fields <<<"${stat##*) }"
  [[ "${fields[0]:-}" == Z || "${fields[0]:-}" == X ]] && return 1
  if [[ ! "${fields[19]:-}" =~ ^[0-9]+$ ]]; then
    printf '%s could not identify %s PID %s\n' "$lead" "$name" "$pid" >&2
    return 2
  fi
  printf '%s\n' "${fields[19]}"
}
record_pid() {
  jq -ers 'select(length == 1) | .[0].pid | select(type == "number") |
    select(. > 1 and . <= 2147483647 and . == floor)' "$1" 2>/dev/null
}

stop_updater() {
  local record="$CODEX_HOME/app-server-daemon/daemon-updater.pid"
  local pid started current status signal verified deadline
  if ! pid="$(record_pid "$record")"; then
    [[ ! -e "$record" ]] && return 0
    printf 'FAIL cleanup could not read updater PID record %s\n' "$record" >&2
    return 1
  fi
  started="$(process_start "$pid" "FAIL cleanup" updater)" || {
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
    current="$(process_start "$pid" "FAIL cleanup" updater)" || {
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
      current="$(process_start "$pid" "FAIL cleanup" updater)" || {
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

delete_ended_runs() {
  local folder current status
  for folder in "$1".*; do
    [[ "${folder#"$1"}" =~ ^\.([0-9]+)\.([0-9]+)\.[^.]+$ && -d "$folder" && ! -L "$folder" && -O "$folder" ]] || continue
    status=0
    current="$(process_start "${BASH_REMATCH[1]}" "The smoke" "an earlier smoke's")" || status=$?
    [[ "$status" != 2 && "$current" != "${BASH_REMATCH[2]}" ]] || continue
    rm -rf -- "$folder" || unknown "Could not delete the Codex login of an earlier smoke at $folder"
  done
}

cleanup() {
  local status=$?
  trap : INT TERM
  mux kill-server 2>/dev/null || true
  codex app-server daemon stop >/dev/null 2>&1 || true
  rm -rf -- "$private" || (( status != 0 )) || status=1
  if stop_updater; then
    rm -rf -- "$work"
  else
    printf 'FAIL cleanup kept temporary Codex home at %s\n' "$CODEX_HOME" >&2
    (( status != 0 )) || status=1
  fi
  exit "$status"
}

app_server() {
  local pid start reported
  local -a argv
  pid="$(record_pid "$CODEX_HOME/app-server-daemon/daemon.pid")" || return 1
  mapfile -d '' -t argv 2>/dev/null <"/proc/$pid/cmdline" || return 1
  [[ "${argv[1]:-}" == app-server ]] || return 1
  start="$(process_start "$pid" "The smoke" "the shared app server")" || return 1
  reported="$("/proc/$pid/exe" --version 2>/dev/null)" || return 1
  [[ "$reported" =~ ^codex-cli\ ([^[:space:]]+)$ ]] || return 1
  printf '%s %s %s\n' "$pid" "$start" "${BASH_REMATCH[1]}"
}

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
rollouts() {
  find "$CODEX_HOME/sessions" -type f -name 'rollout-*.jsonl' -print0 2>/dev/null
}
transcript_for() {
  local dir="$1" log
  while IFS= read -r -d '' log; do
    if head -n 1 "$log" | jq -e --arg dir "$dir" \
      '.type == "session_meta" and .payload.cwd == $dir and (.payload.id | type == "string")' >/dev/null; then
      printf '%s\n' "$log"
      return
    fi
  done < <(rollouts)
  return 1
}
thread_id() {
  head -n 1 "$1" |
    jq -er 'select(.type == "session_meta") | .payload.id |
      select(test("^[0-9a-f]{8}(-[0-9a-f]{4}){3}-[0-9a-f]{12}$"))'
}
thread_ids() {
  local log
  while IFS= read -r -d '' log; do
    thread_id "$log" 2>/dev/null || true
  done < <(rollouts)
}
heard() {
  jq -e -Rs --arg nonce "$2" '
    def reply:
      if .type == "response_item" and .payload.type == "message" and .payload.role == "assistant" then
        [.payload.content[] | select(.type == "output_text") | .text] | join("")
      elif .type == "event_msg" and .payload.type == "agent_message" then
        .payload.message
      elif .type == "event_msg" and .payload.type == "item_completed" and
        .payload.item.type == "AgentMessage" then
        [.payload.item.content[] | select(.type == "Text") | .text] | join("")
      else
        empty
      end;
    split("\n") | any(.[] | fromjson? | reply? | strings; contains($nonce))' "$1" >/dev/null
}
reply_verdict() {
  local log="$1" own="$2" other="${3:-}"
  if ! heard "$log" "" 2>/dev/null; then
    echo UNKNOWN
  elif ! heard "$log" "$own" || { [[ -n "$other" ]] && heard "$log" "$other"; }; then
    echo FAIL
  else
    echo PASS
  fi
}
pair_verdict() {
  local first="$1" second="$2"
  if [[ "$first" == FAIL || "$second" == FAIL ]]; then
    echo FAIL
  elif [[ "$first" == PASS && "$second" == PASS ]]; then
    echo PASS
  elif [[ "$first" == PASS ]]; then
    echo UNKNOWN second
  elif [[ "$second" == PASS ]]; then
    echo UNKNOWN first
  else
    echo UNKNOWN both
  fi
}
new_thread() {
  local known="$1" log id found=""
  while IFS= read -r -d '' log; do
    id="$(thread_id "$log" 2>/dev/null)" || continue
    grep -Fxq -- "$id" <<<"$known" && continue
    heard "$log" "" || continue
    [[ -z "$found" ]] || return 2
    found="$log"
  done < <(rollouts)
  [[ -n "$found" ]] || return 1
  printf '%s\n' "$found"
}
operator() {
  printf '%s\n' "$*"
  read -r -p "Press Enter here when ready. " || unknown_now "Operator input ended"
}

version="${CODEX_SMOKE_VERSION:-}"
[[ -n "$version" ]] || read -r version _ <"$(dirname -- "${BASH_SOURCE[0]}")/../../../.codex-pin" ||
  unknown "Could not read the default version from the repository root's .codex-pin; set CODEX_SMOKE_VERSION"
model="${CODEX_SMOKE_MODEL:-gpt-5.5}"
no_hold="${CODEX_SMOKE_NO_HOLD:-0}"
[[ "$no_hold" == 0 || "$no_hold" == 1 ]] || unknown "CODEX_SMOKE_NO_HOLD must be 0 or 1"

for tool in codex dispatch jq tmux; do
  command -v "$tool" >/dev/null || unknown "$tool is required"
done
[[ "$(codex --version)" == "codex-cli $version" ]] || unknown "Use Codex CLI $version"
[[ -t 0 ]] || unknown "Run from an interactive terminal"
[[ "$(uname -s)" == Linux && -r /proc/self/stat && -r /proc/self/cmdline && -r /proc/self/environ ]] ||
  unknown "Linux with readable /proc process files is required to read the shared app server and for updater cleanup"

{ namespace="$(readlink /proc/self/ns/pid)" && started="$(process_start "$$" "The smoke" "its own")"; } ||
  unknown "Could not read the smoke's own process"
runs="/dev/shm/codex-smoke.${namespace//[^0-9]/}"
delete_ended_runs "$runs"
private="$(mktemp -d "$runs.$$.$started.XXXXXX")" ||
  unknown "Could not make a folder in /dev/shm for the Codex login and config"
work="$(mktemp -d)"
export CODEX_HOME="$work/codex"
export TMPDIR="$work/tmp"
mkdir -p "$CODEX_HOME" "$TMPDIR" "$work"/{first,second,overview} "$private"/{secrets,shell_snapshots}
ln -s -- "$private"/{auth.json,config.toml,.credentials.json,secrets,shell_snapshots} "$CODEX_HOME"
socket="envoy-smoke-${work##*.}"
trap cleanup EXIT
trap 'exit 2' INT TERM
if [[ "$no_hold" == 0 ]]; then
  settings="$CODEX_HOME/app-server-daemon/settings.json"
  { mkdir -p "${settings%/*}" && printf '%s\n' '{"updater":{"autoUpdateEnabled":false}}' >"$settings"; } ||
    unknown "Could not turn off automatic app-server updates in $CODEX_HOME"
fi

if [[ -n "${CODEX_SMOKE_CONFIG+x}" ]]; then
  [[ -f "$CODEX_SMOKE_CONFIG" && -r "$CODEX_SMOKE_CONFIG" ]] ||
    unknown "CODEX_SMOKE_CONFIG must name a readable file"
  cp -- "$CODEX_SMOKE_CONFIG" "$private/config.toml" 2>/dev/null ||
    unknown "Could not copy CODEX_SMOKE_CONFIG into its folder in /dev/shm"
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
  CODEX_HOME="$private" codex login || unknown "Could not sign in to Codex"
fi

roster >/dev/null || unknown "Could not read the Dispatch roster"
mux new-session -d -s probe -n first -c "$work/first" codex -m "$model"
mux new-window -t probe -n second -c "$work/second" codex -m "$model"
printf 'Attach from another terminal with tmux -L %q attach -t probe\n' "$socket"
operator "In the first and second windows, trust the plugin hooks and send a first prompt. Wait for each answer."
served="$(app_server)" || unknown_now "L1 could not read the shared app server" unknown
[[ "${served##* }" == "$version" ]] || unknown_now "L1 the shared app server is Codex ${served##* }, not $version" "$served"
baseline="$served"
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
pass "L1 listed $first_id and $second_id"

seed="${work##*.}"
nonce_first="envoy-first-$seed"
nonce_second="envoy-second-$seed"
first_target="$first_id"
second_target="$second_id"
if [[ "${CODEX_SMOKE_MISROUTE_SECOND:-0}" == 1 ]]; then second_target="$first_id"; fi
operator "From an Oh My Pi session send 'Reply with $nonce_first' to $first_target and 'Reply with $nonce_second' to $second_target. Wait for the replies."
first_verdict="$(reply_verdict "$first_log" "$nonce_first" "$nonce_second")"
second_verdict="$(reply_verdict "$second_log" "$nonce_second" "$nonce_first")"
case "$(pair_verdict "$first_verdict" "$second_verdict")" in
  PASS) ;;
  FAIL) fail "L2 the replies did not contain only their own message nonce" ;;
  "UNKNOWN both") unknown "L2 could not read a reply of either thread, $first_id or $second_id" ;;
  "UNKNOWN first") unknown "L2 could not read a reply of the first thread $first_id" ;;
  "UNKNOWN second") unknown "L2 could not read a reply of the second thread $second_id" ;;
esac
pass "L2 each thread replied to its own message"

mux kill-window -t probe:first
deadline=$((SECONDS + 70))
while :; do
  rows="$(roster)" || unknown "L3 could not read the Dispatch roster"
  listed "$second_id" "$rows" || fail "L3 the second thread disappeared"
  listed "$first_id" "$rows" || break
  (( SECONDS < deadline )) || fail "L3 the first thread still appeared after 70 seconds"
  sleep 1
done
pass "L3 the first thread stopped and the second stayed listed"

mux new-window -t probe -n resumed -c "$work/first" codex resume -m "$model" "$first_id"
operator "In the resumed window, send one prompt and wait for its answer."
assert_listed L4 "$first_id"
pass "L4 the resumed thread is listed under $first_id"

model_config="$(jq -rn --arg model "$model" '"model=" + ($model | tojson)')"
known_threads="$(thread_ids)"
mux new-window -t probe -n overview -c "$work/overview" codex agents -c "$model_config"
operator "In the overview window, press n and start exactly one new task. The command center can start it in the directory of the selected task. Send it a first prompt and wait for the answer."
overview_log="$(new_thread "$known_threads")" || case $? in
  2) unknown "L5 found more than one new thread; start exactly one task in the overview window" ;;
  *) unknown "L5 found no new thread that codex agents started" ;;
esac
overview_id="$(thread_id "$overview_log")" || unknown "L5 could not read the thread ID"
assert_listed L5 "$overview_id"
nonce_overview="envoy-overview-$seed"
operator "From Oh My Pi send 'Reply with $nonce_overview' to $overview_id. Wait for its reply."
case "$(reply_verdict "$overview_log" "$nonce_overview")" in
  PASS) ;;
  FAIL) fail "L5 the overview thread did not reply to its message" ;;
  *) unknown "L5 could not read a reply of the overview thread $overview_id" ;;
esac
pass "L5 the overview thread received its message"
