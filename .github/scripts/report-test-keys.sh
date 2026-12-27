#!/usr/bin/env bash
# Writes to the job summary which tests of one target have the key of a run that passed.
# It reports only: it skips no test, and its step in ci.yaml and main-cache.yaml cannot fail the job.
# Run it after the tests, in the checkout and on the machine that ran them, with BEP_DIR and
# TESTED_SHA set as the job sets them. The step runs it with exec: the runner signals the step's
# own process alone, and a shell that waits for this script would end and leave it running.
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
# The job's age is that of the runner's worker for the job, the process that the step runs under:
# GitHub's runner starts one Runner.Worker for each job, before its first step (actions/runner
# src/Runner.Listener/JobDispatcher.cs), as gh-read.sh reads it too. The event file does not tell
# it: the runner writes that file again for each step.
job_age() {
  local pid=$$ name parent age
  while ((pid > 1)) && read -r name parent age < <(ps -o comm=,ppid=,etimes= -p "$pid"); do
    if [[ $name == Runner.Worker ]]; then
      printf '%s\n' "$age"
      return 0
    fi
    pid=$parent
  done
  return 1
}
if ! job_seconds=$(job_age); then
  say "There is no table of the test keys of \`$target\`: this step runs under no GitHub Actions worker, so it cannot tell how much of the job's $job_minutes minutes is left."
  exit 0
fi
echo "this job has run for $job_seconds s" >&2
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
cache_log="$RUNNER_TEMP/bazel-remote.log"
log_from=$(stat -c %s -- "$cache_log" 2>/dev/null || echo 0)
doing="reading the options of the job's bazel test"
# The queries must describe the build that the test ran in, so they take its options. A line that
# Bazel cut off as it ended is passed over, as testkeys passes it over.
jq -R -r 'fromjson? | select(.optionsParsed) | .optionsParsed.explicitCmdLine[]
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

# bazel-remote answers a read that its bucket failed as a miss (server/http.go), so the table
# counts such a test under "no stored pass", and an upload that failed as a pass written. Its own
# log tells them apart.
if [[ -f $cache_log ]]; then
  read -r reads uploads example < <(tail -c "+$((log_from + 1))" -- "$cache_log" | awk '
    (at = index($0, " S3 ")) {
      n = split(substr($0, at + 4), f, " ")
      if (f[1] != "DOWNLOAD" && f[1] != "UPLOAD") next
      status = f[4]
      for (i = 5; i <= n; i++) status = status " " f[i]
      if (status == "OK" || status == "NOT FOUND") next
      failed[f[1]]++
      if (example == "") example = status
    }
    END { print failed["DOWNLOAD"] + 0, failed["UPLOAD"] + 0, example }')
  if ((reads + uploads > 0)); then
    say "**The cache's bucket failed $reads reads and $uploads uploads while this report ran** ($example). The cache answers such a read as a miss, so a test counted above as having no stored pass can have one, and a pass counted as written can be missing."
  fi
fi
