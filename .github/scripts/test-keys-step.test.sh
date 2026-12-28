#!/usr/bin/env bash
# What report-test-keys.sh writes, and what it leaves running, in each way it can end, and that its
# step in ci.yaml cannot change the job's result. bazel, testkeys, jq, df and ps are stand-ins.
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
# A bazel command of the script must not wait for the job's own bazel, and the testkeys it builds
# must be built as the job builds.
if [ "$kind" != compare ]; then
  case " $* " in *" --noblock_for_lock "*) ;; *) echo "$kind waits for the lock" >> "$CASE/flags" ;; esac
fi
if [ "$kind" = build ]; then
  case " $* " in *" --config=ci "*) ;; *) echo "build without --config=ci" >> "$CASE/flags" ;; esac
fi
if [ "${HANG:-}" = "$kind" ]; then echo $$ > "$CASE/pid"; exec sleep 120; fi
if [ "${DEAF:-}" = "$kind" ]; then echo $$ > "$CASE/pid"; trap '' TERM; while :; do sleep 0.1; done; fi
if [ "${FAIL:-}" = "$kind" ]; then exit "$CODE"; fi
for word in "$@"; do
  case $word in --script_path=*) cp -- "$0" "${word#*=}" ;; esac
done
if [ "$kind" = compare ]; then
  echo 'the table' >> "$GITHUB_STEP_SUMMARY"
  for word in "$@"; do
    if [ "${last:-}" = -store ]; then printf '%s\n' "$word" > "$CASE/store"; fi
    last=$word
  done
  if [ -n "${BUCKET_FAILS:-}" ]; then
    {
      echo '2026/12/27 21:00:01 S3 DOWNLOAD legion-cache ac/11/1111 Access Denied.'
      echo '2026/12/27 21:00:01 S3 DOWNLOAD legion-cache ac/22/2222 NOT FOUND'
      echo '2026/12/27 21:00:01 S3 DOWNLOAD legion-cache ac/33/3333 OK'
      echo '2026/12/27 21:00:01 S3 DOWNLOAD legion-cache ac/44/4444 Access Denied.'
      echo '2026/12/27 21:00:02 S3 UPLOAD legion-cache ac/55/5555 503 Service Unavailable'
    } >> "$RUNNER_TEMP/bazel-remote.log"
  fi
fi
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
# A stand-in grep: it reads the build events as grep does, after a wait the case asks for, or it
# ignores SIGTERM and never ends.
cat > "$root/bin/grep" <<STANDIN
#!/usr/bin/env bash
if [ -n "\${GREP_DEAF:-}" ]; then echo \$\$ > "\$CASE/pid"; trap '' TERM; while :; do sleep 0.1; done; fi
if [ -n "\${GREP_SECONDS:-}" ]; then
  echo \$\$ > "\$CASE/pid"
  sleep "\$GREP_SECONDS" &
  trap 'kill \$!; exit 143' TERM
  wait \$!
fi
exec $(command -v grep) "\$@"
STANDIN
# A stand-in df: 50 GB are free, or what the case says.
cat > "$root/bin/df" <<'STANDIN'
#!/usr/bin/env bash
printf 'Avail\n%s\n' "${FREE_KB:-52428800}"
STANDIN
# A stand-in ps: the script runs under a runner's worker, pid 4242, of the age the case says, or
# under none. It answers comm, ppid and etimes, as the script asks.
cat > "$root/bin/ps" <<'STANDIN'
#!/usr/bin/env bash
if [ "${*: -1}" = 4242 ]; then
  echo "Runner.Worker 1 $CASE_JOB_AGE"
elif [ "$CASE_JOB_AGE" = none ]; then
  echo 'bash 1 5'
else
  echo 'bash 4242 5'
fi
STANDIN
chmod +x "$root/bin/bazel" "$root/bin/jq" "$root/bin/grep" "$root/bin/df" "$root/bin/ps"

# The step's run line, as ci.yaml has it.
step_run=$(python3 - "$workflow" <<'PY'
import sys
import yaml

for step in yaml.safe_load(open(sys.argv[1]))['jobs']['ci']['steps']:
    if 'report-test-keys.sh' in step.get('run', ''):
        print(step['run'])
PY
)

events="{\"id\":{\"testResult\":{\"label\":\"${target}_shard_2\"}}}"

