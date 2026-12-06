#!/usr/bin/env bash
# Whether a first step that continues on error was cut by its own timeout-minutes, read from the
# runner's own record of this job. The step that runs this writes cut=true to $GITHUB_OUTPUT only
# then, and the second read of the same source runs on that output alone, so it never follows an
# answer that a second read of the same source cannot change. Why the runner's record, and why
# not GitHub's annotations: .github/ci-notes/dispatch-browser.md#why-a-second-read-runs-only-after-its-limit-cut-the-first-read
#
#   .github/scripts/first-try-cut.sh <the first step's display name> <its timeout-minutes>
#
# When the runner's limit cuts a step, the runner's trace of the job holds the step's timeout as
# a JSON string: the words The action, the step's display name in single quotes, has timed out
# after, its timeout-minutes, and minutes with a full stop. This writes cut=true only when the
# trace holds that whole string for the step and the limit it is given. It builds the string
# here, from its two arguments, because the trace also holds every step's own text, this step's
# among them, so no step text holds such a string whole. Any other way the first step ended
# (a timeout of another step, or of another limit, or no timeout at all) was an answer: it says
# so and exits 1, which fails the job, and the second read does not run.
#
# In actions/runner v2.338.2 the string reaches the trace in the step's telemetry, a JSON the
# runner logs when the step ends, whose error messages are the first three errors or warnings the
# step raised, in order (src/Runner.Worker/ExecutionContext.cs, PublishStepTelemetry, which stops
# at _maxIssueCountInTelemetry). A first step that raised three errors or warnings before its
# limit cut it can leave the timeout out of the trace; this then finds no cut and exits 1: the
# job fails, and the second read does not run.
#
# The trace is <runner directory>/_diag/Worker_*.log, which the runner keeps until the job ends,
# the newest by modification time where more than one matches. The runner directory is that of
# the running Runner.Worker process (/proc/<pid>/exe is <runner directory>/bin/Runner.Worker),
# never a version written here. A job in a container sees none of the runner's processes, so
# where no Runner.Worker is found the trace is the newest of
# /home/runner/actions-runner/cached/*/_diag/Worker_*.log, the runner's home, which each such
# job mounts read-only at the same path. Where neither gives a trace, or more than one
# Runner.Worker runs, it names what it could not read, writes no cut and exits 1.
#
# FIRST_TRY_CUT_PROC (/proc) and FIRST_TRY_CUT_RUNNER_HOME (/home/runner/actions-runner) are read
# for .github/scripts/setup-fetch.test.sh, which runs this against a stand-in runner; no workflow
# sets them.
#
# Run from anywhere: .github/scripts/first-try-cut.sh <display name> <minutes>
# CI runs it in .github/workflows/dispatch-browser.yaml after each first read that a second read
# follows; its tests (setup-fetch.test.sh) run in ci.yaml's test job.
set -euo pipefail

if [ "$#" -ne 2 ] || ! [[ $2 =~ ^[1-9][0-9]*$ ]]; then
  echo "::error::first-try-cut.sh takes the first step's display name and its timeout-minutes," \
    "a whole number of minutes, and was given $# argument(s): $(printf '%q ' "$@")"
  exit 1
fi
name=$1
minutes=$2
proc=${FIRST_TRY_CUT_PROC:-/proc}
home=${FIRST_TRY_CUT_RUNNER_HOME:-/home/runner/actions-runner}
output=${GITHUB_OUTPUT:?GITHUB_OUTPUT must name the output file of the step}

# newest <file>...: the most recently modified of the files given that exist, or nothing.
newest() {
  local file found=''
  for file in "$@"; do
    [ -f "$file" ] || continue
    if [ -z "$found" ] || [ "$file" -nt "$found" ]; then
      found=$file
    fi
  done
  printf '%s' "$found"
}

# The runner directory of each running Runner.Worker this step can see.
declare -A seen=()
runners=()
for exe in "$proc"/[0-9]*/exe; do
  target=$(readlink -- "$exe" 2>/dev/null) || continue
  [[ $target == */bin/Runner.Worker ]] || continue
  dir=${target%/bin/Runner.Worker}
  [ -n "${seen[$dir]:-}" ] && continue
  seen[$dir]=1
  runners+=("$dir")
done

case ${#runners[@]} in
  0)
    trace=$(newest "$home"/cached/*/_diag/Worker_*.log)
    looked="no Runner.Worker process runs in $proc, and $home/cached/*/_diag/Worker_*.log matches no file"
    ;;
  1)
    trace=$(newest "${runners[0]}"/_diag/Worker_*.log)
    looked="${runners[0]}/_diag/Worker_*.log, the trace of the Runner.Worker of ${runners[0]}, matches no file"
    ;;
  *)
    echo "::error::first-try-cut.sh reads the trace of this job's one Runner.Worker, and" \
      "${#runners[@]} run, from ${runners[*]}, so it cannot tell which trace is this job's." \
      "Whether '$name' was cut at its $minutes-minute limit is not known: no cut, and the second read does not run."
    exit 1
    ;;
esac
if [ -z "$trace" ]; then
  echo "::error::first-try-cut.sh read no trace of this job: $looked." \
    "Whether '$name' was cut at its $minutes-minute limit is not known: no cut, and the second read does not run."
  exit 1
fi

sentence="The action '$name' has timed out after $minutes minutes."
# As the trace writes it, a JSON string: each backslash and double quote escaped, in quotes.
json=${sentence//\\/\\\\}
json="\"${json//\"/\\\"}\""
if grep -qF -- "$json" "$trace"; then
  echo "cut=true" >> "$output"
  echo "The runner's trace $trace says its $minutes-minute limit cut '$name', so the second read runs."
  exit 0
fi
echo "::error::'$name' ended on an answer that a second read of the same source cannot change:" \
  "the runner's trace $trace holds no line saying its $minutes-minute limit cut it." \
  "No cut, and the second read does not run."
exit 1
