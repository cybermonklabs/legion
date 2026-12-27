#!/usr/bin/env bash
# What report-test-keys.sh writes, and what it leaves running, in each way it can end, and that its
# step in ci.yaml cannot change the job's result. bazel, testkeys and jq are stand-ins.
# usage: test-keys-step.test.sh [<report-test-keys.sh> [<ci.yaml>]]
set -euo pipefail

here=$(dirname -- "${BASH_SOURCE[0]}")
# shellcheck source=bazel/sh/test-lib.sh disable=SC1091
source "$here/../../bazel/sh/test-lib.sh"
script=${1:-$here/report-test-keys.sh}
workflow=${2:-$here/../workflows/ci.yaml}
target=//packages/envoy/internal/cistore:cistore_test
root=$(mktemp -d "${TEST_TMPDIR:-${TMPDIR:-/tmp}}/test-keys-step.XXXXXX")
trap 'rm -rf -- "$root"' EXIT
set -m # the script must not inherit an ignored SIGINT, as an async command of a shell without it does

mkdir -p "$root/bin"
# A stand-in bazel: it records the command, and hangs, fails or answers as the case asks. The
# testkeys that it builds is this stand-in again.
cat > "$root/bin/bazel" <<'STANDIN'
#!/usr/bin/env bash
case " $* " in
  *" cquery "*" --output=starlark "*) kind=runfiles ;;
  *" cquery "*) kind=cquery ;;
  *" mod "*) kind=repos ;;
  *" --script_path="*) kind=build ;;
  *) kind=compare ;;
esac
printf '%s\n' "$kind" >> "$CASE/calls"
if [ "${HANG:-}" = "$kind" ]; then echo $$ > "$CASE/pid"; exec sleep 120; fi
if [ "${DEAF:-}" = "$kind" ]; then echo $$ > "$CASE/pid"; trap '' TERM; while :; do sleep 0.1; done; fi
if [ "${FAIL:-}" = "$kind" ]; then exit "$CODE"; fi
for word in "$@"; do
  case $word in --script_path=*) cp -- "$0" "${word#*=}" ;; esac
done
if [ "$kind" = compare ]; then echo 'the table' >> "$GITHUB_STEP_SUMMARY"; fi
exit 0
STANDIN
# A stand-in jq: it answers the options the script asks for, after a wait the signal cases need, or
# fails as the case asks. The script must not read its options from a jq that failed.
cat > "$root/bin/jq" <<'STANDIN'
#!/usr/bin/env bash
echo $$ > "$CASE/jq-started"
sleep "${JQ_SECONDS:-0}"
if [ -n "${JQ_FAILS:-}" ]; then echo 'jq: error' >&2; exit "$JQ_FAILS"; fi
printf -- '--config=ci\n--jobs=8\n'
STANDIN
# A stand-in df: 50 GB are free, or what the case says.
cat > "$root/bin/df" <<'STANDIN'
#!/usr/bin/env bash
printf 'Avail\n%s\n' "${FREE_KB:-52428800}"
STANDIN
chmod +x "$root/bin/bazel" "$root/bin/jq" "$root/bin/df"

events="{\"id\":{\"testResult\":{\"label\":\"${target}_shard_2\"}}}"

# run <name> [VAR=value …]: runs the script, and sets code, said, calls and alive for the checks.
# CASE_EVENTS, CASE_SUMMARY, CASE_SIGNAL, CASE_AFTER and CASE_JOB_AGE steer the case itself.
run() {
  local name=$1 step
  shift
  local case="$root/$name"
  mkdir -p "$case/bep" "$case/tmp"
  : > "$case/calls"
  : > "$case/summary"
  touch -d "-${CASE_JOB_AGE:-60} seconds" "$case/event.json"
  [ "${CASE_EVENTS:-$events}" = none ] || printf '%s\n' "${CASE_EVENTS:-$events}" > "$case/bep/bep.json"
  env PATH="$root/bin:$PATH" BAZEL="$root/bin/bazel" CASE="$case" BEP_DIR="$case/bep" \
    RUNNER_TEMP="$case/tmp" TESTED_SHA=0000000000000000000000000000000000000000 \
    GITHUB_EVENT_PATH="$case/event.json" GITHUB_STEP_SUMMARY="${CASE_SUMMARY:-$case/summary}" "$@" \
    bash "$script" "$target" > "$case/out" 2>&1 &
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
  said=$(<"$case/summary")
  if [ -e "$case/tmp/test-keys" ]; then said+=' [and left its files]'; fi
  calls=$(tr '\n' ' ' < "$case/calls")
  alive=none
  if [ -s "$case/pid" ]; then
    sleep 0.5
    if kill -0 "$(<"$case/pid")" 2>/dev/null; then
      alive=yes
      kill -KILL "$(<"$case/pid")" 2>/dev/null || true
    else
      alive=no
    fi
  fi
}

no_table="**There is no table of the test keys of \`$target\`:**"
report_alone='It is a report alone, so no test and no result of this job depends on it.'

echo "The script $script:"

run works
check 'all five commands run, and the table is all that the summary holds' \
  "$(is "$code|$said|$calls" '0|the table|cquery runfiles repos build compare ')"

