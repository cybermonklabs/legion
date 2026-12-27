#!/usr/bin/env bash
# Writes to the job summary which tests of one target have the key of a run that passed.
# It reports only: it skips no test, and its step in ci.yaml and main-cache.yaml cannot fail the job.
# Run it after the tests, in the checkout and on the machine that ran them, with BEP_DIR and
# TESTED_SHA set as the job sets them.
# usage: report-test-keys.sh //<package>:<go test target>
set -euo pipefail

target=${1:?usage: report-test-keys.sh //<package>:<go test target>}
# The step's timeout-minutes is the backstop: the runner then writes no reason to the summary.
seconds=${TEST_KEYS_SECONDS:-90}
# The job's own timeout-minutes, and what the steps after this one need of it.
job_minutes=100
reserve_minutes=10
# Far more than the report writes. The runner itself dies when its disk is full, and the job with it.
disk_gb=2
bazel=${BAZEL:-bazel}
out="$RUNNER_TEMP/test-keys"
child=
doing='starting'

say() {
  printf '%s\n' "$1" | tee -a "$GITHUB_STEP_SUMMARY" || true
}

finish() {
  local status=$? how
  trap - EXIT INT TERM
  # A command left behind would go on writing to the cache that the end of the job waits for.
  [[ -z $child ]] || kill -TERM "$child" 2>/dev/null || true
  # Where these files have filled the disk, the reason below needs their room.
  rm -rf -- "$out" || true
  case $status in
    0) exit 0 ;;
    124) how="did not end in the $seconds seconds that this report may take" ;;
    130 | 143) how='was stopped: the run was cancelled, or the step reached its limit' ;;
    *) how="failed with exit code $status, and the log of this step says why" ;;
  esac
  say "**There is no table of the test keys of \`$target\`:** $doing $how. It is a report alone, so no test and no result of this job depends on it."
  exit "$status"
}
trap finish EXIT
trap 'exit 130' INT
trap 'exit 143' TERM

# Each command runs in the background, since bash runs no trap while a foreground one runs.
step() {
  doing=$1
  shift
  local from=$SECONDS left=$((seconds - SECONDS))
  timeout --kill-after=5 "$((left > 0 ? left : 1))" "$@" &
  child=$!
  wait "$child" || {
    local status=$?
    # timeout answers 137 where it had to kill the command, and that is the time as well.
    ((status != 137 || SECONDS - from < left)) || status=124
    return "$status"
  }
  child=
  printf '%s: %d s\n' "$doing" "$((SECONDS - from))" >&2
}

if ! grep -qE "\"id\":\{\"testResult\":\{\"label\":\"$target(_shard_[0-9]+)?\"" "$BEP_DIR/bep.json" 2>/dev/null; then
  say "\`$target\` did not run in this job, so there is no table of its test keys."
  exit 0
fi
job_seconds=$(($(date +%s) - $(stat -c %Y -- "$GITHUB_EVENT_PATH")))
if ((job_seconds > (job_minutes - reserve_minutes) * 60)); then
  say "There is no table of the test keys of \`$target\`: this job has less than $reserve_minutes of its $job_minutes minutes left."
  exit 0
fi
free_kb=$(df --output=avail "$RUNNER_TEMP" | tail -n 1)
if ((free_kb < disk_gb * 1024 * 1024)); then
  say "There is no table of the test keys of \`$target\`: this runner has less than $disk_gb GB of its disk left."
  exit 0
fi

mkdir -p "$out"
doing="reading the options of the job's bazel test"
# The queries must describe the build that the test ran in, so they take its options.
jq -r 'select(.optionsParsed) | .optionsParsed.explicitCmdLine[]
  | select(test("^--(target_pattern_file|build_event_json_file|execution_log_compact_file)=") | not)' \
  "$BEP_DIR/bep.json" > "$out/options"
mapfile -t options < "$out/options"

step 'asking Bazel what the test is built from' \
  "$bazel" --noblock_for_lock cquery "${options[@]}" --transitions=lite --notool_deps --noimplicit_deps \
  --noproto:default_values --noproto:locations --noproto:rule_inputs_and_outputs --output=jsonproto \
  "kind(rule, deps($target))" > "$out/cquery.json"
step 'asking Bazel which files the test gets' \
  "$bazel" --noblock_for_lock cquery "${options[@]}" --output=starlark \
  --starlark:file=tools/testkeys/runfiles.bzl "$target" > "$out/runfiles.txt"
step 'asking Bazel for the names of its repositories' \
  "$bazel" --noblock_for_lock mod dump_repo_mapping "" > "$out/repos.json"
step 'building testkeys' \
  "$bazel" --noblock_for_lock run --config=ci --script_path="$out/testkeys" //tools/testkeys

store="$out/store"
if [[ -f "$RUNNER_TEMP/bazel-remote.pid" ]]; then
  store=http://127.0.0.1:9093
fi
step 'comparing the keys' \
  "$out/testkeys" ci -target "$target" -bep "$BEP_DIR/bep.json" -reports "$BEP_DIR" -bazel-cquery "$out/cquery.json" \
  -bazel-runfiles "$out/runfiles.txt" -bazel-repos "$out/repos.json" -commit "$TESTED_SHA" -store "$store"
