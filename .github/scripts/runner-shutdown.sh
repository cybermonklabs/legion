#!/usr/bin/env bash
# The one reading of whether a job's `failure` was its runner's loss, so the scripts that judge a
# run read it the same way: ci-ok.sh, which takes every job's result from `toJSON(needs)` and
# reads such a job as cancelled; ci-ok-report.sh, which posts no early failing ci-ok when that is
# all that decided a merge-group run; and ci-ok-replace.sh, which classes such a job as lost from
# outside its run (CL8), cuts a job's log into steps with the cutter below (CL6c, CL9, CL9b) and
# reads a log's failure markers with the test below (CL6c).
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
# of it that concluded `failure` is one the shutdown ended. That is read off the job's log, each
# `##[error]` line by its own time and not by the segment the cutter below puts it in: the error
# lines in the step's seconds (tied to it as a segment is, below) are form 1's two and no other,
# and one of them is `Process completed with exit code 143.` that no other step that could have
# written it holds in its seconds: no other step that failed, and no step after it that ran (any
# conclusion but `skipped`), where a step after it that ran with no time of its start or end
# counts as holding it. No `##[group]Run …` line, which the runner writes at the start of every
# action and script step and of each nested part of a composite step, follows that line inside
# the step's seconds. And between that line and a shutdown message, in either order, stands no
# line that starts a step: such a `##[group]Run …` line, or `Post job cleanup.`, which the runner
# writes at the start of every action's post step (actions/runner v2.338.2,
# src/Runner.Worker/Handlers/Handler.cs, PrintActionDetails, and ScriptHandler.cs). A line with
# no time counts as in the seconds of every step. So a job whose step failed of itself before the
# shutdown ended a later one stays a failure: every job of ci.yaml runs its ci-ok-report step
# under `if: always()`, so a failed job keeps running after its fault, and the shutdown can end
# that later step. So does a job with a step that failed on an error naming no exit code, such as
# an action's own failure, whose line no exit-code line closes and the cutter keeps in no
# segment, inside a composite step too. And so does a job whose one exit-143 line lies in the
# seconds of two steps that failed, or of the failed step and a step after it that ran: the
# shutdown ended one step's shell, and nothing says which. And so does a job where a step or part
# started after the exit-143 line within the failed step's seconds, whether the shutdown message
# stands before that start or after it: the exit may be an earlier step's own, and a step that
# failed after the signal, with no line of its own, is not shown to have failed of the signal.
# `Post job cleanup.` is no such start: post steps start in the last second of the step before
# them, as on job 131016374047, whose post steps started in the second its step 99 ended.
#
# Of the steps after it, the post steps without a shell `run:` and "Complete job" cannot have
# written the line through actions/runner v2.338.2's ScriptHandler.cs. Their numbers distinguish
# them in that runner implementation: it numbers every normal step 1 to N as it sets
# the job up, each post step from 2N down (src/Runner.Worker/ExecutionContext.cs,
# CreatePostChild), and "Complete job" 2N+1. So where the numbers are unique and run 1 to N, then
# exactly 2N-P+1 to 2N for P post steps, then 2N+1 for "Complete job", the post steps named
# `Post <action>` (an action's post, not a shell `run:`), "Stop containers" or "Create custom
# image", and "Complete job", count as steps that could not have written it through ScriptHandler.
# When the numbers prove less, every later step that ran counts. "Complete runner", the
# job-completed hook, always counts: it runs a shell script (src/Runner.Worker/JobHookProvider.cs).
#
# Whole seconds are all GitHub gives of a step's times, and the steps of one second share them, so
# a line in a failed step's first or last second can be another step's. This reading counts it
# against the failed step, and the cost is known: a step allowed to fail whose exit-code line
# falls in the first second of the step the shutdown then ended leaves the job a failure. One
# composite step whose nested part failed before the shutdown ended its next nested part writes
# the same lines in the same seconds, and nothing in the record or the log tells the two apart, so
# reading the first as a lost runner would read the second as one too. No exception for it is
# made here.
#
# What this reading cannot see is a failure that leaves no mark of its own. A JavaScript action
# whose process exits nonzero with no error command writes no `##[error]` line: actions/runner
# v2.338.2 (src/Runner.Worker/Handlers/NodeScriptActionHandler.cs, RunAsync) marks the step failed
# and writes a debug line alone. Such a step's conclusion is all that shows it failed, and the
# reading rests on the exit-143 line, the shutdown message beside it and the step record. It reads
# the line as the failed step's own where none of the steps and lines above stands against it, so
# what they cannot show is not seen: a failed step that starts with another line than
# `##[group]Run …` (an action's post step, "Set up job", "Initialize containers", "Stop
# containers", "Complete job"), a step the runner runs in the background beside others, or a step
# GitHub does not list. That is an open limit of form 1, and no claim is made that every failure
# with no line of its own is seen.
#
# This reads the steps that failed, never every annotation's exit code. A step allowed to fail
# leaves `Process completed with exit code 1.` on a job that succeeds, and GitHub concludes that
# step `success`, not `failure`: the `tool-fallback` job, before its proof became a target
# (//.github/ci/jobs:tool_fallback_test), drove tool installs against a corrupted payload or a
# held-down host with `continue-on-error: true`, and on run 43168566331 its job 131016374047 ended
# `success` carrying 50 failure annotations, 23 of them naming exit code 1, with none of its 106
# steps concluded `failure`. A reading that refused every exit code but 143 would take a shutdown
# after such a step for a fault of the change; this one reads it as the shutdown it is.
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
# Forms 1 and 2 also need a log with no failure marker (below) before its first shutdown message,
# the `##[error]` line that starts "The runner has received a shutdown signal". A test that had
# failed before the shutdown failed of itself, and a shutdown after it hides nothing, so such a job
# stays a failure. Form 1's own reading above already holds the steps that failed and the error
# lines of the step the shutdown ended, and form 2's holds them through the step record and its one
# annotation, so these two forms read the markers' test-runner and Bazel lines, not every error
# line: a step allowed to fail still leaves its error line, as job 131016374047 shows. A marker
# after the shutdown message counts for neither form, since a shutdown that ends a test, or Bazel
# under it, can make it print a failure of its own.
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
# The failure markers. The lines a test runner that a required job of ci.yaml runs prints of a test
# that failed, and Bazel's own lines of a target that failed, each read after the time GitHub puts
# in front of the line and with the line's ANSI escape sequences removed. Every test of the shard,
# browser and lint jobs runs under Bazel (`bazel-shards run`), which prints the log of each test
# that failed, as .bazelrc sets `--test_output=errors`, and its own result lines, so a test that
# failed shows as its runner's lines inside that log and as Bazel's. Each is as narrow as its
# runner's own format, so a test name or a label that holds the word FAIL, or a count of 0, is none:
#   Bazel        `FAIL: //<label> (Exit <n>) (see <dir>/test.log)`, the line of a test that failed,
#                but not the line of a try that a later try may pass, whose log is
#                `<dir>/test_attempts/attempt_<n>.log`; `TIMEOUT: //<label> (Summary)`, the line of
#                a test its timeout ended; its summary line of each such target, `//<label>
#                <spaces> FAILED in <time>` or `... TIMEOUT in <time>`; its count `Executed <n> out
#                of <m> tests: ...` that holds `<k> fails` or `<k> fail` with <k> of 1 or more (`1
#                fails locally`, `2 fail locally`, `1 fails to build`), wherever in the count's
#                list of kinds; and its `ERROR: ` lines, a target that failed to build or a build
#                that failed. A label may start with its repository, as `@ext//:ext_test` does.
#                Bazel 8.9.0 printed each but the ERROR line in the captures of
#                tools/bazelci/testdata, whose progress events hold them:
#                tools/bazelci/testdata/bazel/failure/bep.json holds the FAIL line, the FAILED line
#                and the count `Executed 1 out of 1 test: 1 fails locally.`, and
#                tools/bazelci/testdata/bazel/timeout/bep.json both TIMEOUT lines. The ERROR line
#                is Bazel 8's documented form of an error event, `ERROR: <where>: <what>`. A test
#                that passed on a later try is no failure, and none of its lines is a marker, as
#                tools/bazelci/testdata/bazel/flaky/bep.json holds them: the FAIL line of its
#                first try, `FLAKY: //<label> (Summary)`, `//<label> <spaces> FLAKY, failed in 1
#                out of 2 in <time>` and the count `Executed 1 out of 1 test: 1 test passes.`; nor
#                is a passing count, as tools/bazelci/testdata/bazel/cold/bep.json holds one,
#                `Executed 3 out of 3 tests: 3 tests pass.`;
#   Bun          `(fail) <test name>`, the line of a test that failed, and its summary `<n> fail`
#                with <n> of 1 or more, as job 143634541770's log holds both;
#   go test and gotestsum, in the standard-quiet and standard-verbose formats the Go jobs run it in:
#                `--- FAIL: <test>` (go test's line, 4 spaces in for each level of a subtest),
#                `=== FAIL: <package> <test>` (gotestsum's summary of a failed test),
#                `FAIL<tab><package>` (go test's line of a package that failed), and gotestsum's
#                last line `DONE <n> tests, <m> failure` or `failures`, with <m> of 1 or more;
#   Playwright   the list reporter's line of a test that failed, `✘` where job 143039316770's log
#                holds `✓` for one that passed, and its summary `<n> failed` with <n> of 1 or
#                more, in the shape of that log's `2173 passed (12.2m)`;
#   pytest       its summary with 1 or more failed, `=== 1 failed, 2 passed in 0.12s ===`;
#   vitest       its summaries with 1 or more failed, `Tests  1 failed | 2 passed (3)` and
#                `Test Files  1 failed | 2 passed (3)`.
# No captured log holds a go test, gotestsum, pytest or vitest failure, or a Bazel line, so those
# formats are the runners' own: the documented ones, and Bazel's as its captures above print them.
# A test runner that a later change adds to a required job needs its own marker here: until it has
# one, its failure before a cancel or a shutdown is read as no failure.
#
# A runner that colours its output writes ANSI escape sequences into its lines, and the job's log
# keeps them: job 146248583355 (envoy-go) printed gotestsum's `=== FAIL: <package> <test>` line
# with ESC `[31m` before FAIL and ESC `[0m` after it. So each marker reads the line's text with
# every CSI sequence removed (ESC `[`, its parameter bytes 0x30 to 0x3F, its intermediate bytes
# 0x20 to 0x2F and its final byte 0x40 to 0x7E, as ECMA-48 forms it), and a coloured line is a
# marker, or none, as its plain text is: a count of 0, a pass or a test name that holds FAIL is
# none in colour too. The `##[error]` lines, the lost-runner forms' lines and the cancel line are
# read as written.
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
#                          Every file a call writes there is written under a name of its own
#                          (mktemp in the directory) and moved into place with mv, so callers that
#                          share the directory at the same moment each read a whole file or none;
#                          the call removes its form 1 reading's scratch file there itself.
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
#   that form and nothing when it was not, and returns 0. A job of form 1 or 2 whose log holds a
#   failure marker before its first shutdown message failed of itself, and is answered with
#   nothing. A job that completed with a conclusion other than `failure` did not fail, and is
#   answered with nothing and no read. It returns 1, having warned, also when jq could not read the
#   job's steps and log as form 1 needs (a status other than 1, its answer that the job is not form
#   1), or the log for a failure marker: a reading that did not happen decides nothing.
# runner_shutdown_annotations <job id>: prints one JSON array of the messages of the job's failure
#   annotations, in GitHub's order, and returns 0.
# runner_shutdown_log_file <job id>: prints the path of the job's log in RUNNER_SHUTDOWN_CACHE and
#   returns 0, or prints nothing and returns 2 when GitHub answered 404, holding no log of the job.
#   A caller that reads the file sets RUNNER_SHUTDOWN_CACHE: a cache of the call's own is removed,
#   the log with it, before the call returns.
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

