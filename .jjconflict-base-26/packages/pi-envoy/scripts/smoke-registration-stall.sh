#!/usr/bin/env bash
set -euo pipefail

readonly wedge_at=3
readonly poll_s=15
readonly fast_poll_s=5
readonly curl_connect_timeout=5
readonly curl_max_time=20
readonly list_read_budget_s=60

refuse() {
  printf 'smoke-registration-stall: %s\n' "$1" >&2
  exit 2
}

note() {
  printf '[%s] %s\n' "$(date -u +%H:%M:%SZ)" "$1"
}

script_dir="$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd)"
readonly script_dir
repo_root="$(cd -- "${script_dir}/../../.." && pwd)"
readonly repo_root

# shellcheck source=packages/pi-envoy/scripts/local-stack.sh
source "${script_dir}/local-stack.sh"

command -v bun >/dev/null 2>&1 || refuse "bun is required"
contracts_timing="$(cd -- "${repo_root}/packages/pi-envoy" &&
  bun -e 'import { SESSION_HEARTBEAT_MS, SESSION_LIVE_WINDOW_MS } from "@legion/contracts";
console.log(SESSION_HEARTBEAT_MS, SESSION_LIVE_WINDOW_MS);')" ||
  refuse "reading SESSION_HEARTBEAT_MS and SESSION_LIVE_WINDOW_MS from @legion/contracts failed (the reason is above)"
[[ "$contracts_timing" =~ ^[0-9]+[[:space:]][0-9]+$ ]] ||
  refuse "@legion/contracts answered \"${contracts_timing}\" for SESSION_HEARTBEAT_MS and SESSION_LIVE_WINDOW_MS, which is not two whole numbers"
read -r default_heartbeat_ms live_window_ms <<<"$contracts_timing"
live_window_s=$(((live_window_ms + 999) / 1000))
readonly contracts_timing default_heartbeat_ms live_window_ms live_window_s
note "read from @legion/contracts: refresh interval ${default_heartbeat_ms} ms (SESSION_HEARTBEAT_MS), live window ${live_window_s}s (SESSION_LIVE_WINDOW_MS)"

arm=""
control=0
plugin=""
heartbeat_ms=""
base_rev=""
local_stack=0
while (($# > 0)); do
  case "$1" in
    --arm)
      arm="${2:-}"
      shift 2 || refuse "--arm needs stall or recover"
      ;;
    --control)
      control=1
      shift
      ;;
    --plugin)
      plugin="${2:-}"
      shift 2 || refuse "--plugin needs a path"
      ;;
    --heartbeat-ms)
      heartbeat_ms="${2:-}"
      shift 2 || refuse "--heartbeat-ms needs a number"
      ;;
    --base-rev)
      base_rev="${2:-}"
      shift 2 || refuse "--base-rev needs a revision"
      ;;
    --local-stack)
      local_stack=1
      shift
      ;;
    *)
      refuse "unknown argument: $1"
      ;;
  esac
done

[[ "$arm" == "stall" || "$arm" == "recover" ]] ||
  refuse "--arm stall|recover is required"
[[ -z "$heartbeat_ms" || "$heartbeat_ms" =~ ^[0-9]+$ ]] ||
  refuse "--heartbeat-ms must be a whole number of milliseconds"
if [[ "$arm" == "stall" && "$control" == 1 ]]; then
  [[ -n "$base_rev" ]] ||
    refuse "--arm stall --control needs --base-rev <rev>: the control is the plugin as it was then"
  [[ -z "$plugin" ]] ||
    refuse "--plugin and --base-rev are exclusive: the stall control runs the plugin at --base-rev"
  command -v jj >/dev/null 2>&1 || refuse "jj is required to materialise --base-rev"
else
  [[ -z "$base_rev" ]] || refuse "--base-rev applies only to --arm stall --control"
fi
[[ -n "$plugin" ]] || plugin="${repo_root}/packages/pi-envoy/extensions/envoy.ts"
readonly arm control heartbeat_ms base_rev local_stack

envoy_url="${ENVOY_URL:-}"
token_file="${ENVOY_TOKEN_FILE:-}"
if ((local_stack == 1)); then
  [[ -z "$envoy_url" && -z "$token_file" ]] &&
    note "--local-stack: this run builds and starts its own listener" ||
    note "--local-stack: ignoring ENVOY_URL (${envoy_url:-unset}) and ENVOY_TOKEN_FILE (${token_file:-unset}); this run builds and starts its own listener"
  envoy_url=""
  token_file=""
