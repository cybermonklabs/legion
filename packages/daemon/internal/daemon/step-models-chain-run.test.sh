#!/usr/bin/env bash
# Harness for step-models-chain-run.sh, the runner of daemon_step_models_chain_test, over a
# stand-in inner test:
#   passed            the inner writes a nonempty passed.txt: the target passes; the inner ran with
#                     its arguments, LEGION_E2E_STEP_MODELS_EVIDENCE naming a new, empty directory
#                     step-models-evidence of the undeclared outputs, and LEGION_E2E_DAEMON_LOG
#                     daemon.log in it, where the pass file stays;
#   missing           the inner passes and writes no passed.txt: the target fails, naming the file;
#   empty             the inner passes and writes an empty passed.txt: the target fails, naming the
#                     file;
#   inherited         an evidence directory the caller names, with a nonempty passed.txt, does not
#                     count: the inner gets the runner's own, and the target fails;
#   inner fails       the target fails with the inner's status, and passed.txt is never checked;
#   earlier evidence  the outputs already hold step-models-evidence with a passed.txt: the target
#                     fails, and the inner never runs;
#   usage             no inner is refused, and no undeclared outputs too.
#
# Run from anywhere: bash packages/daemon/internal/daemon/step-models-chain-run.test.sh
set -euo pipefail

script_dir=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
runner=$script_dir/step-models-chain-run.sh

PASS=0
FAIL=0
check() {
  if [ "$2" = true ]; then
    echo "  PASS: $1"
    PASS=$((PASS + 1))
  else
    echo "  FAIL: $1"
    FAIL=$((FAIL + 1))
  fi
}
is() { [ "$1" = "$2" ] && echo true || echo false; }
contains() { grep -q -- "$2" <<< "$1" && echo true || echo false; }
summary() {
  echo
  echo "Results: $PASS passed, $FAIL failed"
  [ "$FAIL" -eq 0 ] || exit 1
  echo "PASS: $1"
}

work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT

# The stand-in inner test: each argument on a line of its own on stdout; in $work/inner.env the two
# variables the runner exports and how many entries the evidence directory held when it started;
# then passed.txt as $PASS_FILE says (nonempty, empty, or none when unset), and the status
# $INNER_STATUS (0 by default).
cat > "$work/inner" <<SH
#!/usr/bin/env bash
printf 'arg: %s\n' "\$@"
{
  echo "evidence=\$LEGION_E2E_STEP_MODELS_EVIDENCE"
  echo "daemon_log=\$LEGION_E2E_DAEMON_LOG"
  echo "entries=\$(ls -A "\$LEGION_E2E_STEP_MODELS_EVIDENCE" | wc -l)"
} > '$work/inner.env'
case \${PASS_FILE:-} in
  nonempty) echo "TestStepModelsLive passed every check" > "\$LEGION_E2E_STEP_MODELS_EVIDENCE/passed.txt" ;;
  empty) : > "\$LEGION_E2E_STEP_MODELS_EVIDENCE/passed.txt" ;;
esac
exit "\${INNER_STATUS:-0}"
SH
chmod +x "$work/inner"

# run <name> <command>...: runs the command with the undeclared outputs at $work/<name>.outputs,
# its stdout in $work/<name>.out, its stderr in $work/<name>.err and its status in
# $work/<name>.status.
run() {
  local name=$1 status=0
  shift
  rm -f "$work/inner.env"
  mkdir -p "$work/$name.outputs"
  TEST_UNDECLARED_OUTPUTS_DIR=$work/$name.outputs "$@" > "$work/$name.out" 2> "$work/$name.err" || status=$?
  echo "$status" > "$work/$name.status"
}
env_of() { sed -n "s/^$1=//p" "$work/inner.env"; }
ran() { [ -e "$work/inner.env" ] && echo true || echo false; }

echo "passed"
PASS_FILE=nonempty run passed "$runner" "$work/inner" -test.run '^(TestStepModelsLive)$' -test.v
evidence=$work/passed.outputs/step-models-evidence
check "it passes" "$(is "$(cat "$work/passed.status")" 0)"
check "the inner runs with its arguments" \
  "$(is "$(grep '^arg: ' "$work/passed.out" | paste -sd ' ' -)" 'arg: -test.run arg: ^(TestStepModelsLive)$ arg: -test.v')"