# run <name> [VAR=value …]: runs the script, and sets code, said, calls, alive and took (its time in
# milliseconds) for the checks.
# CASE_EVENTS, CASE_SUMMARY, CASE_SIGNAL, CASE_AFTER, CASE_JOB_AGE, CASE_CACHE and CASE_STEP steer
# the case itself. With CASE_STEP, it runs the step's run line as the runner does, in `bash -e`, and
# a signal goes to that shell alone, as the runner sends it.
run() {
  local name=$1 step
  shift
  local case="$root/$name" command=(bash "$script" "$target")
  mkdir -p "$case/bep" "$case/tmp"
  : > "$case/calls"
  : > "$case/summary"
  # The runner writes the event file again for each step, so it is always new.
  touch "$case/event.json"
  [ "${CASE_EVENTS:-$events}" = none ] || printf '%s\n' "${CASE_EVENTS:-$events}" > "$case/bep/bep.json"
  if [ -n "${CASE_CACHE:-}" ]; then
    echo '1 1' > "$case/tmp/bazel-remote.pid"
    # A failure from before the report is none of its business.
    echo '2026/12/27 20:00:00 S3 DOWNLOAD legion-cache ac/66/6666 Access Denied.' > "$case/tmp/bazel-remote.log"
  fi
  if [ -n "${CASE_STEP:-}" ]; then
    mkdir -p "$case/.github/scripts"
    ln -s "$(realpath "$script")" "$case/.github/scripts/report-test-keys.sh"
    printf '%s\n' "$step_run" > "$case/step.sh"
    command=(env -C "$case" bash -e "$case/step.sh")
  fi
  local began=${EPOCHREALTIME//[!0-9]/}
  env PATH="$root/bin:$PATH" BAZEL="$root/bin/bazel" CASE="$case" BEP_DIR="$case/bep" \
    RUNNER_TEMP="$case/tmp" TESTED_SHA=0000000000000000000000000000000000000000 CASE_JOB_AGE="${CASE_JOB_AGE:-60}" \
    GITHUB_EVENT_PATH="$case/event.json" GITHUB_STEP_SUMMARY="${CASE_SUMMARY:-$case/summary}" "$@" \
    "${command[@]}" > "$case/out" 2>&1 &
  step=$!
  if [ -n "${CASE_SIGNAL:-}" ]; then
    # A loaded machine can take many seconds to reach the marker, so the wait ends with the script.
    local marker=$case/${CASE_AFTER:-pid} waited=0
    while [ ! -s "$marker" ] && kill -0 "$step" 2>/dev/null && [ "$waited" -lt 1200 ]; do
      sleep 0.05
      waited=$((waited + 1))
    done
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
  took=$(((${EPOCHREALTIME//[!0-9]/} - began) / 1000))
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
check "no bazel command waits for the job's bazel, and testkeys is built as the job builds" \
  "$(is "$(cat "$root/works/flags" 2>/dev/null)" '')"
check "without the job's cache, testkeys keeps its records in a directory of the step" \
  "$(is "$(<"$root/works/store")" "$root/works/tmp/test-keys/store")"

later="The cache goes on uploading what this report wrote after the report ends, and an upload that fails then is not counted here."
CASE_CACHE=1 run with-cache
check "with the job's cache, testkeys keeps its records there, and the summary says which failures of its bucket are not counted" \
  "$(is "$code|$said|$(<"$root/with-cache/store")" "0|the table
The cache's bucket failed no read and no upload while this report ran. $later|http://127.0.0.1:9093")"

CASE_CACHE=1 run bucket-fails BUCKET_FAILS=1
check "the reads and uploads that the cache's bucket failed while the report ran are named, and none from before it" \
  "$(is "$code|$said" "0|the table
**The cache's bucket failed 2 reads and 1 uploads while this report ran** (Access Denied.). The cache answers such a read as a miss, so a test counted above as having no stored pass can have one, and a pass counted as written can be missing. $later")"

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
CASE_JOB_AGE=none run no-worker
check 'no runner worker above it: it says that it cannot tell the time left, and runs no bazel' \
  "$(is "$code|$said|$calls" "0|There is no table of the test keys of \`$target\`: this step runs under no GitHub Actions worker, so it cannot tell how much of the job's 100 minutes is left.|")"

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

# On a loaded machine each command can take a second to start, so the commands before a later one
# can use up a short time, and that command is then not started. A case that needs one command to
# use up the time makes it the first; a case that ends with a signal keeps the whole 90 seconds.
run hangs GREP_DEAF=1 TEST_KEYS_SECONDS=2
check 'a command that ignores SIGTERM is killed, and the reason is the time' \
  "$(is "$code|$said|$calls|$alive" "124|$no_table looking for the target's results in the build events did not end in the 2 seconds that this report may take. $report_alone||no")"

# expired <seconds>: whether the summary says that the report used up its time, at any command.
expired() {
  local limit=" $1 seconds that this report may take"
  [[ $said == "$no_table "*" did not end in the$limit. $report_alone" ||
    $said == "$no_table "*" was not started: the$limit were used up. $report_alone" ]] && echo true || echo false
}
# What the read of the build events used is not there for the commands after it: were the time
# each command's own, a cquery that hangs would end the report at 8 + 10 s.
run shared-time GREP_SECONDS=8 HANG=cquery TEST_KEYS_SECONDS=10
check "the time is the report's, not each command's: a command that hangs after a slow one ends the report at 10 s" \
  "$(is "$code|$(expired 10)|$alive|$((took < 15000))" "124|true|no|1")"

# Reading the build events is a command of the report like the others: it has the report's time,
# no command starts once that time is used up, and a signal while it reads ends the report.
run slow-scan GREP_SECONDS=4 TEST_KEYS_SECONDS=2
check 'a slow read of the build events is stopped when the time is used up, and no bazel runs after it' \
  "$(is "$code|$said|$calls|$alive" "124|$no_table looking for the target's results in the build events did not end in the 2 seconds that this report may take. $report_alone||no")"

run no-time TEST_KEYS_SECONDS=0
check 'with no time left no command starts, and the summary says so' \
  "$(is "$code|$said|$calls" "124|$no_table looking for the target's results in the build events was not started: the 0 seconds that this report may take were used up. $report_alone|")"

CASE_SUMMARY=/dev/full run no-summary FAIL=cquery CODE=23
check 'a summary it cannot write does not take the exit code away' "$(is "$code" 23)"

stopped='was stopped: the run was cancelled, or the step reached its limit.'
CASE_SIGNAL=TERM run term-while-bazel-runs HANG=compare
check 'SIGTERM while a command runs: 143, the reason, and nothing left running' \
  "$(is "$code|$said|$alive" "143|$no_table comparing the keys $stopped $report_alone|no")"

CASE_SIGNAL=INT run int-while-bazel-runs HANG=cquery
check 'SIGINT while a command runs: 130, the reason, and nothing left running' \
  "$(is "$code|$said|$alive" "130|$no_table asking Bazel what the test is built from $stopped $report_alone|no")"

CASE_SIGNAL=TERM CASE_AFTER=jq-started run term-while-reading-options JQ_SECONDS=60
check 'SIGTERM while it reads the options: 143 and the reason, not the status of the last command' \
  "$(is "$code|$said" "143|$no_table reading the options of the job's bazel test $stopped $report_alone")"

CASE_SIGNAL=INT CASE_AFTER=jq-started run int-while-reading-options JQ_SECONDS=60
check 'SIGINT while it reads the options: 130 and the reason' \
  "$(is "$code|$said" "130|$no_table reading the options of the job's bazel test $stopped $report_alone")"

CASE_SIGNAL=TERM run term-while-scanning GREP_SECONDS=60
check 'SIGTERM while it reads the build events: 143, the reason, and nothing left running' \
  "$(is "$code|$said|$alive" "143|$no_table looking for the target's results in the build events $stopped $report_alone|no")"

CASE_SIGNAL=KILL run kill-while-bazel-runs HANG=compare
check 'SIGKILL: 137, and the script cannot say anything' "$(is "$code|$said" '137| [and left its files]')"

# The runner signals the step's own shell and no other process.
CASE_STEP=1 run step-works
check "the step's run line gives the table" "$(is "$code|$said" '0|the table')"

CASE_STEP=1 CASE_SIGNAL=INT run step-int HANG=compare
check "SIGINT to the step's shell, as the runner sends it: 130, the reason, and nothing left running" \
  "$(is "$code|$said|$alive" "130|$no_table comparing the keys $stopped $report_alone|no")"

CASE_STEP=1 CASE_SIGNAL=TERM run step-term HANG=compare
check "SIGTERM to the step's shell: 143, the reason, and nothing left running" \
  "$(is "$code|$said|$alive" "143|$no_table comparing the keys $stopped $report_alone|no")"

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