else
  [[ -n "$envoy_url" ]] ||
    refuse "ENVOY_URL is required without --local-stack: set it to the base URL of the live Envoy listener to smoke"
  [[ -n "$token_file" ]] ||
    refuse "ENVOY_TOKEN_FILE is required without --local-stack: set it to a readable file holding the listener bearer token"
  [[ -r "$token_file" ]] ||
    refuse "ENVOY_TOKEN_FILE (${token_file}) is not a readable file"
fi
omp_bin="${OMP_BIN:-/opt/omp/bin/omp}"
[[ -x "$omp_bin" ]] ||
  refuse "OMP_BIN (${omp_bin}) is not an executable omp binary"
readonly token_file omp_bin

required=(curl jq)
((local_stack == 0)) || required+=(go)
for tool in "${required[@]}"; do
  command -v "$tool" >/dev/null 2>&1 || refuse "${tool} is required"
done

refresh_ms="${heartbeat_ms:-$default_heartbeat_ms}"
readonly refresh_ms
readonly refresh_s=$(((refresh_ms + 999) / 1000))
note "this run refreshes every ${refresh_s}s"

arm_label="$arm"
((control == 0)) || arm_label="${arm}, control"
readonly arm_label

listener_gets=0
listener_deletes=0

verdict_pass() {
  printf 'SMOKE %s PASS: %s\n' "$arm_label" "$1"
  exit 0
}

verdict_fail() {
  printf 'SMOKE %s FAIL: %s\n' "$arm_label" "$1"
  exit 1
}

scratch=""
base_plugin=""
pane_pid=""
pane_fd=""
nats_pid=""
listener_pid=""

stop_pid() {
  local pid=${1:-} i
  [[ -n "$pid" ]] || return 0
  kill -TERM "$pid" 2>/dev/null || return 0
  for ((i = 0; i < 25; i++)); do
    kill -0 "$pid" 2>/dev/null || break
    sleep 0.2
  done
  kill -KILL "$pid" 2>/dev/null || true
  wait "$pid" 2>/dev/null || true
}

cleanup() {
  local status=$?
  if [[ -n "$pane_pid" ]]; then
    kill -KILL "$pane_pid" 2>/dev/null || true
    wait "$pane_pid" 2>/dev/null || true
  fi
  [[ -z "$pane_fd" ]] || exec {pane_fd}>&- || true
  stop_pid "$listener_pid"
  stop_pid "$nats_pid"
  [[ -z "$base_plugin" ]] || rm -f "$base_plugin"
  [[ -z "$scratch" ]] || rm -rf "$scratch"
  return "$status"
}
trap cleanup EXIT INT TERM

scratch="$(mktemp -d "${TMPDIR:-/tmp}/smoke-registration-stall-${arm}.XXXXXX")"
readonly fixture_log="${scratch}/fixture.log"
readonly pane_log="${scratch}/pane.log"
readonly sessions_json="${scratch}/sessions.json"
readonly header_file="${scratch}/auth-header"
: >"$fixture_log"
auth_header=()
if [[ -n "$token_file" ]]; then
  (
    umask 077
    printf 'Authorization: Bearer %s\n' "$(cat "$token_file")" >"$header_file"
  )
  auth_header=(-H "@${header_file}")
fi

