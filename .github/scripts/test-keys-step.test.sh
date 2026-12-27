#!/usr/bin/env bash
# What the test-keys step of ci.yaml reports, and what it leaves running, in each way it can end.
# It runs the step's own `run` block, taken out of the workflow, against a stand-in for bazel and
# one for jq, so a change to the step that stops it reporting fails here.
# usage: test-keys-step.test.sh [<ci.yaml>]
set -euo pipefail

# shellcheck source=bazel/sh/test-lib.sh disable=SC1091
source "$(dirname -- "${BASH_SOURCE[0]}")/../../bazel/sh/test-lib.sh"
workflow=${1:-$(dirname -- "${BASH_SOURCE[0]}")/../workflows/ci.yaml}
root=$(mktemp -d "${TEST_TMPDIR:-${TMPDIR:-/tmp}}/test-keys-step.XXXXXX")
trap 'rm -rf -- "$root"' EXIT
set -m # the step must not inherit an ignored SIGINT, as an async command of a shell without it does

python3 - "$workflow" "$root/step.sh" <<'PY'
import sys
import yaml

steps = yaml.safe_load(open(sys.argv[1]))['jobs']['ci']['steps']
blocks = [s['run'] for s in steps if s.get('name') == 'Report the test keys of cistore_test']
if len(blocks) != 1:
    sys.exit(f'{sys.argv[1]}: {len(blocks)} steps named "Report the test keys of cistore_test", not 1')
open(sys.argv[2], 'w').write(blocks[0])
PY

mkdir -p "$root/bin"
# A stand-in bazel: it records the command, and hangs, fails or answers as the case asks.
cat > "$root/bin/bazel" <<'STANDIN'
#!/usr/bin/env bash
case " $* " in
  *" cquery "*" --output=starlark "*) kind=runfiles ;;
  *" cquery "*) kind=cquery ;;
  *" mod "*) kind=repos ;;
  *) kind=run ;;
esac
printf '%s\n' "$kind" >> "$CASE/calls"
if [ "${HANG:-}" = "$kind" ]; then echo $$ > "$CASE/pid"; exec sleep 120; fi
if [ "${FAIL:-}" = "$kind" ]; then exit "$CODE"; fi
[ "$kind" = cquery ] && printf '{}\n'
exit 0
STANDIN
# A stand-in jq: it answers the options the step asks for, after a wait the signal cases need, or
# fails as the case asks. The step must not read its options from a jq that failed.
cat > "$root/bin/jq" <<'STANDIN'
#!/usr/bin/env bash
echo $$ > "$CASE/jq-started"
sleep "${JQ_SECONDS:-0}"
if [ -n "${JQ_FAILS:-}" ]; then echo 'jq: error' >&2; exit "$JQ_FAILS"; fi
printf -- '--config=ci\n--jobs=8\n'
STANDIN
chmod +x "$root/bin/bazel" "$root/bin/jq"

events='{"id":{"testResult":{"label":"//packages/envoy/internal/cistore:cistore_test_shard_2"}}}'