check "LEGION_E2E_STEP_MODELS_EVIDENCE names step-models-evidence of the undeclared outputs" \
  "$(is "$(env_of evidence)" "$evidence")"
check "LEGION_E2E_DAEMON_LOG names daemon.log in it" "$(is "$(env_of daemon_log)" "$evidence/daemon.log")"
check "the directory is there and empty when the inner starts" "$(is "$(env_of entries | tr -d ' ')" 0)"
check "the pass file stays in the undeclared outputs" "$( [ -s "$evidence/passed.txt" ] && echo true || echo false)"
check "it says the chain passed" "$(contains "$(cat "$work/passed.out")" 'the step-models chain passed: TestStepModelsLive passed every check')"

echo "missing"
run missing "$runner" "$work/inner"
check "it fails" "$(is "$(cat "$work/missing.status")" 1)"
check "it names the missing pass file" \
  "$(contains "$(cat "$work/missing.err")" "TestStepModelsLive wrote no $work/missing.outputs/step-models-evidence/passed.txt")"

echo "empty"
PASS_FILE=empty run empty "$runner" "$work/inner"
check "it fails" "$(is "$(cat "$work/empty.status")" 1)"
check "it names the empty pass file" \
  "$(contains "$(cat "$work/empty.err")" "$work/empty.outputs/step-models-evidence/passed.txt is empty")"

echo "inherited"
mkdir -p "$work/theirs"
echo "an earlier pass" > "$work/theirs/passed.txt"
LEGION_E2E_STEP_MODELS_EVIDENCE=$work/theirs LEGION_E2E_DAEMON_LOG=$work/theirs/daemon.log run inherited "$runner" "$work/inner"
check "it fails" "$(is "$(cat "$work/inherited.status")" 1)"
check "the inner gets the runner's own directory" \
  "$(is "$(env_of evidence)" "$work/inherited.outputs/step-models-evidence")"
check "and the runner's own daemon log" \
  "$(is "$(env_of daemon_log)" "$work/inherited.outputs/step-models-evidence/daemon.log")"
check "it names its own missing pass file" \
  "$(contains "$(cat "$work/inherited.err")" "wrote no $work/inherited.outputs/step-models-evidence/passed.txt")"

echo "inner fails"
INNER_STATUS=5 run inner_fails "$runner" "$work/inner"
check "it fails with the inner's status" "$(is "$(cat "$work/inner_fails.status")" 5)"
check "the pass file is never checked" "$(is "$(cat "$work/inner_fails.err")" "")"

echo "earlier evidence"
mkdir -p "$work/earlier.outputs/step-models-evidence"
echo "an earlier pass" > "$work/earlier.outputs/step-models-evidence/passed.txt"
PASS_FILE=nonempty run earlier "$runner" "$work/inner"
check "it fails" "$(is "$(cat "$work/earlier.status")" 1)"
check "it names the directory already there" \
  "$(contains "$(cat "$work/earlier.err")" "$work/earlier.outputs/step-models-evidence is already there")"
check "the inner never ran" "$(is "$(ran)" false)"

echo "usage"
run usage "$runner"
check "no inner is refused" "$(is "$(cat "$work/usage.status")" 2)"
check "the inner never ran" "$(is "$(ran)" false)"
status=0
env -u TEST_UNDECLARED_OUTPUTS_DIR "$runner" "$work/inner" > /dev/null 2> "$work/no-outputs.err" || status=$?
check "no undeclared outputs is refused" "$( [ "$status" -ne 0 ] && echo true || echo false)"
check "it names the variable" "$(contains "$(cat "$work/no-outputs.err")" 'TEST_UNDECLARED_OUTPUTS_DIR')"
check "the inner never ran" "$(is "$(ran)" false)"

summary "step-models-chain-run.sh gives the chain an evidence directory of its own and fails the target unless a nonempty passed.txt is there once the inner passed"