nats_address=""
nats_url=""
if ((local_stack == 1)); then
  mkdir -p "${scratch}/bin"
  note "building natsd, fixturebuckets and the listener from ${repo_root}/packages/envoy"
  build_natsd "${repo_root}/packages/envoy" "${scratch}/bin/natsd" &&
    build_fixturebuckets "${repo_root}/packages/envoy" "${scratch}/bin/fixturebuckets" &&
    build_listener "${repo_root}/packages/envoy" "${scratch}/bin/listener" ||
    refuse "go build of natsd, fixturebuckets or the listener failed (the reason is above)"
  set_natsd_argv "${scratch}/bin/natsd" "${scratch}/nats-store"
  env -i PATH="$PATH" HOME="${scratch}/nats-home" "${natsd_argv[@]}" \
    >"${scratch}/natsd.log" 2>&1 &
  nats_pid=$!
  poll_until 30 0.2 natsd_serving "${scratch}/natsd.log" ||
    refuse "natsd did not start: $(tail -n 5 "${scratch}/natsd.log")"
  natsd_address "${scratch}/natsd.log" client nats_address ||
    refuse "natsd named no client address: $(tail -n 5 "${scratch}/natsd.log")"
  nats_url="nats://${nats_address}"
  provision_natsd "${scratch}/bin/fixturebuckets" "$nats_url" "${scratch}/fixturebuckets.log" ||
    refuse "fixturebuckets could not provision natsd: $(tail -n 5 "${scratch}/fixturebuckets.log")"
  set_listener_env "$nats_url" "smoke-registration-stall-$$"
  env -i PATH="$PATH" HOME="${scratch}/listener-home" "${listener_env[@]}" \
    "${scratch}/bin/listener" >"${scratch}/listener.log" 2>&1 &
  listener_pid=$!
  poll_until 60 0.2 listener_addr "${scratch}/listener.log" ||
    refuse "the listener reported no address it serves on: $(tail -n 5 "${scratch}/listener.log")"
  envoy_url="http://$(listener_addr "${scratch}/listener.log")"
  poll_until 60 0.2 listener_healthy "$envoy_url" ||
    refuse "the listener did not become healthy at ${envoy_url}: $(tail -n 5 "${scratch}/listener.log")"
  note "local stack: natsd (pid ${nats_pid}) on ${nats_url}, listener (pid ${listener_pid}) at ${envoy_url}"
fi
readonly envoy_url nats_url

if [[ "$arm" == "stall" && "$control" == 1 ]]; then
  base_plugin="${repo_root}/packages/pi-envoy/extensions/.smoke-base-$$.ts"
  jj -R "$repo_root" file show -r "$base_rev" packages/pi-envoy/extensions/envoy.ts >"$base_plugin" ||
    refuse "jj file show -r ${base_rev} packages/pi-envoy/extensions/envoy.ts failed"
  [[ -s "$base_plugin" ]] || refuse "the plugin at ${base_rev} materialised empty"
  plugin="$base_plugin"
fi
readonly plugin
[[ -r "$plugin" ]] || refuse "plugin (${plugin}) is not readable"

http_code=""
list_sessions() {
  listener_gets=$((listener_gets + 1))
  http_code="$(curl -sS -o "$sessions_json" -w '%{http_code}' \
    --connect-timeout "$curl_connect_timeout" --max-time "$curl_max_time" \
    "${auth_header[@]}" "${envoy_url}/v1/sessions" 2>/dev/null)" || http_code="000"
}

delete_session() {
  listener_deletes=$((listener_deletes + 1))
  http_code="$(curl -sS -o /dev/null -w '%{http_code}' -X DELETE \
    --connect-timeout "$curl_connect_timeout" --max-time "$curl_max_time" \
    "${auth_header[@]}" "${envoy_url}/v1/sessions/$1" 2>/dev/null)" || http_code="000"
}

row_json=""
list_read_error=""
own_row() {
  row_json=""
  list_sessions
  if [[ "$http_code" == "000" ]]; then
    list_read_error="GET /v1/sessions got no answer from ${envoy_url}"
  elif [[ "$http_code" != "200" ]]; then
    list_read_error="GET /v1/sessions returned ${http_code}: $(head -c 200 "$sessions_json" 2>/dev/null | tr '\n' ' ' || true)"
  elif ! row_json="$(jq -c --arg dir "$scratch" \
    'if type == "array" then map(select(.dir == $dir)) | first // empty else error("not a list") end' \
    "$sessions_json" 2>/dev/null)"; then
    row_json=""
    list_read_error="GET /v1/sessions answered a body that is not a session list: $(head -c 200 "$sessions_json" | tr '\n' ' ' || true)"
  else
    return 0
  fi
  note "$list_read_error"
  return 1
}

read_own_row() {
  local deadline=$((SECONDS + $1))
  until own_row; do
    ((SECONDS + fast_poll_s < deadline)) || return 1
    sleep "$fast_poll_s"
  done
}

last_registration() {
  awk '$1 == "registration" && NF == 2 { n = $2 } END { print n + 0 }' "$fixture_log"
}

stall_lines() {
  grep -c '^warn envoy: reconcile pass stalled$' "$fixture_log" || true
}

pane_alive() {
  [[ -n "$pane_pid" ]] && kill -0 "$pane_pid" 2>/dev/null
}