CASE_EVENTS=none run no-events
check 'no build events: it says that the target did not run, and runs no bazel' \
  "$(is "$code|$said|$calls" "0|\`$target\` did not run in this job, so there is no table of its test keys.|")"

CASE_EVENTS="{\"id\":{\"testResult\":{\"label\":\"${target}_shards_test\"}}}" run other-target
check 'a result of another target whose name starts the same does not count' "$(contains "$code|$said|$calls" 'did not run in this job')"

CASE_JOB_AGE=5460 run last-minutes
check 'a job in its last ten minutes: it says so, and runs no bazel' \
  "$(is "$code|$said|$calls" "0|There is no table of the test keys of \`$target\`: this job has less than 10 of its 100 minutes left.|")"
CASE_JOB_AGE=5340 run eleven-minutes
check 'a job with eleven minutes left gets its table' "$(is "$code|$said" '0|the table')"

run little-disk FREE_KB=2097151
check 'a runner with little disk left: it says so, and runs no bazel' \
  "$(is "$code|$said|$calls" "0|There is no table of the test keys of \`$target\`: this runner has less than 2 GB of its disk left.|")"

fails() { # fails <command> <what the script calls it> <its exit code>
  run "$1-fails" FAIL="$1" CODE="$3"
  check "a failed $1 keeps its code and says what failed" \
    "$(is "$code|$said" "$3|$no_table $2 failed with exit code $3, and the log of this step says why. $report_alone")"
}
fails cquery 'asking Bazel what the test is built from' 37
fails runfiles 'asking Bazel which files the test gets' 11
fails repos 'asking Bazel for the names of its repositories' 12
fails build 'building testkeys' 1
fails compare 'comparing the keys' 2

run jq-fails JQ_FAILS=5
check 'a failed jq fails the script instead of emptying the options' \
  "$(is "$code|$said|$calls" "5|$no_table reading the options of the job's bazel test failed with exit code 5, and the log of this step says why. $report_alone|")"

# The first command always gets its turn, however slow the machine is.
run hangs HANG=cquery TEST_KEYS_SECONDS=5
check 'a command that hangs is stopped when the time is used up' \
  "$(is "$code|$said|$alive" "124|$no_table asking Bazel what the test is built from did not end in the 5 seconds that this report may take. $report_alone|no")"

run hangs-deaf DEAF=cquery TEST_KEYS_SECONDS=5
check 'a command that ignores that is killed, and the reason is the time as well' \
  "$(is "$code|$said|$alive" "124|$no_table asking Bazel what the test is built from did not end in the 5 seconds that this report may take. $report_alone|no")"

CASE_SUMMARY=/dev/full run no-summary FAIL=cquery CODE=23
check 'a summary it cannot write does not take the exit code away' "$(is "$code" 23)"

stopped='was stopped: the run was cancelled, or the step reached its limit.'
CASE_SIGNAL=TERM run term-while-bazel-runs HANG=compare
check 'SIGTERM while a command runs: 143, the reason, and nothing left running' \
  "$(is "$code|$said|$alive" "143|$no_table comparing the keys $stopped $report_alone|no")"

CASE_SIGNAL=INT run int-while-bazel-runs HANG=cquery
check 'SIGINT while a command runs: 130, the reason, and nothing left running' \
  "$(is "$code|$said|$alive" "130|$no_table asking Bazel what the test is built from $stopped $report_alone|no")"

CASE_SIGNAL=TERM CASE_AFTER=jq-started run term-outside-the-waits JQ_SECONDS=2
check 'SIGTERM between the commands: 143 and the reason, not the status of the last command' \
  "$(is "$code|$said" "143|$no_table reading the options of the job's bazel test $stopped $report_alone")"

CASE_SIGNAL=INT CASE_AFTER=jq-started run int-outside-the-waits JQ_SECONDS=2
check 'SIGINT between the commands: 130 and the reason' \
  "$(is "$code|$said" "130|$no_table reading the options of the job's bazel test $stopped $report_alone")"

CASE_SIGNAL=KILL run kill-while-bazel-runs HANG=compare
check 'SIGKILL: 137, and the script cannot say anything' "$(is "$code|$said" '137| [and left its files]')"

echo "Its step in $workflow:"
limits=$(python3 - "$workflow" <<'PY'
import sys
import yaml

job = yaml.safe_load(open(sys.argv[1]))['jobs']['ci']
steps = job['steps']
tests = [step.get('name') for step in steps].index('Build and test')
for at, step in enumerate(steps):
    if 'report-test-keys.sh' in step.get('run', ''):
        # A test could come to wait for the report only through a step that makes something for it.
        before = any(word in str(s) for s in steps[:tests + 1] for word in ('test-keys', 'testkeys'))
        print(job['timeout-minutes'], step.get('continue-on-error'), step['timeout-minutes'], at > tests and not before)
PY
)
read -r job_minutes forgiven step_minutes after_tests <<< "$limits"
check 'there is one such step, and its failure is no failure of the job' "$(is "$(wc -l <<< "$limits")|$forgiven" '1|True')"
check 'it runs after the tests, and no step up to them makes anything for it' "$(is "$after_tests" True)"
check "the job's limit is the one the script knows" "$(is "$(sed -n 's/^job_minutes=//p' "$script")" "$job_minutes")"
own=$(awk -F '[-}]' '/^seconds=/ { print $2 }' "$script")
fits=false
if ((own > 0 && own + 5 < step_minutes * 60)); then fits=true; fi
check "the script's own time, $own s, ends before the step's $step_minutes minutes" "$fits"

summary "the report of the test keys says how it ended, and cannot change the job's result"
