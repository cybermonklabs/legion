#!/usr/bin/env bash
# The one reading of whether a job's `failure` was its runner being shut down under it, so the
# two scripts that judge a run read it the same way: ci-ok.sh, which takes every job's result
# from `toJSON(needs)` and reads such a job as cancelled, and ci-ok-report.sh, which posts no
# early failing ci-ok when that is all that decided a merge-group run.
#
# What a runner shutdown is. GitHub takes the machine away under a running job — a hosted runner
# reclaimed, a runner service stopped — and the job's log ends with these two `##[error]` lines,
# which GitHub files as annotations on that job's check run:
#
#   The runner has received a shutdown signal. This can happen when the runner service is
#   stopped, or a manually started runner is canceled.
#   Process completed with exit code 143.
#
# 143 is 128 + SIGTERM, the status of a step whose shell a TERM from outside the runner ended,
# before the runner cancelled the step (a step the runner stops itself gets no exit status at
# all). The pair was read whole on
# example-org/deployment run 42466562410, job `services (legion)` 128687417206, on 2026-11-08
# (dispatch://INFRA-49/comment/4083a833-8bb4-4dba-9d61-8f20757ca82c). The job's result is
# `failure`, the same result a test of the change failing gives it, so the result alone cannot
# tell a platform kill from a fault of the change and those two annotations are what does.
#
# What it reads, and from where. Both reads go through gh-read.sh's ladder, which this file
# sources, so one refusal decides nothing:
#   GET repos/{repo}/commits/{HEAD_SHA}/check-runs?filter=all&per_page=100
#     `name`, `url` and `details_url` of every check run on this run's commit. A job's own check
#     run is GitHub's, made when the job starts, and its `url` is the one this script reads
#     annotations from. This is the route `.github/scripts/ci-ok-reconcile.sh#check-runs?check_name=ci-ok` already reads from the ci-ok
#     job, and it is read here rather than the run's jobs route — which hands the same mapping
#     as `check_run_url` — because this route needs only a scope the reading job already
#     declares: the ci-ok job's `permissions:` block gives it `checks: write`, which carries
#     the `checks: read` this route wants (the scope probe, run 43164736741, ran in the ci-ok
#     job and measured the scope there), and so does ci-ok-report.sh's caller: every job of
#     ci.yaml that calls a workflow declares `checks: write` for the report step it ends with.
#     It is not that the jobs route is out of reach: probe #3770 ran a step inside the ci-ok
#     job itself on run 43168566331 and printed `INFRA-1413 cause
#     probe: jobs-anonymous=200 jobs-with-token=200 secrets-with-token=403`, so the jobs route
#     answers from that job with no token at all — this repository is public, exactly as
#     .github/ci-notes/ci.md#why-the-routers-permissions-block-holds-those-two-scopes already
#     records for the `changes` job's read of the pull request's file list — while the `403` on the
#     secrets route is the control showing that same token is restricted. What reading the check
#     runs buys is that this reading rests on a scope the job declares rather than on the repository
#     staying public. `filter=all` because the default, `latest`, keeps one check run per name, and
#     a head can carry an earlier attempt's as well.
#   GET {url}/annotations?per_page=100
#     `annotation_level` and `message` of every annotation of that check run. `checks: read`,
#     which the `checks: write` of both callers' jobs carries.
#
# Which check runs are this run's. The commit carries every workflow's, so the run id is what
# narrows them: a job's check run has `details_url` `<server>/<repo>/actions/runs/<run id>/job/
# <job id>`, and this script keeps those whose `details_url` holds `/actions/runs/{GITHUB_RUN_ID}
# /job/`. Within them a job is every check run whose name is one ci.yaml gives that job, as
# `.github/scripts/ci-ok.jq#check_run_names` reads it off the workflow file's jobs, the one reading
# ci-ok-report.sh takes a job's results from the jobs route by.
#
# A job with no check run of this run on that commit — a job GitHub has not started, a name no
# check run carries — is read as no kill at all, and so is a job whose check runs carry no
# failure annotation: its failure stands as a failure. Nothing this script cannot find is
# evidence that the platform killed anything, and a verdict that passed on a read it could not
# make would let a real failure through.
#
# A job is read as shut down when at least one of its check runs carries a failure-level
# annotation and every check run of it that carries one carries both facts: a message holding
# `has received a shutdown signal` and a message holding `exit code 143`. So a job whose only
# failure annotation is its own error stays a failure, a job that carries the shutdown message
# with another exit code stays a failure, and a called workflow whose one job failed of itself
# beside another the platform killed stays a failure.
#
# A check run whose failure annotations hold RUNNER_SHUTDOWN_RESTATED is passed over, as one with
# no failure annotation is. Such a check run is a job that only restates other jobs' result: the
# daemon-go and daemon-go-race jobs of .github/workflows/ci-job-daemon-go.yaml, envoy-go of
# .github/workflows/ci-job-envoy-go.yaml and envoy-go-race of
# .github/workflows/ci-job-envoy-go-race.yaml wait for their legs and fail, writing that phrase in
# their error, when a leg did not pass. Their failure
# follows the leg's, so the leg's own check run is what says whether the platform killed it; read
# as a fault of its own, the restating job's `exit code 1` would turn every leg's shutdown into a
# failure of the change. A job whose every failing check run restates carries no failure of its
# own and is read as no kill, so a restating job whose legs failed some other way, or ended with
# no annotation, stays a failure.
#
# The limit of reading the exit codes rather than the steps: an annotation naming another exit
# code is usually a step that broke the job, but a step allowed to fail leaves the same one on a
# job that succeeds. So a job whose `continue-on-error` steps fail on purpose is not read as
# killed once one of those steps has failed, and a runner shutdown after that stays a failure:
# the `tool-fallback` job (.github/workflows/ci-job-tool-fallback.yaml) is such a job. The
# comment above
# _runner_shutdown_other_exit_code holds the measurement and what closing the limit would take.
#
# Why the annotations and not the job's `conclusion`: ci-ok-report.sh asks about the job it runs
# in, which has not ended while that step runs (its header says the jobs route shows it
# `in_progress`), so a reading keyed on a conclusion would answer nothing for the one job that
# decides a merge-group run. The annotations are on the check run as soon as the log line is,
# whatever the job's status.
#
# Sourced, never run: `source "$(dirname "${BASH_SOURCE[0]}")/runner-shutdown.sh"`.
#
# Its inputs, from the caller's environment:
#   GH_TOKEN           the job's github.token, with `checks: write` (or `checks: read`).
#   HEAD_SHA           the commit this run's check runs are on: a pull request's head or
#                      github.sha, the expression both callers' steps already pass.
#   GITHUB_REPOSITORY, GITHUB_RUN_ID, as Actions sets them: the run whose check runs are read.
#   CI_OK_WORKFLOW     optional: the router's file, .github/workflows/ci.yaml beside this script,
#                      whose jobs' `name:`s say which check runs are a job's.
#   GH_RETRY_SECONDS   optional: gh-read.sh's knob, the tests' way to retry without waiting.
#
# runner_shutdown_kills <job>...: prints those of the named jobs this run's data shows a runner
# shutdown killed, one per line, and returns 0. It reads the commit's check runs on its first
# question and keeps them in a variable for the rest of that shell, but both callers take its
# output through `$(…)`, which is a subshell: ci-ok.sh in one call naming its `failed` jobs,
# `.github/scripts/ci-ok-report.sh#runner_shutdown_kills "$1"` one job per call. The variable dies with the subshell, so a call made
# that way reads the route again and the keeping saves nothing across such calls — asking job
# by job costs one read of the check runs per job. It returns 1, having warned, when GitHub
# refused one of its reads at every attempt gh-read.sh made, the jobs of CI_OK_WORKFLOW cannot be
# read, or the environment above is incomplete: the caller then keeps every failure a failure and the verdict stays the failing one,
# which is how `.github/scripts/ci-ok-report.sh#"unread"` answers a refused jobs list too. Every warning goes to
# stderr, where the job log holds it as gh-read.sh's own attempts are held, so a caller may read
# the job names off this function's stdout.

