#!/usr/bin/env bash


set -euo pipefail

readonly envoy_url="${ENVOY_URL:-http://127.0.0.1:9020}"
readonly nats_url="${ENVOY_NATS_URL:?set ENVOY_NATS_URL to the live Envoy NATS listener}"
readonly claude_bin="${CLAUDE_BIN:-claude}"
readonly heartbeat_ms="${ENVOY_HEARTBEAT_MS:-5000}"

[[ -n "${EPOCHREALTIME:-}" ]] || { echo "FAIL: bash 5 or later is required (EPOCHREALTIME)" >&2; exit 1; }
[[ "${LEGION_PROOF_DEADLINE_MS:-}" =~ ^[1-9][0-9]*$ ]] || {
  echo "FAIL: set LEGION_PROOF_DEADLINE_MS to the run's deadline in epoch milliseconds," \
    "not '${LEGION_PROOF_DEADLINE_MS:-}'" >&2
  exit 1
}
printf -v deadline_words 'the deadline %(%F %T %Z)T (LEGION_PROOF_DEADLINE_MS)' \
  "$((LEGION_PROOF_DEADLINE_MS / 1000))"
readonly deadline_words
before_deadline() {
  local now=${EPOCHREALTIME/[.,]/}
  (( 10#$now / 1000 < LEGION_PROOF_DEADLINE_MS ))
}
before_deadline || { echo "FAIL: ${deadline_words} has passed" >&2; exit 1; }
export LEGION_PROOF_DEADLINE_MS

command -v "$claude_bin" >/dev/null 2>&1 || { echo "FAIL: $claude_bin is not on PATH" >&2; exit 1; }
for tool in tmux curl jq; do
  command -v "$tool" >/dev/null 2>&1 || { echo "FAIL: $tool is required" >&2; exit 1; }
done

workdir="$(mktemp -d /tmp/claude-clear-rebind.XXXXXX)"
readonly workdir
readonly tmux_socket="${workdir}/tmux.sock"
tmux() { command tmux -S "$tmux_socket" "$@"; }
readonly claude_output="${workdir}/claude-output.txt"
tmux_session="claude-clear-rebind-${workdir##*.}"
session_ids=()
claude_pid=""
server_pid=""

fail() {
  printf 'FAIL: %s\n' "$*" >&2
  [[ -n "$tmux_session" ]] && tmux capture-pane -pt "$tmux_session" >&2 || true
  if [[ -f "$claude_output" ]]; then
    printf -- '--- claude pane output (%s) ---\n' "$claude_output" >&2
    cat "$claude_output" >&2 || true
  fi
  exit 1
}

cleanup() {
  [[ -n "$tmux_session" ]] && tmux kill-session -t "$tmux_session" 2>/dev/null || true
  local deadline=$((SECONDS + 10)) pid
  for pid in "$claude_pid" "$server_pid"; do
    while [[ -n "$pid" ]] && kill -0 "$pid" 2>/dev/null && (( SECONDS < deadline )); do
      sleep 0.2
    done
  done
  for id in "${session_ids[@]}"; do
    curl --connect-timeout 2 --max-time 5 -fsS -o /dev/null -X DELETE \
      "${envoy_url}/v1/interests/${id}" || true
  done
  rm -rf "${CLAUDE_CONFIG_DIR:-$HOME/.claude}/projects/${workdir//[^A-Za-z0-9]/-}" "$workdir"
}
trap cleanup EXIT INT TERM

if [[ -n "${CLAUDE_PLUGIN_DIR:-}" ]]; then
  plugin_dir="$(CDPATH='' cd "$CLAUDE_PLUGIN_DIR" && pwd)"
else
  plugin_dir="${workdir}/claude-envoy"
  bun "$(dirname "${BASH_SOURCE[0]}")/build.ts" --out "$plugin_dir" >/dev/null ||
    fail "the plugin did not build into ${plugin_dir}"
fi
readonly plugin_dir

entries() {
  local rows
  rows="$(curl --connect-timeout 2 --max-time 5 -fsS "${envoy_url}/v1/sessions")" \
    || fail "the Envoy listener at ${envoy_url} did not answer /v1/sessions"
  jq -c --arg dir "$workdir" '[.[] | select(.dir == $dir) | {session_id, topics}]' <<<"$rows"
}

await_entries() {
  local out
  while :; do
    out="$(entries | jq -cr "$@")"
    [[ -n "$out" ]] && { printf '%s\n' "$out"; return 0; }
    before_deadline || return 1
    sleep 1
  done
}

answer_startup_dialogs() {
  local pane
  while :; do
    pane="$(tmux capture-pane -pt "$tmux_session" 2>/dev/null || true)"
    if [[ "$pane" == *"Yes, I trust this folder"* ]]; then
      tmux send-keys -t "$tmux_session" Down Enter
    elif [[ "$pane" == *"New MCP server found"* ]]; then
      tmux send-keys -t "$tmux_session" Enter
    elif [[ "$pane" == *"shift+tab to cycle"* || "$pane" == *"? for shortcuts"* ]]; then
      return 0
    fi
    before_deadline || return 1
    sleep 1
  done
}

printf 'starting Claude /clear rebind smoke %s; watch it with: tmux -S %s attach -t %s\n' \
  "$tmux_session" "$tmux_socket" "$tmux_session"
tmux new-session -d -s "$tmux_session" -x 220 -y 50 -c "$workdir" \
  env ENVOY_NATS_URL="$nats_url" ENVOY_URL="$envoy_url" ENVOY_HEARTBEAT_MS="$heartbeat_ms" \
  CLAUDE_PROJECT_DIR="$workdir" \
  "$claude_bin" --setting-sources project,local --plugin-dir "$plugin_dir"
tmux set-option -t "$tmux_session" remain-on-exit on
claude_pid="$(tmux display-message -p -t "$tmux_session" '#{pane_pid}')"
tmux pipe-pane -t "$tmux_session" -o "cat >> '${claude_output}'"
answer_startup_dialogs || fail "Claude did not reach its prompt by ${deadline_words}"

before="$(await_entries 'if length == 1 then .[0].session_id else empty end')" \
  || fail "no single registry entry for ${workdir} by ${deadline_words}: $(entries)"
session_ids+=("$before")
server_pid="$(pgrep -P "$claude_pid" -f 'dist/envoy-channel.js' | head -1)" || true
[[ -n "$server_pid" ]] || fail "no channel server process (dist/envoy-channel.js) under Claude pid ${claude_pid}"
printf 'registered %s\n' "$before"

tmux send-keys -t "$tmux_session" "/clear" Enter
cleared_at=$SECONDS
# shellcheck disable=SC2016 # $old is a jq variable
after_id="$(await_entries --arg old "$before" \
  'if length == 1 and .[0].session_id != $old then .[0].session_id else empty end')" \
  || fail "the entry did not move off ${before} by ${deadline_words}: $(entries)"
session_ids+=("$after_id")
moved=$((SECONDS - cleared_at))
printf 'the entry moved %ss after /clear (heartbeat every %sms)\n' "$moved" "$heartbeat_ms"

check_entry() {
  local entry
  entry="$(entries | jq -c --arg id "$after_id" '.[] | select(.session_id == $id)')"
  printf '%s: %s\n' "$1" "$entry"
  jq -e --arg own "notifications.agent.${after_id}" '(.topics // []) | index($own)' <<<"$entry" >/dev/null \
    || fail "the new entry does not list its own direct subject notifications.agent.${after_id}"
  if jq -e --arg old "notifications.agent.${before}" '(.topics // []) | index($old)' <<<"$entry" >/dev/null; then
    fail "the new entry still lists the pre-/clear direct subject notifications.agent.${before}"
  fi
}
check_entry "after /clear"
move_limit=$((heartbeat_ms / 1000 - 1))
(( move_limit > 10 )) && move_limit=10
(( move_limit < 2 )) && move_limit=2
(( moved <= move_limit )) \
  || fail "the entry moved ${moved}s after /clear; the handoff poll should move it within ${move_limit}s"
sleep $((2 * heartbeat_ms / 1000 + 1))
check_entry "two heartbeats later"
printf 'PASS: /clear moved the entry %s -> %s without the old direct subject (plugin %s)\n' \
  "$before" "$after_id" "$plugin_dir"