# The jq definitions the cutter, the tie and the failure markers are made of, put in front of each
# program that uses them: a log line's time and text, a time in whole seconds, whether a segment or
# a log line is tied to a step by its time, whether the text of an `##[error]` line or a failure
# annotation is one a lost runner's forms write (form 1's shutdown message and exit-143 line, form
# 2's shutdown message, form 3's lost communication), and whether a log line's text is a failure
# marker (the header's "The failure markers"): a test runner's failure line, or Bazel's line of a
# target that failed, each read with its ANSI escape sequences removed.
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
def runner_shutdown_form_line:
  startswith("The runner has received a shutdown signal")
  or . == "Process completed with exit code 143."
  or startswith("The hosted runner lost communication with the server.");
def runner_shutdown_plain: gsub("\u001b\\[[0-?]*[ -/]*[@-~]"; "");
def runner_shutdown_test_failure:
  runner_shutdown_plain
  | test("^\\s*[1-9][0-9]* fail$") or test("^\\(fail\\) ")
  or test("^( {4})*--- FAIL: ") or test("^=== FAIL: ") or test("^FAIL\t")
  or test("^DONE ([0-9]+ runs, )?[0-9]+ tests?(, [0-9]+ skipped)?, [1-9][0-9]* failures?( in |, |$)")
  or test("^  ✘ +[0-9]+ ") or test("^  [1-9][0-9]* failed$")
  or test("^=+ ([0-9]+ [a-z]+, )*[1-9][0-9]* failed(, [0-9]+ [a-z]+)* in [0-9.]+s( \\([0-9:]+\\))? =+$")
  or test("^ *(Test Files|Tests)  [1-9][0-9]* failed (\\||\\()");
