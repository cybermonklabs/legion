#!/usr/bin/env bash
# The one reading of whether a job's `failure` was its runner's loss, so the scripts that judge a
# run read it the same way: ci-ok.sh, which takes every job's result from `toJSON(needs)` and
# reads such a job as cancelled; ci-ok-report.sh, which posts no early failing ci-ok when that is
# all that decided a merge-group run; and ci-ok-replace.sh, which classes such a job as lost from
# outside its run (CL8) and cuts a job's log into steps with the cutter below (CL6c, CL9, CL9b).
#
# A lost runner. GitHub takes the machine away under a running job: a hosted runner reclaimed, a
# runner service stopped, a runner the service stops hearing from. GitHub reports such a job
# `failure`, the same result a test of the change failing gives it, so the result alone cannot
# tell a platform kill from a fault of the change. What GitHub records beside the result does, in
# one of three forms, each read off the job's record (its object in the jobs API: `status`,
# `conclusion` and `steps`), its failure annotations and, for two of them, its log.
#
# Form 1, a shutdown signal the step's shell heard (CL8). A TERM from outside the runner ends the
# running step's shell before the runner cancels the step, and the step's log ends with these two
# `##[error]` lines, which GitHub files as annotations on the job's check run:
#
#   The runner has received a shutdown signal. This can happen when the runner service is
#   stopped, or a manually started runner is canceled.
#   Process completed with exit code 143.
#
# 143 is 128 + SIGTERM, the status of a step whose shell a TERM from outside the runner ended,
# before the runner cancelled the step (a step the runner stops itself gets no exit status at
# all). The pair was read whole on
# example-org/deployment run 42466562410, job `services (legion)` 128687417206, on 2026-11-08
# (dispatch://INFRA-49/comment/4083a833-8bb4-4dba-9d61-8f20757ca82c). A job is form 1 when its
# failure annotations hold `has received a shutdown signal` and `exit code 143`, and every step
# of it that concluded `failure` is one the shutdown ended: in the job's log, cut into steps
# (runner_shutdown_log_segments), the segments tied to that step (runner_shutdown_step_segments)
# hold `Process completed with exit code 143.` and no `##[error]` line but form 1's two. The
# shutdown message may stand in that step's segment or after it. So a job whose step failed of
# itself before the shutdown ended a later one stays a failure: every job of ci.yaml runs its
# ci-ok-report step under `if: always()`, so a failed job keeps running after its fault, and the
# shutdown can end that later step. So does a job with a step that failed on an error naming no
# exit code, such as an action's own failure: no exit-code line closes a segment of that step,
# so none is tied to it.
#
# This reads the steps that failed, where the reading before it read every annotation's exit
# code and refused any but 143, and that reading's limit is closed. A step allowed to fail leaves
# `Process completed with exit code 1.` on a job that succeeds, and GitHub concludes that step
# `success`, not `failure`: the `tool-fallback` job (.github/workflows/ci-job-tool-fallback.yaml)
# drives tool installs against a corrupted payload or a held-down host with
# `continue-on-error: true`, and on run 43168566331 its job 131016374047 ended `success` carrying
# 50 failure annotations, 23 of them naming exit code 1, with none of its 106 steps concluded
# `failure`. The old reading took a shutdown after such a step for a fault of the change; this one
# reads it as the shutdown it is.
#
# Form 2, a shutdown the runner heard with no step's shell to end. The runner cancels the step
# itself, which gets no exit status. Job 143030674554 (run 46755306161, `dispatch-browser / shard
# (3)`) recorded it: conclusion `failure`, step "Initialize containers" `cancelled` and no step
# `failure`; one failure annotation, "The operation was canceled."; and a log whose last two error
# lines are the shutdown message and that cancel, with no exit-code line. A job is form 2 when it
# concluded `failure`, no step concluded `failure`, its only failure annotation is "The operation
# was canceled.", and its log holds an `##[error]` line that starts "The runner has received a
# shutdown signal". A log GitHub answers 404 for holds no such line.
#
# Form 3, a runner the service stopped hearing from. Such a runner never finalises the job's log,
# so the logs route answers 404 (docs/testing.md, "A CI job that failed with no log at all"), and
# the service writes one annotation itself. Job 140956701409 (run 46137393215, `daemon-go /
# daemon-go-race (leg 4)`) recorded it. A job is form 3 when it concluded `failure`, no listed
# step concluded `failure`, and its only failure annotation starts "The hosted runner lost
# communication with the server.". A step can be left `in_progress` with no conclusion, or no
# steps can be listed at all, as job 140956701409's record showed on 2026-12-05.
# Form 3 reads no log, so its 404 refuses nothing.
#
# A failure none of the three forms reads stays a failure, and so does a job whose record,
# annotations or log GitHub refused at every attempt gh-read.sh made: nothing this script cannot
# read is evidence that the platform killed anything, and a verdict that passed on a read it could
# not make would let a real failure through.
#
# The cutter. A job's log is cut into the segments of the steps that ended on their exit status,
# by the order of its lines: each `run:` step's output starts with a line `##[group]Run <command>`,
# and a step that fails on its exit status ends with `##[error]Process completed with exit code
# <n>.`. So each exit-code line closes one segment, whose lines run from the last `##[group]Run `
# line before it, but from no line at or before the previous segment's exit-code line, since
# nothing of a step comes after the line that ended it. Job 145045733165 shows the sequence: its
# step 3 starts at its `##[group]Run` line, writes its `::error::` line as `##[error]…`, ends with
# the exit-code line, and step 4's `##[group]Run` line follows 12 ms later, in the one second that
# steps 2, 3 and 4 share. A segment is tied to a step of the job's record by the time of its
# exit-code line: at or after the step's `started_at`, and before one second after its
# `completed_at`, since GitHub gives a step's times in whole seconds and a log line's to 100 ns.
#
# What it reads, and from where. Every read goes through gh-read.sh's ladder, which this file
# sources, so one refusal decides nothing:
#   GET repos/{repo}/actions/runs/{GITHUB_RUN_ID}/jobs?filter=latest&per_page=30, every page
#     the job objects of the run's latest attempt, steps included, where the caller names no jobs
#     file (RUNNER_SHUTDOWN_JOBS). `actions: read`, which the ci-ok job and every job that calls
#     the ci-ok-report action declare. 30 to a page, as ci-ok-report.sh reads the same route: at
#     100 to a page GitHub answered HTTP 502 for a run of 122 jobs.
#   GET repos/{repo}/check-runs/{job id}/annotations?per_page=100, every page
#     the annotations of the job's own check run, whose id is the job's (a job's `check_run_url`
#     ends in its own id), of which it keeps the `message` of each of level `failure`.
#     `checks: read`, which the `checks: write` of those same jobs carries.
#   GET repos/{repo}/actions/jobs/{job id}/logs, with --allow-escape-sequences
#     the job's log, read for forms 1 and 2 alone. `actions: read`. GitHub answers 404 for a log
#     it does not hold, which is an answer and no refusal: it is told apart from one and taken at
#     once, with no attempt after it.
#
# Sourced, never run: `source "$(dirname "${BASH_SOURCE[0]}")/runner-shutdown.sh"`.
#
# Its inputs, from the caller's environment:
#   GH_TOKEN               the job's github.token, with `actions: read` and `checks: read`.
#   GITHUB_REPOSITORY      as Actions sets it: the repository read.
#   GITHUB_RUN_ID          as Actions sets it: the run whose jobs runner_shutdown_kills reads,
#                          where RUNNER_SHUTDOWN_JOBS names no file.
#   RUNNER_SHUTDOWN_JOBS   optional: a file holding one JSON array of the run's job objects, steps
#                          included (the jobs route's `.jobs[]` of every page), which
#                          runner_shutdown_kills reads in place of the route.
#   RUNNER_SHUTDOWN_CACHE  optional: a directory in which each job's annotations and log are kept
#                          as first read (`<job id>.annotations.json`, and `<job id>.log` or, for
#                          a 404, `<job id>.log.404`), so a caller that asks several questions of
#                          one job reads each once. The annotations of a job that has not ended
#                          can still grow, so a cache that outlives one call is for ended jobs.
#                          Unset, each function below keeps them for its own call alone.
#   GH_RETRY_SECONDS       optional: gh-read.sh's knob, the tests' way to retry without waiting.
#
# The functions. Each prints its warnings on stderr, where the job log holds them as gh-read.sh's
# own attempts are held, so a caller may read its stdout. Each returns 1, having warned, when
# GitHub refused a read it needed at every attempt gh-read.sh made, its environment above is
# incomplete, or it could not keep a read in the cache.
#
# runner_shutdown_kills <job>...: prints those of the named jobs of ci.yaml whose failure was a
#   lost runner, one per line, and returns 0. A named job is every job of the run named <job> or
#   starting with `<job> / `, as a called workflow's jobs reach ci-ok under their caller's name,
#   and it is printed when at least one of them failed and every one that failed reads as one of
#   the three forms. A job failed when it completed with conclusion `failure`, or when it has not
#   completed and carries a failure annotation: ci-ok-report.sh asks about the job it runs in,
#   which the jobs route shows `in_progress` while that step runs, and form 1, whose facts need no
#   conclusion, is read off it there.
# runner_shutdown_form <job>: given one job object of the jobs route (its `id`, `status`,
#   `conclusion` and `steps`), prints `1`, `2` or `3` when its failure was its runner's loss in
#   that form and nothing when it was not, and returns 0. A job that completed with a conclusion
#   other than `failure` did not fail, and is answered with nothing and no read.
# runner_shutdown_annotations <job id>: prints one JSON array of the messages of the job's failure
#   annotations, in GitHub's order, and returns 0.
# runner_shutdown_log <job id>: prints the job's log and returns 0, or prints nothing and returns 2
#   when GitHub answered 404, holding no log of the job.
# runner_shutdown_log_segments [<log file>]: reads a log (the file, else stdin) and prints one JSON
#   object a line for each segment, in the log's order, and returns 0:
#     {"first": <line>, "last": <line>, "code": <n>, "time": "<time>",
#      "errors": [{"line": <line>, "time": "<time>", "text": "<text>"}, ...]}
#   `first` is the segment's first line and `last` its exit-code line, counted from 1, `code` that
#   line's exit code and `time` its time; `errors` are the segment's `##[error]` lines, the
#   exit-code line last, each with its text after `##[error]`. A time is the line's own, as the
#   runner wrote it (`2026-12-04T12:45:15.3898111Z`), or null for a line that carries none.
# runner_shutdown_step_segments <step>: given one step object of a job's record (its `started_at`
#   and `completed_at`), reads segments on stdin as runner_shutdown_log_segments prints them and
#   prints those tied to the step, as they came, and returns 0. A step with no time has none.

