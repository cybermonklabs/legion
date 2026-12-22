#!/usr/bin/env bash
# Runs one control of TestSimulation: the control's patch applied to private copies of the files it
# mutates (go test -overlay, so the tree does not change), then the one subtest that must catch it.
# It passes only when that test fails, nothing was skipped, and the output names the control's
# rule. Usage: run.sh <control>, a patch name in this directory less .patch.
set -euo pipefail

control=${1:?usage: run.sh <control>}
here=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
root=$(cd "$here/../../../../../.." && pwd)
patch_file=$here/$control.patch

case $control in
ack-before-commit) run='^TestSimulation$/^quint$' want='answered before the model acknowledged' ;;
fence-without-epoch) run='^TestSimulation$/^quint$' want='want ErrFenced' ;;
start-without-fenced-write) run='^TestSimulation$/^quint$' want='returned before its tool_started held' ;;
act-before-saving) run='^TestSimulation$/^saved$/^kill-during-tool$' want='SavedBeforeActed:' ;;
rerun-in-doubt) run='^TestSimulation$/^saved$/^lost-record$' want='NoSecondStart:' ;;
result-after-cancel) run='^TestSimulation$/^saved$/^cancel-running$' want='CancelEndsTurn:' ;;
resend-mcp-call) run='^TestSimulation$/^extensions$/^driver_recovery$' want='NoMCPResend: server received 2 calls' ;;
resend-mcp-call-executor) run='^TestSimulation$/^extensions$/^executor_restart$' want='NoMCPResend: the executor holds a new record of the call after recovery' ;;
driver-sends-before-start) run='^TestSimulation$/^extensions$/^hook_recovery$' want="NoSendWithoutStarted: server received 1 calls before the replacement's fenced write" ;;
executor-sends-before-start) run='^TestSimulation$/^extensions$/^executor_cancel$' want='NoSendWithoutStarted: the executor issued 1 requests before its fenced write returned' ;;
*)
  echo "control $control: no such control" >&2
  exit 2
  ;;
esac

if [ -z "${LEGION_TEST_PG_DSN:-}" ]; then
  echo "control $control: LEGION_TEST_PG_DSN is not set, and without Postgres TestSimulation skips" >&2
  exit 2
fi
if ! command -v quint >/dev/null; then
  echo "control $control: quint is not on PATH, and TestSimulation's replay needs it" >&2
  exit 2
fi

work=$(mktemp -d "${TMPDIR:-/tmp}/sim-control.XXXXXX")
trap 'rm -rf "$work"' EXIT

# One copy per file the patch names, patched as go_control_test patches it.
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
(cd "$root/packages/daemon" && go test -overlay="$work/overlay.json" -count=1 -v -failfast -timeout 30m \
  -run "$run" ./internal/agentsession/sim/) > "$work/test.log" 2>&1
code=$?
set -e
log=${CONTROL_LOG_DIR:-$work}/$control.log
if [ "$log" != "$work/test.log" ]; then
  cp "$work/test.log" "$log"
fi

if [ "$code" -eq 0 ]; then
  echo "control $control: FAILED: TestSimulation passed with the control applied (log $log)" >&2
  exit 1
fi
if grep -q -- '--- SKIP' "$work/test.log"; then
  echo "control $control: FAILED: a test was skipped, so the run proves nothing (log $log)" >&2
  exit 1
fi
if ! grep -qF -- "$want" "$work/test.log"; then
  echo "control $control: FAILED: TestSimulation failed, but not with \"$want\" (log $log)" >&2
  grep -m 5 -E -- '--- FAIL|replay_test.go|sim_test.go' "$work/test.log" >&2 || true
  exit 1
fi
echo "control $control: caught: $(grep -m 1 -F -- "$want" "$work/test.log" | sed 's/^[[:space:]]*//')"