_runner_shutdown_dir=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
# shellcheck source=.github/scripts/gh-read.sh
source "$_runner_shutdown_dir/gh-read.sh"

# This run's check runs, read on the first question and kept for the rest of the shell that
# asks: a caller's `$(…)` is a subshell of its own, so what it keeps dies with that call. The
# workflow file's jobs are kept the same way.
_runner_shutdown_check_runs=
_runner_shutdown_jobs=

# runner_shutdown_workflow_jobs FILE prints the `jobs` mapping of the workflow FILE as JSON, and
# fails when FILE holds none it can read. ci-ok-report.sh reads ci.yaml's jobs with it too.
runner_shutdown_workflow_jobs() {
  local jobs
  jobs=$(yq -o=json '.jobs // {}' "$1") && jq -e 'type == "object"' <<<"$jobs" >/dev/null 2>&1 && printf '%s\n' "$jobs"
}

# The words a job that only restates other jobs' result writes in its error, which marks its check
# run as no failure of its own (the header says why). The jobs that write it, and ci-ok.test.sh's
# case that holds their text to it, spell it exactly so.
RUNNER_SHUTDOWN_RESTATED="this job restates its legs' result"

# _runner_shutdown_other_exit_code <annotations>: returns 0 when these failure annotations of one
# check run name an exit code that is not 143. That is usually the job's own `Process completed
# with exit code 1.`, which sits beside the runner's two lines whenever a step failed first and
# the shutdown caught a later step — every job of ci.yaml runs its ci-ok-report step under
# `if: always()`, so a failed job keeps running after its fault.
#
# Usually, and not always, which is this reading's limit: a step allowed to fail leaves that same
# annotation on a job that succeeds. The `tool-fallback` job
# (.github/workflows/ci-job-tool-fallback.yaml) does that on every run of it — it drives tool
# installs against a corrupted payload or a held-down host, and the installs it means to fail
# carry `continue-on-error: true`, their outcomes read by report steps after them — and on run
# 43168566331 its check run 131016374047 ended `success` carrying
# 50 failure annotations, 23 of them naming exit code 1, where the other successful jobs of that
# run carry none naming an exit code at all; run 43199687664 shows the same. So a runner shutdown
# after such a step has failed is read as a fault of the change: the verdict does not move — a
# selected job
# that did not succeed fails ci-ok whichever it is — and what the author loses is the shutdown's
# remedy, the sentence that sends them to a re-run rather than to the job's log. Reading whether
# the failing step was `continue-on-error` would close the limit, and is a larger change than
# this reading.
#
# An annotation that names no exit code at all is no evidence either way and refuses nothing: the
# shutdown message is itself such an annotation, and refusing on it would leave no kill readable.
_runner_shutdown_other_exit_code() {
  local rest=$1
  while [[ $rest =~ exit\ code\ ([0-9]+) ]]; do
    [ "${BASH_REMATCH[1]}" = 143 ] || return 0
    rest=${rest#*"exit code ${BASH_REMATCH[1]}"}
  done
  return 1
}

runner_shutdown_kills() {
  local input job urls url annotations shutdown
  local kills=()
  [ "$#" -gt 0 ] || return 0
  for input in GH_TOKEN HEAD_SHA GITHUB_REPOSITORY GITHUB_RUN_ID; do
    if [ -z "${!input:-}" ]; then
      echo "::warning::runner-shutdown.sh needs $input in its environment to tell a runner shutdown from a failure of the change; every failure stands as a failure" >&2
      return 1
    fi
  done
  if [ -z "$_runner_shutdown_check_runs" ]; then
    if ! _runner_shutdown_check_runs=$(gh_read gh api --paginate \
      "repos/$GITHUB_REPOSITORY/commits/$HEAD_SHA/check-runs?filter=all&per_page=100" \
      --jq '.check_runs[] | {name, url, details_url}'); then
      echo "::warning::GitHub refused the check runs on $HEAD_SHA at every attempt gh-read.sh made, so no failure of this run can be read as a runner shutdown; every failure stands as a failure" >&2
      return 1
    fi
    _runner_shutdown_check_runs=$(jq -s --arg run "/actions/runs/$GITHUB_RUN_ID/job/" \
      'map(select((.details_url // "") | contains($run)))' <<<"$_runner_shutdown_check_runs")
  fi
  if [ -z "$_runner_shutdown_jobs" ]; then
    local workflow=${CI_OK_WORKFLOW:-$_runner_shutdown_dir/../workflows/ci.yaml}
    if ! _runner_shutdown_jobs=$(runner_shutdown_workflow_jobs "$workflow"); then
      echo "::warning::runner-shutdown.sh cannot read the jobs of $workflow, so it cannot tell which check runs are a job's; every failure stands as a failure" >&2
      return 1
    fi
  fi
  for job in "$@"; do
    urls=$(jq -L "$_runner_shutdown_dir" -r --arg job "$job" --argjson defined "$_runner_shutdown_jobs" \
      'include "ci-ok"; check_runs_of($defined; $job) | .url' \
      <<<"$_runner_shutdown_check_runs")
    [ -n "$urls" ] || continue
    shutdown=false
    while read -r url; do
      if ! annotations=$(gh_read gh api --paginate "$url/annotations?per_page=100" \
        --jq '.[] | select(.annotation_level == "failure") | .message'); then
        echo "::warning::GitHub refused the annotations of $job at every attempt gh-read.sh made, so its failure cannot be read as a runner shutdown; it stands as a failure" >&2
        return 1
      fi
      # A check run with no failure annotation is a part of the job that did not fail, and one
      # that restates its legs' result carries no failure of its own; one that has them carried
      # the kill only when it holds both facts and no annotation of it names another exit code,
      # or the job failed of itself.
      [ -n "$annotations" ] || continue
      [[ $annotations != *"$RUNNER_SHUTDOWN_RESTATED"* ]] || continue
      if [[ $annotations == *"has received a shutdown signal"* && $annotations == *"exit code 143"* ]] \
        && ! _runner_shutdown_other_exit_code "$annotations"; then
        shutdown=true
      else
        shutdown=false
        break
      fi
    done <<<"$urls"
    if [ "$shutdown" = true ]; then
      kills+=("$job")
    fi
  done
  if [ "${#kills[@]}" -gt 0 ]; then
    printf '%s\n' "${kills[@]}"
  fi
}
