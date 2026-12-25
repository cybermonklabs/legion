#!/usr/bin/env bash
# The e2e tag adds files to the daemon's build, and the rig compiles these binaries only for
# scenarios that read no world texts, so a pull request runs the tagged tests here.
set -euo pipefail

usage='usage: rig-texts-e2e-run.sh <rig binaries runfile> <case adapter runfile>'
if [ "$#" -ne 2 ]; then
  echo "$usage" >&2
  exit 2
fi
runfiles=${TEST_SRCDIR:?Bazel sets TEST_SRCDIR for a test}
binaries=$runfiles/$1
adapter=$2

test_env=(env -u XML_OUTPUT_FILE -u RIG_TEXTS_REQUEST -u RIG_TEXTS_ANSWER
  -u LEGION_GO_RIG_CASE_CAP_TARGET -u LEGION_GO_RIG_CASE_CAPS -u LEGION_GO_RIG_CASE_CAP_CHECK -u LEGION_GO_RIG_ADAPTER)
for name in $(compgen -e); do
  case $name in
    TEST_TIMEOUT | TEST_SRCDIR | TEST_WORKSPACE | TEST_TARGET | TESTBRIDGE_*) test_env+=(-u "$name") ;;
  esac
done
test_env+=(GO_TEST_WRAP=0 LEGION_GO_CASE_RUNFILES="$runfiles")

run_test() {
  local pkg=$1 name=$2 binary=$binaries/$1.test output status=0 main
  if [ ! -f "$binary" ] || [ ! -x "$binary" ]; then
    echo "rig-texts-e2e-run.sh: no executable $pkg.test at $binary" >&2
    exit 2
  fi
  output=$(cd "$runfiles/_main/packages/daemon/internal/$pkg" &&
    "${test_env[@]}" "$runfiles/_main/bazel/go/wrapper.sh" --native "$adapter" "$binary" -test.run "^$name\$" 2>&1) ||
    status=$?
  printf '%s\n' "$output"
  if [ "$status" -ne 0 ]; then
    # A TestMain that fails runs no test, so its line is all that says why.
    main=$(grep -m 1 '^TestMain: ' <<<"$output" || :)
    echo "rig-texts-e2e-run.sh: $name failed: $binary exited $status${main:+; $main}" >&2
    exit "$status"
  fi
  # A test that finds no LEGION_TEST_PG_DSN outside CI skips, and a skip is no pass. The case adapter
  # runs the binary with -test.v=test2json, under which Go starts each result line with byte 0x16.
  if ! grep -qE $'^\x16?--- PASS: '"$name"' \(' <<<"$output"; then
    echo "rig-texts-e2e-run.sh: $binary printed no '--- PASS: $name' line, so it ran no $name" >&2
    exit 1
  fi
}

run_test workflow TestRigWorld
run_test daemon TestRigLaunch
run_test api TestRigPlanCheck