pane_tail() {
  tail -n 5 "$pane_log" 2>/dev/null | tr '\n' ' '
}

start_pane() {
  local wedge="$1"
  local fifo="${scratch}/pane.stdin"
  mkfifo "$fifo"
  exec {pane_fd}<>"$fifo"
  printf '{"type":"prompt","id":"p1","message":"Reply with the single word ok."}\n' >&"$pane_fd"
  local -a pane_env=(
    "ENVOY_URL=${envoy_url}"
    "STALL_FIXTURE_LOG=${fixture_log}"
    "STALL_FIXTURE_WEDGE_AT=${wedge}"
  )
  local -a pane_unset=()
  if ((local_stack == 1)); then
    pane_env+=("ENVOY_NATS_URL=${nats_url}")
    pane_unset=(-u ENVOY_TOKEN -u ENVOY_TOKEN_FILE)
  else
    pane_env+=("ENVOY_TOKEN_FILE=${token_file}")
  fi
  [[ -z "$heartbeat_ms" ]] || pane_env+=("ENVOY_HEARTBEAT_MS=${heartbeat_ms}")
  env "${pane_unset[@]}" "${pane_env[@]}" "$omp_bin" --mode rpc --no-ui \
    --cwd "$scratch" --session-dir "$scratch" --no-skills --no-rules --no-extensions --no-tools \
    -e "${script_dir}/stall-fixture.ts" -e "$plugin" \
    <"$fifo" >"$pane_log" 2>&1 &
  pane_pid=$!
  note "pane started (pid ${pane_pid}, wedge ${wedge}, refresh ${refresh_s}s) in ${scratch}"
}

wait_for_row() {
  local deadline=$((SECONDS + $1)) read_any=0
  while ((SECONDS < deadline)); do
    if own_row; then
      read_any=1
      [[ -z "$row_json" ]] || return 0
    fi
    pane_alive || verdict_fail "the pane exited before it registered under ${scratch}: $(pane_tail)"
    sleep "$fast_poll_s"
  done
  ((read_any == 1)) ||
    verdict_fail "could not read the listener's session list within $1s, so whether the pane registered under ${scratch} is unknown: ${list_read_error:-no read finished}"
  verdict_fail "the pane never registered under ${scratch} within $1s: $(pane_tail)"
}

row_field() {
  jq -r --arg field "$2" '.[$field]' <<<"$1"
}

age_s() {
  printf '%s' "$((($(date +%s%3N) - $1) / 1000))"
}