# run <name> [VAR=value …]: runs the step, and sets code, lines, calls and alive for the checks.
# CASE_EVENTS, CASE_SUMMARY, CASE_SIGNAL and CASE_AFTER steer the case itself.
run() {
  local name=$1 step
  shift
  local case="$root/$name"
  mkdir -p "$case/bep" "$case/tmp"
  : > "$case/calls"
  : > "$case/summary"
  [ "${CASE_EVENTS:-$events}" = none ] || printf '%s\n' "${CASE_EVENTS:-$events}" > "$case/bep/bep.json"
  env PATH="$root/bin:$PATH" BAZEL="$root/bin/bazel" CASE="$case" BEP_DIR="$case/bep" \
    RUNNER_TEMP="$case/tmp" TESTED_SHA=0000000000000000000000000000000000000000 \
    GITHUB_STEP_SUMMARY="${CASE_SUMMARY:-$case/summary}" "$@" \
    bash "$root/step.sh" > "$case/out" 2>&1 &
  step=$!
  if [ -n "${CASE_SIGNAL:-}" ]; then
    local marker=$case/${CASE_AFTER:-pid} waited=0
    while [ ! -s "$marker" ] && [ "$waited" -lt 200 ]; do sleep 0.05; waited=$((waited + 1)); done
    if [ ! -s "$marker" ]; then
      echo "  UNKNOWN: $name never reached $marker" >&2
      FAIL=$((FAIL + 1))
      wait "$step" || true
      return 0
    fi
    sleep 0.2
    kill "-$CASE_SIGNAL" "$step" 2>/dev/null || true
  fi
  set +e
  wait "$step"
  code=$?
  set -e
  lines=$(awk 'END { print NR }' "$case/summary")
  calls=$(tr '\n' ' ' < "$case/calls")
  alive=none
  if [ -s "$case/pid" ]; then
    sleep 0.5
    if kill -0 "$(cat "$case/pid")" 2>/dev/null; then
      alive=yes
      kill -KILL "$(cat "$case/pid")" 2>/dev/null || true
    else
      alive=no
    fi
  fi
}

echo "The step of $workflow:"

run works
check 'all four commands run, and the step says nothing of its own' \
  "$(is "$code|$lines|$calls" '0|0|cquery runfiles repos run ')"

CASE_EVENTS=none run no-events
check 'no events file: the step reports that the target did not run' "$(is "$code|$lines|$calls" '0|1|')"
check 'no events file: and it runs no bazel' "$(contains "$(cat "$root/no-events/summary")" 'did not run in this job')"

CASE_EVENTS='{"id":{"testResult":{"label":"//packages/envoy/internal/cistore:cistore_test_shards_test"}}}' run other-target
check 'a result of another target whose name starts the same does not count' "$(is "$code|$lines|$calls" '0|1|')"

run cquery-fails FAIL=cquery CODE=37
check 'a failed cquery keeps its code and writes the line' "$(is "$code|$lines" '37|1')"

run keys-fail FAIL=run CODE=1
check 'a failed testkeys keeps its code and writes the line' "$(is "$code|$lines" '1|1')"

run jq-fails JQ_FAILS=5
check 'a failed jq fails the step instead of emptying the options' "$(is "$code|$lines|$calls" '5|1|')"

run runfiles-fail FAIL=runfiles CODE=11
check "a failed list of the test's own files keeps its code and writes the line" "$(is "$code|$lines" '11|1')"

run repos-fail FAIL=repos CODE=12
check 'a failed repository mapping keeps its code and writes the line' "$(is "$code|$lines" '12|1')"

CASE_SUMMARY=/dev/full run no-summary FAIL=cquery CODE=23
check 'a summary it cannot write does not take the exit code away' "$(is "$code" 23)"

CASE_SIGNAL=TERM run term-while-bazel-runs HANG=run
check 'SIGTERM while bazel runs: 143 and the line' "$(is "$code|$lines" '143|1')"
check 'SIGTERM while bazel runs: nothing of the step is left running' "$(is "$alive" no)"

CASE_SIGNAL=INT run int-while-bazel-runs HANG=cquery
check 'SIGINT while bazel runs: 130 and the line' "$(is "$code|$lines" '130|1')"
check 'SIGINT while bazel runs: nothing of the step is left running' "$(is "$alive" no)"

CASE_SIGNAL=TERM CASE_AFTER=jq-started run term-outside-the-waits JQ_SECONDS=2
check 'SIGTERM outside both waits: 143 and the line, not the status of the last command' \
  "$(is "$code|$lines" '143|1')"

CASE_SIGNAL=INT CASE_AFTER=jq-started run int-outside-the-waits JQ_SECONDS=2
check 'SIGINT outside both waits: 130 and the line' "$(is "$code|$lines" '130|1')"

CASE_SIGNAL=KILL run kill-while-bazel-runs HANG=run
check 'SIGKILL: 137, and the step cannot write a line' "$(is "$code|$lines" '137|0')"

summary "the test-keys step reports in each way it can end"
