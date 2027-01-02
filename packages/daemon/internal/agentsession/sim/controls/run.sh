#!/usr/bin/env bash
set -euo pipefail

control=${1:?usage: run.sh <control>}
here=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
root=$(cd "$here/../../../../../.." && pwd)
patch_file=$here/$control.patch

case $control in
ack-before-commit) kind=quint part=0 witness='trace_0\.itf\.json' want='answered before the model acknowledged' ;;
fence-without-epoch) kind=quint part=0 witness='trace_0\.itf\.json' want='want ErrFenced' ;;
start-without-fenced-write) kind=quint part=10 witness='witness_settleLostRun\.itf\.json' want='returned before its tool_started held' ;;
act-before-saving) kind=saved part=0 witness=kill-during-tool want='SavedBeforeActed:' ;;
rerun-in-doubt) kind=saved part=0 witness=lost-record want='NoSecondStart:' ;;
result-after-cancel) kind=saved part=3 witness=cancel-running want='CancelEndsTurn:' ;;
resend-mcp-call) kind=extensions part=0 witness=driver_recovery want='NoMCPResend: server received 2 calls' ;;
resend-mcp-call-executor) kind=extensions part=0 witness=executor_restart want='NoMCPResend: the executor holds a new record of the call after recovery' ;;
driver-sends-before-start) kind=extensions part=0 witness=hook_recovery want="NoSendWithoutStarted: server received 1 calls before the replacement's fenced write" ;;
executor-sends-before-start) kind=extensions part=0 witness=executor_cancel want='NoSendWithoutStarted: the executor issued 1 requests before its fenced write returned' ;;
fork-start-during-rewind) kind=fork part=0 witness=P-after-checkpoint want='NoStartAfterRewind:' ;;
fork-skip-recovered-close) kind=fork part=0 witness=P-after-checkpoint want='RewindStopsChildren:' ;;
fork-rewrite-after-crash) kind=fork part=0 witness=P-after-checkpoint want='OneRewindPerRequest:' ;;
fork-cover-request-only) kind=fork part=0 witness=P-after-checkpoint want='LineMatchesTree:' ;;
fork-rewind-before-turn-ends) kind=fork part=0 witness=P-after-checkpoint want='AbandonedTurnOffLine:' ;;
fork-clear-unlisted-input) kind=fork part=0 witness=P-after-checkpoint want='InputsSurviveRewind:' ;;
fork-reads-head) kind=fork part=0 witness=P-after-checkpoint want='ForkReadsFixedPrefix:' ;;
*)
  echo "control $control: no such control" >&2
  exit 2
  ;;
esac
case $kind in
quint) parts=1; limit=30m; if [ "$part" -eq 10 ]; then parts=11; fi ;;
saved) parts=4; limit=50s ;;
extensions) parts=1; limit=50s ;;
fork) parts=5; limit=50s ;;
esac
if [ "$kind" = quint ] && [ -n "${LEGION_TEST_SIM_TRACES:-}" ]; then limit=5m; fi
run="^TestSimulation$/^$kind$/^$witness$"
if [ "$kind" = fork ]; then run="^TestForkSimulation$/^$witness$"; fi

if [ -z "${LEGION_TEST_PG_DSN:-}" ]; then
  echo "control $control: LEGION_TEST_PG_DSN is not set, and without Postgres the test skips" >&2
  exit 2
fi
if [ "$kind" = quint ] && [ -z "${LEGION_TEST_SIM_TRACES:-}" ] && ! command -v quint >/dev/null; then
  echo "control $control: set LEGION_TEST_SIM_TRACES or put the pinned Quint on PATH" >&2
  exit 2
fi
if [ "$kind" = extensions ] && ! command -v quint >/dev/null; then
  echo "control $control: put the pinned Quint on PATH" >&2
  exit 2
fi

work=$(mktemp -d "${TMPDIR:-/tmp}/sim-control.XXXXXX")
trap 'rm -rf "$work"' EXIT

overlay=
for rel in $(sed -n 's|^+++ b/||p' "$patch_file"); do
  mkdir -p "$work/tree/$(dirname "$rel")"
  cp "$root/$rel" "$work/tree/$rel"
  overlay+="${overlay:+,}\"$root/$rel\":\"$work/tree/$rel\""
done
if [ -z "$overlay" ]; then
  echo "control $control: $patch_file names no file" >&2
  exit 2
fi
if ! answer=$(patch --batch --forward --fuzz=0 -p1 -d "$work/tree" < "$patch_file" 2>&1); then
  printf 'control %s: %s does not apply:\n%s\n' "$control" "$patch_file" "$answer" >&2
  exit 1
fi
printf '{"Replace":{%s}}\n' "$overlay" > "$work/overlay.json"

set +e
(cd "$root/packages/daemon" && go test -overlay="$work/overlay.json" -count=1 -v -failfast -timeout "$limit" \
  -run "$run" ./internal/agentsession/sim/ -sim-part-index="$part" -sim-part-count="$parts") > "$work/test.log" 2>&1
code=$?
set -e
log=${CONTROL_LOG_DIR:-$work}/$control.log
if [ "$log" != "$work/test.log" ]; then
  cp "$work/test.log" "$log"
fi

if [ "$code" -eq 0 ]; then
  echo "control $control: FAILED: the test passed with the control applied (log $log)" >&2
  exit 1
fi
if grep -q -- '--- SKIP' "$work/test.log"; then
  echo "control $control: FAILED: a test was skipped, so the run proves nothing (log $log)" >&2
  exit 1
fi
if ! grep -qF -- "$want" "$work/test.log"; then
  echo "control $control: FAILED: the test failed, but not with \"$want\" (log $log)" >&2
  grep -m 5 -E -- '--- FAIL|replay_test.go|sim_test.go|fork_test.go|forkreplay_test.go' "$work/test.log" >&2 || true
  exit 1
fi
echo "control $control: caught: $(grep -m 1 -F -- "$want" "$work/test.log" | sed 's/^[[:space:]]*//')"