run_stall() {
  start_pane "$wedge_at"
  wait_for_row 120
  local row="$row_json"
  local session_id
  session_id="$(row_field "$row" session_id)"
  note "registered as ${session_id}"

  note "waiting for the fixture to wedge registration ${wedge_at} (every ${refresh_s}s)"
  local wedge_deadline=$((SECONDS + 8 * refresh_s + 180))
  until grep -q "^registration ${wedge_at} wedged\$" "$fixture_log"; do
    ((SECONDS < wedge_deadline)) ||
      verdict_fail "registration ${wedge_at} was never reached; the log holds $(last_registration) registrations"
    pane_alive || verdict_fail "the pane exited before registration ${wedge_at}: $(pane_tail)"
    sleep 2
  done
  local wedged_at
  wedged_at="$(date +%s)"
  read_own_row "$list_read_budget_s" ||
    verdict_fail "could not read the listener's session list within ${list_read_budget_s}s of registration ${wedge_at} wedging, so the session's row at the wedge is unknown: ${list_read_error}"
  row="$row_json"
  [[ -n "$row" ]] || verdict_fail "the session was already unlisted when registration ${wedge_at} wedged"
  local wedged_last_seen
  wedged_last_seen="$(row_field "$row" last_seen)"
  note "registration ${wedge_at} is wedged; last_seen at the wedge is ${wedged_last_seen}"

  local margin=60
  ((control == 0)) || margin=90
  local target=$((wedged_at + live_window_s + margin))
  local gone_at=0
  note "watching until $(date -u -d "@${target}" +%H:%M:%SZ) (${live_window_s}s live window + ${margin}s)"
  while (($(date +%s) < target)); do
    sleep "$poll_s"
    own_row || continue
    row="$row_json"
    local regs stalls
    regs="$(last_registration)"
    stalls="$(stall_lines)"
    if [[ -z "$row" ]]; then
      note "not listed; registrations=${regs} stall lines=${stalls} ($(( $(date +%s) - wedged_at ))s past the wedge)"
      ((control == 1)) ||
        verdict_fail "the session left the registry $(($(date +%s) - wedged_at))s after the wedged post; it must stay listed"
      ((gone_at != 0)) || gone_at="$(date +%s)"
      continue
    fi
    ((gone_at == 0)) ||
      verdict_fail "the control's session returned to the registry after disappearing; only the fixed plugin refreshes itself"
    local seen
    seen="$(row_field "$row" last_seen)"
    note "listed; last_seen=${seen} (age $(age_s "$seen")s) registrations=${regs} stall lines=${stalls}"
    pane_alive || verdict_fail "the pane exited during the watch: $(pane_tail)"
  done

  read_own_row "$list_read_budget_s" ||
    verdict_fail "could not read the listener's session list within ${list_read_budget_s}s of the watch ending, so whether the session outlived the ${live_window_s}s live window is unproven: ${list_read_error}"
  row="$row_json"
  local regs stalls last_seen
  regs="$(last_registration)"
  stalls="$(stall_lines)"
  if ((control == 1)); then
    [[ -z "$row" ]] ||
      verdict_fail "the base-rev session is still listed $(($(date +%s) - wedged_at))s after the wedged post (last_seen $(row_field "$row" last_seen)); the control must lapse"
    ((gone_at != 0)) || gone_at="$(date +%s)"
    ((regs <= wedge_at - 1)) ||
      verdict_fail "the base-rev pane posted registration ${regs} after the wedged ${wedge_at}; its wedge did not hold"
    verdict_pass "the plugin at ${base_rev} left ${session_id} wedged at registration ${wedge_at}, posted nothing after it (last accepted ${regs}), and the record was gone $((gone_at - wedged_at))s after the wedged post and never returned (watched to $(($(date +%s) - wedged_at))s)"
  fi

  [[ -n "$row" ]] ||
    verdict_fail "the session is not listed $(($(date +%s) - wedged_at))s after the wedged post; expected it to outlive the ${live_window_s}s live window"
  last_seen="$(row_field "$row" last_seen)"
  ((last_seen > wedged_last_seen)) ||
    verdict_fail "last_seen did not advance past the wedged post: ${wedged_last_seen} at the wedge, ${last_seen} now"
  ((regs > wedge_at)) ||
    verdict_fail "no registration past the wedged ${wedge_at} was posted (last accepted ${regs}); the refresh did not resume"
  ((stalls == 1)) ||
    verdict_fail "expected exactly one stall line in the pane's log, saw ${stalls}"
  verdict_pass "${session_id} stayed listed $(($(date +%s) - wedged_at))s after registration ${wedge_at} wedged — past the ${live_window_s}s live window — last_seen advanced ${wedged_last_seen} → ${last_seen}, the fixture logged ${regs} accepted registrations (past the wedged ${wedge_at}, so the refresh kept going), and the pane said the stall exactly once"
}

