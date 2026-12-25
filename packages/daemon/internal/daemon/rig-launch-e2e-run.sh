#!/usr/bin/env bash
# Runs TestRigLaunch of rig_binary, this package's e2e-tagged test binary, as label-texts.sh runs a
# label's text tests (test_binary_env and run_go_case in
# packages/pi-legion/scripts/skill-scenarios/label-texts.sh): the e2e tag adds files and packages
# to the daemon's build, and the rig only compiles that binary for a scenario that reads no world
# texts, so this target is where the tagged TestRigLaunch runs.
set -euo pipefail

usage='usage: rig-launch-e2e-run.sh <rig binary runfile> <case adapter runfile>'
if [ "$#" -ne 2 ]; then
  echo "$usage" >&2
  exit 2
fi
runfiles=${TEST_SRCDIR:?Bazel sets TEST_SRCDIR for a test}
binary=$runfiles/$1
adapter=$2
if [ ! -f "$binary" ] || [ ! -x "$binary" ]; then
  echo "rig-launch-e2e-run.sh: no executable rig binary at $binary" >&2
  exit 2
fi

test_env=(env -u XML_OUTPUT_FILE -u RIG_TEXTS_REQUEST -u RIG_TEXTS_ANSWER
  -u LEGION_GO_RIG_CASE_CAP_TARGET -u LEGION_GO_RIG_CASE_CAPS -u LEGION_GO_RIG_CASE_CAP_CHECK -u LEGION_GO_RIG_ADAPTER)
for name in $(compgen -e); do
  case $name in
    TEST_TIMEOUT | TEST_SRCDIR | TEST_WORKSPACE | TEST_TARGET | TESTBRIDGE_*) test_env+=(-u "$name") ;;
  esac
done
test_env+=(GO_TEST_WRAP=0 LEGION_GO_CASE_RUNFILES="$runfiles")

status=0
output=$(cd "$runfiles/_main/packages/daemon/internal/daemon" &&
  "${test_env[@]}" "$runfiles/_main/bazel/go/wrapper.sh" --native "$adapter" "$binary" -test.run '^TestRigLaunch$' 2>&1) ||
  status=$?
printf '%s\n' "$output"
if [ "$status" -ne 0 ]; then
  echo "rig-launch-e2e-run.sh: TestRigLaunch failed: $binary exited $status" >&2
  exit "$status"
fi
if ! grep -qE '^--- PASS: TestRigLaunch \(' <<<"$output"; then
  echo "rig-launch-e2e-run.sh: $binary printed no '--- PASS: TestRigLaunch' line, so it ran no TestRigLaunch" >&2
  exit 1
fi