# shellcheck source=.github/scripts/gh-read.sh
source "$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)/gh-read.sh"

# The jq definitions the cutter and the tie are made of, put in front of each program that uses
# them: a log line's time and text, a time in whole seconds, and whether a segment is tied to a
# step.
_runner_shutdown_jq='
def runner_shutdown_line:
  ltrimstr("\ufeff") | rtrimstr("\r")
  | (capture("^(?<time>[0-9]{4}-[0-9]{2}-[0-9]{2}T[0-9]{2}:[0-9]{2}:[0-9]{2}(\\.[0-9]+)?Z) (?<text>.*)$")
     // {time: null, text: .});
def runner_shutdown_seconds: sub("\\.[0-9]+Z$"; "Z") | fromdateiso8601;
def runner_shutdown_tied($step):
  $step.started_at != null and $step.completed_at != null and .time != null
  and (.time | runner_shutdown_seconds) >= ($step.started_at | fromdateiso8601)
  and (.time | runner_shutdown_seconds) <= ($step.completed_at | fromdateiso8601);
'

# _runner_shutdown_need <variable>...: returns 1, having warned, when one of them is empty.
_runner_shutdown_need() {
  local input
  for input in "$@"; do
    if [ -z "${!input:-}" ]; then
      echo "::warning::runner-shutdown.sh needs $input in its environment to tell a lost runner from a failure of the change; every failure stands as a failure" >&2
      return 1
    fi
  done
  return 0
}

# _runner_shutdown_cached <function> <argument>...: runs the function with RUNNER_SHUTDOWN_CACHE
# set, to a directory of this call's own that it removes after when the caller set none, and
# returns the function's status.
_runner_shutdown_cached() {
  local status=0
  if [ -n "${RUNNER_SHUTDOWN_CACHE:-}" ]; then
    "$@" || status=$?
    return "$status"
  fi
  local RUNNER_SHUTDOWN_CACHE
  RUNNER_SHUTDOWN_CACHE=$(mktemp -d) || return 1
  "$@" || status=$?
  rm -rf "$RUNNER_SHUTDOWN_CACHE"
  return "$status"
}

runner_shutdown_kills() {
  [ "$#" -gt 0 ] || return 0
  _runner_shutdown_cached _runner_shutdown_kills "$@"
}

runner_shutdown_form() {
  _runner_shutdown_cached _runner_shutdown_form "$@"
}

runner_shutdown_annotations() {
  _runner_shutdown_cached _runner_shutdown_annotations "$@"
}

runner_shutdown_log() {
  _runner_shutdown_cached _runner_shutdown_log "$@"
}

runner_shutdown_log_segments() {
  # A segment's `first` is where it starts: the last `##[group]Run ` line since the previous
  # segment's exit-code line, else the line after that one (line 1 for the first segment).
  jq -R -n -c "$_runner_shutdown_jq"'
    foreach (inputs | runner_shutdown_line) as $line (
      {n: 0, first: 1, errors: [], out: null};
      .n += 1
      | .out = null
      | if ($line.text | startswith("##[group]Run ")) then
          .first = .n | .errors = []
        elif ($line.text | startswith("##[error]")) then
          .errors += [{line: .n, time: $line.time, text: ($line.text | ltrimstr("##[error]"))}]
          | (($line.text | capture("^##\\[error\\]Process completed with exit code (?<code>[0-9]+)\\.$")) // null) as $exit
          | if $exit != null then
              .out = {first: .first, last: .n, code: ($exit.code | tonumber), time: $line.time, errors: .errors}
              | .first = .n + 1
              | .errors = []
            else . end
        else . end;
      .out // empty)' "$@"
}

runner_shutdown_step_segments() {
  jq -c --argjson step "$1" "$_runner_shutdown_jq"'select(runner_shutdown_tied($step))'
}

# _runner_shutdown_annotations <job id>: runner_shutdown_annotations, the cache set.
_runner_shutdown_annotations() {
  local id=$1 file=$RUNNER_SHUTDOWN_CACHE/$1.annotations.json answer
  if [ ! -e "$file" ]; then
    _runner_shutdown_need GH_TOKEN GITHUB_REPOSITORY || return 1
    if ! answer=$(gh_read gh api --paginate \
      "repos/$GITHUB_REPOSITORY/check-runs/$id/annotations?per_page=100" --jq '.[]'); then
      echo "::warning::GitHub refused the annotations of job $id at every attempt gh-read.sh made, so its failure cannot be read as a lost runner; it stands as a failure" >&2
      return 1
    fi
    if ! { mkdir -p "$RUNNER_SHUTDOWN_CACHE" &&
      jq -c -s '[.[] | select(.annotation_level == "failure") | .message]' <<<"$answer" > "$file.part" &&
      mv "$file.part" "$file"; }; then
      echo "::warning::runner-shutdown.sh could not keep the annotations of job $id in $RUNNER_SHUTDOWN_CACHE, so its failure cannot be read as a lost runner; it stands as a failure" >&2
      return 1
    fi
  fi
  cat "$file"
}

# _runner_shutdown_log_read <job id> <file>: one read of the job's log into the file, for
# gh_read's ladder to repeat. GitHub's 404 is its answer that it holds no log, and no refusal: the
# read prints `404` and succeeds, so the ladder takes it at once.
_runner_shutdown_log_read() {
  local status=0
  gh api --allow-escape-sequences "repos/$GITHUB_REPOSITORY/actions/jobs/$1/logs" \
    > "$2" 2> "$2.err" || status=$?
  cat "$2.err" >&2
  if [ "$status" -ne 0 ] && grep -q 'HTTP 404' "$2.err"; then
    echo 404
    return 0
  fi
  return "$status"
}

# _runner_shutdown_log_file <job id>: prints the path of the job's log in the cache, read once, and
# returns 0; returns 2 when GitHub answered 404.
_runner_shutdown_log_file() {
  local id=$1 file=$RUNNER_SHUTDOWN_CACHE/$1.log answer
  if [ ! -e "$file" ] && [ ! -e "$file.404" ]; then
    _runner_shutdown_need GH_TOKEN GITHUB_REPOSITORY || return 1
    if ! mkdir -p "$RUNNER_SHUTDOWN_CACHE"; then
      echo "::warning::runner-shutdown.sh could not keep the log of job $id in $RUNNER_SHUTDOWN_CACHE, so its failure cannot be read as a lost runner; it stands as a failure" >&2
      return 1
    fi
    if ! answer=$(gh_read _runner_shutdown_log_read "$id" "$file.part"); then
      rm -f "$file.part" "$file.part.err"
      echo "::warning::GitHub refused the log of job $id at every attempt gh-read.sh made, so its failure cannot be read as a lost runner; it stands as a failure" >&2
      return 1
    fi
    rm -f "$file.part.err"
    if [ "$answer" = 404 ]; then
      rm -f "$file.part"
      : > "$file.404"
    else
      mv "$file.part" "$file"
    fi
  fi
  if [ -e "$file.404" ]; then
    return 2
  fi
  printf '%s\n' "$file"
}

# _runner_shutdown_log <job id>: runner_shutdown_log, the cache set.
_runner_shutdown_log() {
  local file status=0
  file=$(_runner_shutdown_log_file "$1") || status=$?
  [ "$status" -eq 0 ] || return "$status"
  cat "$file"
}

# _runner_shutdown_form <job>: runner_shutdown_form, the cache set.
_runner_shutdown_form() {
  local job=$1 facts id open_form status=0 log segments
  if ! facts=$(jq -c '{
      id: .id,
      failure: (.status == "completed" and .conclusion == "failure"),
      open: (.status != "completed"),
      failed_steps: ([(.steps // [])[] | select(.conclusion == "failure")] | length)
    }' <<<"$job" 2> /dev/null) || [ "$(jq -r '.id | type' <<<"$facts")" != number ]; then
    echo "::warning::runner-shutdown.sh was given no job object of the jobs route, so it reads no lost runner off it" >&2
    return 1
  fi
  id=$(jq -r .id <<<"$facts")
  if [ "$(jq -r '.failure or .open' <<<"$facts")" != true ]; then
    return 0
  fi
  _runner_shutdown_annotations "$id" > /dev/null || return 1
  # Form 3 is decided by the record and annotations alone; forms 1 and 2 need the log.
  open_form=$(jq -r --slurpfile annotations "$RUNNER_SHUTDOWN_CACHE/$id.annotations.json" '
    $annotations[0] as $a
    | if .failure and .failed_steps == 0 and ($a | length) == 1
        and ($a[0] | startswith("The hosted runner lost communication with the server.")) then "3"
      elif .failure and .failed_steps == 0 and $a == ["The operation was canceled."] then "2 log"
      elif any($a[]; contains("has received a shutdown signal")) and any($a[]; contains("exit code 143")) then
        "1 log"
      else "" end' <<<"$facts")
  case $open_form in
    "" | 3)
      [ -z "$open_form" ] || echo "$open_form"
      return 0
      ;;
  esac
  log=$(_runner_shutdown_log_file "$id") || status=$?
  case $status in
    0) ;;
    # GitHub holds no log of the job: no shutdown line, and no step the shutdown ended.
    2) return 0 ;;
    *) return 1 ;;
  esac
  if [ "$open_form" = "2 log" ]; then
    if [ "$(jq -R -n "$_runner_shutdown_jq"'
      any(inputs | runner_shutdown_line | .text; startswith("##[error]The runner has received a shutdown signal"))' \
      "$log")" = true ]; then
      echo 2
    fi
    return 0
  fi
  segments=$RUNNER_SHUTDOWN_CACHE/$id.segments
  if ! runner_shutdown_log_segments "$log" > "$segments"; then
    echo "::warning::runner-shutdown.sh could not cut the log of job $id into steps, so its failure cannot be read as a lost runner; it stands as a failure" >&2
    return 1
  fi
  # Every step that failed: the error lines of the segments tied to it are form 1's two, the
  # exit-code line of 143 among them.
  if jq -e --slurpfile segments "$segments" "$_runner_shutdown_jq"'
    all((.steps // [])[] | select(.conclusion == "failure"); . as $step
      | [$segments[] | select(runner_shutdown_tied($step)) | .errors[].text] as $errors
      | any($errors[]; . == "Process completed with exit code 143.")
        and all($errors[]; . == "Process completed with exit code 143."
          or . == "The runner has received a shutdown signal. This can happen when the runner service is stopped, or a manually started runner is canceled."))' <<<"$job" > /dev/null; then
    echo 1
  fi
  return 0
}

# _runner_shutdown_jobs: prints the run's jobs, one JSON array, from RUNNER_SHUTDOWN_JOBS or else
# the jobs route.
_runner_shutdown_jobs() {
  local answer
  if [ -n "${RUNNER_SHUTDOWN_JOBS:-}" ]; then
    if ! jq -c 'if type == "array" then . else error("no array") end' "$RUNNER_SHUTDOWN_JOBS" 2> /dev/null; then
      echo "::warning::RUNNER_SHUTDOWN_JOBS names $RUNNER_SHUTDOWN_JOBS, which holds no JSON array of this run's jobs, so no failure of this run can be read as a lost runner; every failure stands as a failure" >&2
      return 1
    fi
    return 0
  fi
  _runner_shutdown_need GH_TOKEN GITHUB_REPOSITORY GITHUB_RUN_ID || return 1
  if ! answer=$(gh_read gh api --paginate \
    "repos/$GITHUB_REPOSITORY/actions/runs/$GITHUB_RUN_ID/jobs?filter=latest&per_page=30" --jq '.jobs[]'); then
    echo "::warning::GitHub refused the jobs of run $GITHUB_RUN_ID at every attempt gh-read.sh made, so no failure of this run can be read as a lost runner; every failure stands as a failure" >&2
    return 1
  fi
  jq -c -s . <<<"$answer"
}

# _runner_shutdown_kills <job>...: runner_shutdown_kills, the cache set.
_runner_shutdown_kills() {
  local jobs job listed object state annotations failed lost form
  local kills=()
  jobs=$(_runner_shutdown_jobs) || return 1
  for job in "$@"; do
    listed=$(jq -c --arg job "$job" '.[] | select(.name == $job or (.name | startswith($job + " / ")))' <<<"$jobs")
    failed=0
    lost=true
    while IFS= read -r object; do
      [ -n "$object" ] || continue
      state=$(jq -r 'if .status != "completed" then "open" elif .conclusion == "failure" then "failed" else "ended" end' <<<"$object")
      case $state in
        ended) continue ;;
        open)
          # A job still running failed only when it carries a failure annotation.
          annotations=$(_runner_shutdown_annotations "$(jq -r .id <<<"$object")") || return 1
          [ "$annotations" != '[]' ] || continue
          ;;
      esac
      failed=$((failed + 1))
      form=$(_runner_shutdown_form "$object") || return 1
      if [ -z "$form" ]; then
        lost=false
        break
      fi
    done <<<"$listed"
    if [ "$failed" -gt 0 ] && [ "$lost" = true ]; then
      kills+=("$job")
    fi
  done
  if [ "${#kills[@]}" -gt 0 ]; then
    printf '%s\n' "${kills[@]}"
  fi
  return 0
}