run_recover() {
  start_pane 0
  wait_for_row 120
  local row="$row_json"
  local session_id before_seen regs_before
  session_id="$(row_field "$row" session_id)"
  before_seen="$(row_field "$row" last_seen)"
  regs_before="$(last_registration)"
  note "registered as ${session_id} (last_seen ${before_seen}, ${regs_before} registrations posted)"

  if ((control == 1)); then
    note "SIGKILLing the pane so its record outlives it"
    kill -KILL "$pane_pid" 2>/dev/null || verdict_fail "could not SIGKILL the pane (pid ${pane_pid})"
    wait "$pane_pid" 2>/dev/null || true
    if pane_alive; then verdict_fail "the pane is still running after SIGKILL"; fi
    pane_pid=""
    read_own_row "$list_read_budget_s" ||
      verdict_fail "could not read the listener's session list within ${list_read_budget_s}s of the SIGKILL, so whether the killed pane's record outlived it is unknown: ${list_read_error}"
    row="$row_json"
    [[ -n "$row" ]] ||
      verdict_fail "the killed pane's record was already gone before the delete; nothing to control"
    note "the dead pane's record is still listed"
  fi

  delete_session "$session_id"
  [[ "$http_code" == "200" ]] ||
    verdict_fail "DELETE /v1/sessions/${session_id} returned ${http_code}, want 200"
  local deleted_at
  deleted_at="$(date +%s)"
  note "deleted ${session_id}; confirming it is unlisted"
  local gone=0 read_any=0 confirm_deadline=$((SECONDS + 30))
  while ((SECONDS < confirm_deadline)); do
    if own_row; then
      read_any=1
      if [[ -z "$row_json" ]]; then
        gone=1
        break
      fi
    fi
    sleep 2
  done
  if ((gone == 0)); then
    ((read_any == 1)) ||
      verdict_fail "could not read the listener's session list in the 30s after the delete, so whether it took is unknown: ${list_read_error:-no read finished}"
    verdict_fail "${session_id} was still listed 30s after the delete; the delete did not take"
  fi
  note "unlisted $(($(date +%s) - deleted_at))s after the delete"

  local budget=$((refresh_s + 45))
  local deadline=$((SECONDS + budget))
  if ((control == 1)); then
    note "watching ${budget}s: a record with no process behind it must stay gone"
    while ((SECONDS < deadline)); do
      sleep "$fast_poll_s"
      own_row || continue
      [[ -z "$row_json" ]] ||
        verdict_fail "${session_id} came back $(($(date +%s) - deleted_at))s after the delete although its process was already dead; the return in the main arm would not be the pane's own refresh"
      note "still gone ($(($(date +%s) - deleted_at))s)"
    done
    read_own_row "$list_read_budget_s" ||
      verdict_fail "could not read the listener's session list within ${list_read_budget_s}s of the ${budget}s watch ending, so that ${session_id} stayed gone is unproven: ${list_read_error}"
    [[ -z "$row_json" ]] ||
      verdict_fail "${session_id} came back $(($(date +%s) - deleted_at))s after the delete although its process was already dead; the return in the main arm would not be the pane's own refresh"
    verdict_pass "${session_id}'s process was SIGKILLed, its record deleted, and it stayed gone for ${budget}s (one ${refresh_s}s refresh interval and a margin) — so a return in the main arm is the live pane's own refresh, not the listener restoring anything; this run made ${listener_gets} list polls and ${listener_deletes} delete, and no other request"
  fi

  note "watching up to ${budget}s for the live pane to re-register itself"
  local read_after_delete=0
  while ((SECONDS < deadline)); do
    sleep "$fast_poll_s"
    if own_row; then
      read_after_delete=1
      row="$row_json"
      if [[ -n "$row" ]]; then
        local back_id back_seen
        back_id="$(row_field "$row" session_id)"
        back_seen="$(row_field "$row" last_seen)"
        [[ "$back_id" == "$session_id" ]] ||
          verdict_fail "a different session (${back_id}) now holds ${scratch}, not ${session_id}"
        ((back_seen > before_seen)) ||
          verdict_fail "the returned row's last_seen ${back_seen} did not advance past ${before_seen}"
        local regs_after
        regs_after="$(last_registration)"
        ((regs_after > regs_before)) ||
          verdict_fail "the fixture logged no registration after the delete (${regs_before} before, ${regs_after} after); the row did not come back from the pane's own post"
        note "back after $(($(date +%s) - deleted_at))s with last_seen=${back_seen}"
        verdict_pass "${session_id} was deleted from the registry while its process ran and re-registered itself $(($(date +%s) - deleted_at))s later (budget ${budget}s: one ${refresh_s}s refresh interval and a margin), last_seen ${before_seen} → ${back_seen} and the pane's own registration count ${regs_before} → ${regs_after}, with no human and no envoy_subscribe: the only requests this run made to the listener are ${listener_gets} GET /v1/sessions polls and the single DELETE /v1/sessions/${session_id}"
      fi
      note "not back yet ($(($(date +%s) - deleted_at))s)"
    fi
    pane_alive || verdict_fail "the pane exited before re-registering: $(pane_tail)"
  done
  ((read_after_delete == 1)) ||
    verdict_fail "could not read the listener's session list in the ${budget}s after the delete, so whether ${session_id} re-registered is unknown: ${list_read_error:-no read finished}"
  verdict_fail "${session_id} did not re-register within ${budget}s of the delete (one ${refresh_s}s refresh interval and a margin); the pane is still running: $(pane_tail)"
}

note "arm ${arm_label}: listener ${envoy_url}, omp ${omp_bin}, plugin ${plugin}"
if [[ "$arm" == "stall" ]]; then
  run_stall
else
  run_recover
fi