def runner_shutdown_bazel_failure:
  runner_shutdown_plain
  | (test("^FAIL: (@[^/ ]*)?//\\S+ ") and (test("/test_attempts/attempt_[0-9]+\\.log\\)$") | not))
  or test("^TIMEOUT: (@[^/ ]*)?//\\S+ ")
  or test("^(@[^/ ]*)?//\\S+ +(FAILED|TIMEOUT) in ")
  or test("^Executed [0-9]+ out of [0-9]+ tests?: (.*[ ,])?[1-9][0-9]* fails?([ .,]|$)")
  or test("^ERROR: ");
def runner_shutdown_marker: runner_shutdown_test_failure or runner_shutdown_bazel_failure;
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

# _runner_shutdown_write <file> <command>...: the command's standard output becomes the file, whole
# or not at all. It is written under a name of its own in the file's directory (mktemp), never a
# fixed one, then moved into place, so a reader that shares the directory sees the whole file or
# the one before it; that name is removed when the command or the move fails.
# _runner_shutdown_write <file> --from-file <part>: publish a mktemp file already written in that
# directory. The log read writes its bytes directly there, since gh_read captures stdout in a
# shell variable; publishing that file avoids a copy and keeps every byte and trailing newline.
_runner_shutdown_write() {
  local file=$1 part
  local -a move_flags=(-f)
  shift
  if [ "${1:-}" = --from-file ]; then
    part=$2
    move_flags=()
  else
    part=$(mktemp "$file.XXXXXX") || return 1
    if ! "$@" > "$part"; then
      rm -f "$part"
      return 1
    fi
  fi
  if mv "${move_flags[@]}" "$part" "$file"; then
    return 0
  fi
  rm -f "$part"
  return 1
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

runner_shutdown_log_file() {
  _runner_shutdown_cached _runner_shutdown_log_file "$@"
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
    # Written as every file of the cache is, so a caller that shares the cache at the same moment
    # reads the whole file or none.
    if ! { mkdir -p "$RUNNER_SHUTDOWN_CACHE" &&
      _runner_shutdown_write "$file" jq -c -s '[.[] | select(.annotation_level == "failure") | .message]' <<<"$answer"; }; then
      echo "::warning::runner-shutdown.sh could not keep the annotations of job $id in $RUNNER_SHUTDOWN_CACHE, so its failure cannot be read as a lost runner; it stands as a failure" >&2
      return 1
    fi
  fi
  cat "$file"
}

# _runner_shutdown_log_file <job id>: prints the path of the job's log in the cache, read once, and
# returns 0; returns 2 when GitHub answered 404.
_runner_shutdown_log_file() {
  local id=$1 file=$RUNNER_SHUTDOWN_CACHE/$1.log answer part target
  if [ ! -e "$file" ] && [ ! -e "$file.404" ]; then
    _runner_shutdown_need GH_TOKEN GITHUB_REPOSITORY || return 1
    # Read under a name of its own and moved into place, as the annotations are.
    if ! mkdir -p "$RUNNER_SHUTDOWN_CACHE" || ! part=$(mktemp "$file.XXXXXX"); then
      echo "::warning::runner-shutdown.sh could not keep the log of job $id in $RUNNER_SHUTDOWN_CACHE, so its failure cannot be read as a lost runner; it stands as a failure" >&2
      return 1
    fi
    # Keep the bash -c program constant; pass values as positional arguments.
    if ! answer=$(gh_read bash -c 'status=0
      gh api --allow-escape-sequences "repos/$1/actions/jobs/$2/logs" > "$3" 2> "$3.err" || status=$?
      cat "$3.err" >&2
      if [ "$status" -ne 0 ] && grep -q "HTTP 404" "$3.err"; then
        echo 404
        exit 0
      fi
      exit "$status"' runner-shutdown-log-read "$GITHUB_REPOSITORY" "$id" "$part"); then
      rm -f "$part" "$part.err"
      echo "::warning::GitHub refused the log of job $id at every attempt gh-read.sh made, so its failure cannot be read as a lost runner; it stands as a failure" >&2
      return 1
    fi
    rm -f "$part.err"
    # A 404 is kept as an empty file of its own name, moved into place the same way.
    target=$file
    if [ "$answer" = 404 ]; then
      target=$file.404
      : > "$part"
    fi
    if ! _runner_shutdown_write "$target" --from-file "$part"; then
      echo "::warning::runner-shutdown.sh could not keep the log of job $id in $RUNNER_SHUTDOWN_CACHE, so its failure cannot be read as a lost runner; it stands as a failure" >&2
      return 1
    fi
  fi
  if [ -e "$file.404" ]; then
    return 2
  fi
  printf '%s\n' "$file"
}

# _runner_shutdown_form <job>: runner_shutdown_form, the cache set.
_runner_shutdown_form() {
  local job=$1 facts id candidate status=0 log first lines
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
  # The one form the record and the annotations allow. Form 3 is decided by them alone; forms 1
  # and 2 need the log.
  candidate=$(jq -r --slurpfile annotations "$RUNNER_SHUTDOWN_CACHE/$id.annotations.json" '
    $annotations[0] as $a
    | if .failure and .failed_steps == 0 and ($a | length) == 1
        and ($a[0] | startswith("The hosted runner lost communication with the server.")) then "3"
      elif .failure and .failed_steps == 0 and $a == ["The operation was canceled."] then "2"
      elif any($a[]; contains("has received a shutdown signal")) and any($a[]; contains("exit code 143")) then "1"
      else "" end' <<<"$facts")
  case $candidate in
    "" | 3)
      [ -z "$candidate" ] || echo "$candidate"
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
  # The log's first line that is a shutdown message or a failure marker: a marker before every
  # shutdown message is a test that failed of itself, so the job is neither form 1 nor form 2, and
  # a log with neither line holds no shutdown.
  if ! first=$(jq -r -R -n "$_runner_shutdown_jq"'
    first(inputs | runner_shutdown_line | .text
      | if startswith("##[error]The runner has received a shutdown signal") then "shutdown"
        elif runner_shutdown_marker then "marker" else empty end) // "none"' "$log"); then
    echo "::warning::runner-shutdown.sh could not read the log of job $id for its shutdown message and a failure marker before it, so its failure cannot be read as a lost runner; it stands as a failure" >&2
    return 1
  fi
  if [ "$first" != shutdown ]; then
    return 0
  fi
  if [ "$candidate" = 2 ]; then
    echo 2
    return 0
  fi
  # The log's `##[error]` lines, each with its own time, and the lines that start a step (a
  # `##[group]Run ` line, start "run", or `Post job cleanup.`, start "post"), each with its number,
  # read line by line as the cutter reads the log, into a scratch file of this call's own.
  if ! lines=$(mktemp "$RUNNER_SHUTDOWN_CACHE/$id.lines.XXXXXX"); then
    echo "::warning::runner-shutdown.sh could not keep the error lines of the log of job $id in $RUNNER_SHUTDOWN_CACHE, so its failure cannot be read as a lost runner; it stands as a failure" >&2
    return 1
  fi
  if ! jq -R -n -c "$_runner_shutdown_jq"'
    foreach (inputs | runner_shutdown_line) as $line (0; . + 1;
      if ($line.text | startswith("##[error]")) then
        {line: ., time: $line.time, text: ($line.text | ltrimstr("##[error]"))}
      elif ($line.text | startswith("##[group]Run ")) then {line: ., time: $line.time, start: "run"}
      elif $line.text == "Post job cleanup." then {line: ., time: $line.time, start: "post"}
      else empty end)' "$log" > "$lines"; then
    rm -f "$lines"
    echo "::warning::runner-shutdown.sh could not read the error lines of the log of job $id, so its failure cannot be read as a lost runner; it stands as a failure" >&2
    return 1
  fi
  # Every step that failed: the error lines in its seconds, each tied by its own time, are form 1's
  # two, and one is an exit-143 line that no other step that could have written it holds in its
  # seconds: no other failed step, and no step after it that ran, but for the post steps that run
  # no script and "Complete job", where the runner's numbering proves which they are; a step after
  # it that ran with no time of its start or end may hold it. No `##[group]Run ` line follows that
  # line inside the step's seconds, and that line and a shutdown message have no line that starts
  # a step between them (the header says why). jq -e answers 1 for a job that is not form 1, and
  # any other failing status is a reading that did not happen.
  status=0
  jq -e --slurpfile lines "$lines" "$_runner_shutdown_jq"'
    # The numbers of post steps without a shell `run:` and of "Complete job", given every step of
    # the job, when the numbers prove them: unique, normal steps 1 to N, post steps 2N-P+1 to 2N,
    # and "Complete job" 2N+1. Else none, and every later step that ran counts.
    def runner_shutdown_cleanup:
      [.[].number] as $numbers
      | ($numbers | sort) as $sorted
      | if (all($numbers[]; type == "number" and . >= 1 and floor == .) | not)
          or ($sorted | unique | length) != ($sorted | length) then []
        else
          ([range(0; $sorted | length) as $i | select($sorted[$i] == $i + 1)] | length) as $n
          | ([.[] | select(.number > $n)] | sort_by(.number)) as $tail
          | (($tail | length) - 1) as $p
          | if $p >= 1 and $tail[-1].name == "Complete job" and $tail[-1].number == 2 * $n + 1
              and [$tail[:-1][].number] == [range(2 * $n - $p + 1; 2 * $n + 1)]
            then [$tail[:-1][] | select(((.name // "") | startswith("Post "))
                or .name == "Stop containers" or .name == "Create custom image") | .number]
              + [$tail[-1].number]
            else [] end
        end;
    # Whether a step comes after the given one, as a step without a number may.
    def runner_shutdown_after($step):
      (.number | type) != "number" or ($step.number | type) != "number" or .number > $step.number;
    "The runner has received a shutdown signal. This can happen when the runner service is stopped, or a manually started runner is canceled." as $shutdown
    | [$lines[] | select(.start | not)] as $errors
    | [$lines[] | select(.start)] as $starts
    | (.steps // []) as $steps
    | ($steps | runner_shutdown_cleanup) as $cleanup
    | [$steps[] | select(.conclusion == "failure"
        or (.conclusion != "skipped" and (.number as $number | any($cleanup[]; . == $number) | not)))
      ] as $writers
    | [$steps[] | select(.conclusion == "failure")] as $failed
    | all($failed[]; . as $step
      | [$errors[] | select(.time == null or runner_shutdown_tied($step))] as $own
      | all($own[]; .text == "Process completed with exit code 143." or .text == $shutdown)
        and any($own[]; .time != null and .text == "Process completed with exit code 143."
          and (. as $line
            | ([$writers[] | select(.conclusion == "failure" or runner_shutdown_after($step))
                | select(. as $other | .started_at == null or .completed_at == null
                    or ($line | runner_shutdown_tied($other)))]
              | length == 1)
            and all($starts[]; .start != "run" or .line < $line.line
              or (.time != null and (runner_shutdown_tied($step) | not)))
            and any($errors[]; .text == $shutdown
              and (. as $message | all($starts[]; .line < ([$message.line, $line.line] | min)
                or .line > ([$message.line, $line.line] | max)))))))' <<<"$job" > /dev/null || status=$?
  rm -f "$lines"
  case $status in
    0) echo 1 ;;
    1) ;;
    *)
      echo "::warning::runner-shutdown.sh could not read the steps and log of job $id as form 1 needs (jq exited $status), so its failure cannot be read as a lost runner; it stands as a failure" >&2
      return 1
      ;;
  esac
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
