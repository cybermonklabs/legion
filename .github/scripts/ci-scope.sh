#!/usr/bin/env bash
# The changes job's scope step (`.github/workflows/ci.yaml#changes`): what a scheduled run and a
# workflow_dispatch select, written as outputs of the step, one for each output of changes that it
# turns on. On every other event (a pull request, a merge group, an approval's call) it writes
# nothing, and those runs select through the paths filter alone.
#
# A flag is an output of changes whose expression opens with its own scope output's term,
# `${{ steps.scope.outputs.<name> && 'true' || ` (tool_fallback's also reads the schedule step:
# `${{ (steps.scope.outputs.tool_fallback || steps.schedule.outputs.every_job) && 'true' || `), and
# reads its own filter, `steps.filter.outputs.<name>`. They are read off the changes job's outputs,
# in the file ci.yaml's changes job calls, by `.github/scripts/ci-job-graph.jq#flags`, so no list
# of outputs is written twice. It writes:
#   - a scheduled run, and a dispatch of exactly refs/heads/main (the ref step's IS_MAIN): every flag
#     `true`, matched_filters=all and every_job=true. On main a request's inputs are not read, and a
#     notice says so;
#   - the deep run of the formal models on exactly refs/heads/main (formal-models-deep true): the
#     flags the `if:` of job formal-models tests, and formal_models_deep=true, which only the
#     changes job's base, filter and statement steps read, to skip: that job alone, and no request
#     (.github/ci-notes/ci.md#a-dispatch-can-run-the-formal-models-at-deep-depth). A request's
#     inputs are not read there either, and a notice says so;
#   - the release comparison (two-builds-previous, and no job, off main): the two-build job's flags,
#     dispatch_two_builds and dispatch_two_builds_go, and two_builds_alone=true; two-builds-previous
#     on main exits 1, since that comparison runs the two-build job alone;
#   - any other dispatch is a request of the one job its `job` input names; off main a deep run is
#     a request of formal-models. Accepted: the flags the `if:` of each job of the request's closure
#     tests (ci-job-graph.jq says what the closure is), every step gate (a flag a job reads by name
#     outside its `if:`, as lint passes go_notices to its called workflow), every flag no job's
#     `if:` tests, matched_filters=all, requested_jobs (the closure as a JSON list) and a notice
#     naming the job, the closure and the four values. Refused:
#     requested_jobs=[], refusal=<reason> and a notice with the reason, and no flag; the step still
#     succeeds. The flags and the jobs that test them are read off every job of ci.yaml, a job that
#     CI_OK_EXEMPT names among them, never off ci-ok's classes, which leave each exempt job out.
#
# A request is refused when: it is a deep run that names two-builds-previous too, runs on a tag, or
# names no job or another job than formal-models; it names no job, or both job and
# two-builds-previous; the job is no job of ci.yaml, or `.github/scripts/ci-job-graph.jq#dispatch_reason`
# rules it or a member of its closure out; pull-request is not a positive integer, head-sha not 40
# lower-case hexadecimal characters, or issue not a Dispatch issue key
# (`packages/envoy/internal/dispatch/api/server.go#issueKeyShape`); check is any id, taken whole;
# head-sha differs from the run's commit or the checked-out one; the read of the branch's open pull
# requests fails; the branch is the head of an open pull request of this repository and a request
# does not name all four of pull-request, head-sha, issue and check; the pull request it names,
# read directly, is not open, is of another branch or repository, or has another head, or cannot be
# read; it names a pull request on a ref that is the head of none; or, on a branch that is the head
# of no open pull request of this repository or on a tag, and with no pull-request named, the read
# of the open pull requests whose head is the run's commit fails, or the run's commit is the head of
# an open pull request of any repository. GitHub shows a check run on its commit, so a run on any
# branch at a pull request's head shows on that pull request, and Dispatch reads it there for a
# `ci_check`: a request at such a commit names the four values, on whatever ref it runs.
# The branch's list is read with --paginate, since GitHub's `head` filter selects by owner and
# branch, so a fork of the same owner can fill a first page with pull requests of the same branch
# name, and only entries whose head repository is this one count. The open pull requests whose head
# is the run's commit are read, on a branch or a tag, only where they decide: no open pull request
# of this repository has the branch as its head, and the request names no pull-request. They are
# two reads, each with --paginate: the commit's own pull requests
# (`repos/<repo>/commits/<sha>/pulls`), keeping each open one whose head is the commit; then, when
# that keeps none, the repository's open pull requests, keeping each whose head is the commit. The
# second holds what the first leaves out: for the head commit of a fork's open pull request the
# commit's list is empty, and for a commit of main it names only the merged pull request that
# introduced it. Each list read carries -X GET, since gh sends a call with -f fields as a POST
# otherwise. No pull request is read on any other run.
#
# Every input reaches this script through the step's `env:`, never as an expression in its `run:`,
# and every one that goes into a notice has `%`, CR and LF escaped, as GitHub's workflow commands
# are; every output is written in the delimiter form, which keeps any value whole. A refusal exits
# 0. Any other failure fails the step, and so changes, on which a dispatch starts no work job: a
# fault of the selector is never a refusal, so the script has no ERR trap.
#
# Its environment: the step's JOB, PULL_REQUEST, HEAD_SHA, ISSUE, CHECK, TWO_BUILDS_PREVIOUS and
# FORMAL_MODELS_DEEP (the workflow_dispatch inputs), IS_MAIN (the ref step's is_main), GH_TOKEN and
# STEP_TIMEOUT_MINUTES (for gh-read.sh's wait), and the runner's GITHUB_EVENT_NAME, GITHUB_REF,
# GITHUB_SHA, GITHUB_REPOSITORY, GITHUB_REPOSITORY_OWNER and GITHUB_OUTPUT. It reads
# .github/workflows/ci.yaml, the file its changes job calls, and
# .github/wait-in-place-producers.yaml under its working directory.
#
# Run from the checkout's root, as the step runs it: .github/scripts/ci-scope.sh
# Its tests are in ci-scope.test.sh.
set -euo pipefail
shopt -s inherit_errexit

script_dir=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
# shellcheck source=.github/scripts/gh-read.sh
source "$script_dir/gh-read.sh"

case $GITHUB_EVENT_NAME in
  schedule | workflow_dispatch) ;;
  *) exit 0 ;;
esac

# put <name> <value>: one output of the step, in the delimiter form.
put() {
  local delimiter
  delimiter=ghadelimiter_$(< /proc/sys/kernel/random/uuid)
  if [[ $2 == *"$delimiter"* ]]; then
    echo "ci-scope.sh: the value of $1 holds its delimiter $delimiter" >&2
    exit 1
  fi
  printf '%s<<%s\n%s\n%s\n' "$1" "$delimiter" "$2" "$delimiter" >> "$GITHUB_OUTPUT"
}

# escaped <text>: the text with `%`, CR and LF escaped, as the message of a workflow command.
escaped() {
  local text=${1//%/%25}
  text=${text//$'\r'/%0D}
  printf '%s' "${text//$'\n'/%0A}"
}

# refuse <reason>: the request is refused, and the step ends here, successfully.
refuse() {
  put requested_jobs '[]'
  put refusal "$1"
  echo "::notice title=ci request::refused: $(escaped "$1")"
  exit 0
}

# The values a request names, as the notices print them.
values() {
  printf 'pull-request=%s head-sha=%s issue=%s check=%s' "$(escaped "$PULL_REQUEST")" "$(escaped "$HEAD_SHA")" \
    "$(escaped "$ISSUE")" "$(escaped "$CHECK")"
}

workflow=$(yq -o=json '.' .github/workflows/ci.yaml)
# The outputs of changes as ci.yaml reads them: those of the changes job of the file its changes
# job calls, by its `uses:`, or its own while it holds its steps.
uses=$(jq -r '.jobs.changes.uses // ""' <<<"$workflow")
case $uses in
  ./.github/workflows/*) changes_outputs=$(yq -o=json '.jobs.changes.outputs // {}' "${uses#./}") ;;
  *) changes_outputs=$(jq -c '.jobs.changes.outputs // {}' <<<"$workflow") ;;
esac
# The flags of changes, in the file's order.
flags=$(jq -c -L "$script_dir" 'include "ci-job-graph"; {changes_outputs: .} | flags' <<<"$changes_outputs")

# The deep run of the formal models (formal-models-deep): of exactly refs/heads/main it selects
# deep_job alone and is no request; off main it is a request of deep_job and of no other job.
deep_job=formal-models
deep=''
[ "$GITHUB_EVENT_NAME" != workflow_dispatch ] || [ "$FORMAL_MODELS_DEEP" != true ] || deep=true

if [ "$GITHUB_EVENT_NAME" = workflow_dispatch ] && [ -n "$TWO_BUILDS_PREVIOUS" ] && [ "$IS_MAIN" = true ]; then
  echo "::error::two-builds-previous runs the two-build job alone: dispatch a tag or a branch, not main" >&2
  exit 1
fi

if [ -n "$deep" ] && [ "$IS_MAIN" = true ]; then
  if [ -n "$JOB$PULL_REQUEST$HEAD_SHA$ISSUE$CHECK" ]; then
    echo "::notice title=ci request::a deep dispatch of refs/heads/main runs $deep_job alone, so this request is not read: job=$(escaped "$JOB") $(values)"
  fi
  own=$(jq -r -L "$script_dir" --argjson flags "$flags" --arg job "$deep_job" \
    'include "ci-job-graph"; .jobs[$job].if | read_flags($flags) | .[]' <<<"$workflow")
  if [ -z "$own" ]; then
    echo "::error::formal-models-deep selects job $deep_job, whose if: in ci.yaml tests no flag of changes" >&2
    exit 1
  fi
  for flag in $own; do
    put "$flag" true
  done
  put formal_models_deep true
  echo "formal-models-deep on refs/heads/main, so this run selects $deep_job alone"
  exit 0
fi

if [ "$GITHUB_EVENT_NAME" = schedule ] || [ "$IS_MAIN" = true ]; then
  every=$(jq -r '.[]' <<<"$flags")
  if [ "$GITHUB_EVENT_NAME" = workflow_dispatch ] && [ -n "$JOB$PULL_REQUEST$HEAD_SHA$ISSUE$CHECK" ]; then
    echo "::notice title=ci request::a dispatch of refs/heads/main runs every job, so this request is not read: job=$(escaped "$JOB") $(values)"
  fi
  for flag in $every; do
    put "$flag" true
  done
  put matched_filters all
  put every_job true
  exit 0
fi

if [ -n "$deep" ]; then
  [ -z "$TWO_BUILDS_PREVIOUS" ] ||
    refuse "formal-models-deep and two-builds-previous are both named: a deep run is a request of $deep_job alone, and the release comparison runs the two-build job alone"
  [[ $GITHUB_REF == refs/heads/* ]] || refuse "formal-models-deep runs on a branch, and $GITHUB_REF is no branch"
  if [ "$JOB" != "$deep_job" ]; then
    named="no job"
    [ -z "$JOB" ] || named="job $JOB"
    refuse "formal-models-deep is a request of job $deep_job off refs/heads/main, and this dispatch names $named"
  fi
fi

if [ -n "$TWO_BUILDS_PREVIOUS" ] && [ -z "$JOB" ]; then
  put dispatch_two_builds true
  put dispatch_two_builds_go true
  put two_builds_alone true
  echo "two-builds-previous names $(escaped "$TWO_BUILDS_PREVIOUS"), so this run selects the two-build job alone"
  exit 0
fi

[ -n "$JOB" ] || refuse "no job is named: a dispatch of a branch or a tag names one job of ci.yaml in job"
[ -z "$TWO_BUILDS_PREVIOUS" ] || refuse "job and two-builds-previous are both named: the release comparison names no job"
if ! jq -e --arg job "$JOB" '.jobs | has($job)' <<<"$workflow" > /dev/null; then
  refuse "job $JOB is no job of ci.yaml"
fi

producers=$(yq -o=json '.' .github/wait-in-place-producers.yaml)
printf -v document '{"workflow": %s, "changes_outputs": %s, "producers": %s}' "$workflow" "$changes_outputs" "$producers"
# graph <jq argument>... <program>: the program run over the workflow, the changes job's outputs and
# the producers file, with ci-job-graph.jq's functions.
graph() {
  jq -L "$script_dir" "${@:1:$#-1}" "include \"ci-job-graph\"; ${!#}" <<<"$document"
}
requested=$(graph -c --arg job "$JOB" '[$job] + prerequisites($job)')
# The first member of the closure a request may not name, with the reason
# `.github/scripts/ci-job-graph.jq#dispatch_reason` gives: read off its own `if:`, never off ci-ok's
# classes.
refused=$(graph -r --argjson members "$requested" '. as $graph | [$members[] | . as $member
  | {job: $member, reason: (if $graph.workflow.jobs | has($member) then $graph | dispatch_reason($member) else "it is no job of ci.yaml" end)}
  | select(.reason)][0] // empty | "\(.job)\t\(.reason)"')
if [ -n "$refused" ]; then
  if [ "${refused%%$'\t'*}" = "$JOB" ]; then
    refuse "job $JOB cannot be requested: ${refused#*$'\t'}"
  fi
  refuse "job $JOB needs ${refused%%$'\t'*}, which cannot be requested: ${refused#*$'\t'}"
fi

[ -z "$PULL_REQUEST" ] || [[ $PULL_REQUEST =~ ^[123456789][0123456789]*$ ]] ||
  refuse "pull-request '$PULL_REQUEST' is not a positive integer"
[ -z "$HEAD_SHA" ] || [[ $HEAD_SHA =~ ^[0123456789abcdef]{40}$ ]] ||
  refuse "head-sha '$HEAD_SHA' is not 40 lower-case hexadecimal characters"
[ -z "$ISSUE" ] || [[ $ISSUE =~ ^[ABCDEFGHIJKLMNOPQRSTUVWXYZ][ABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789]{1,9}-[0123456789]+$ ]] ||
  refuse "issue '$ISSUE' is not a Dispatch issue key, an upper-case key of 2 to 10 letters and digits, a hyphen and a number"

if [ -n "$HEAD_SHA" ]; then
  [ "$HEAD_SHA" = "$GITHUB_SHA" ] || refuse "head-sha $HEAD_SHA is not this run's commit $GITHUB_SHA"
  checkout=$(git rev-parse HEAD)
  [ "$HEAD_SHA" = "$checkout" ] || refuse "head-sha $HEAD_SHA is not the checked-out commit $checkout"
fi

# The open pull requests of this repository whose head is this branch, read on every page; none
# on a tag.
heads='[]'
if [[ $GITHUB_REF == refs/heads/* ]]; then
  branch=${GITHUB_REF#refs/heads/}
  if ! pulls=$(gh_read gh api --paginate -X GET "repos/$GITHUB_REPOSITORY/pulls" -f state=open \
    -f head="$GITHUB_REPOSITORY_OWNER:$branch" -f per_page=100); then
    refuse "the read of the open pull requests whose head is $branch failed"
  fi
  heads=$(jq -s -c --arg repository "$GITHUB_REPOSITORY" \
    '[.[][] | select(.head.repo.full_name == $repository) | .number]' <<<"$pulls")
fi

# missing: the values the request does not name, as a refusal lists them ("pull-request, issue or
# check"); empty when it names all four.
missing() {
  local names=() input variable at text=''
  for input in pull-request:PULL_REQUEST head-sha:HEAD_SHA issue:ISSUE check:CHECK; do
    variable=${input#*:}
    [ -n "${!variable}" ] || names+=("${input%%:*}")
  done
  for ((at = 0; at < ${#names[@]}; at++)); do
    if [ "$at" -eq 0 ]; then
      text=${names[0]}
    elif [ "$at" -eq $((${#names[@]} - 1)) ]; then
      text+=" or ${names[at]}"
    else
      text+=", ${names[at]}"
    fi
  done
  printf '%s' "$text"
}
# numbered <JSON list of numbers>: the pull requests, as a refusal names them ("#7207, #7208").
numbered() { jq -r 'map("#\(.)") | join(", ")' <<<"$1"; }

if [ "$heads" != '[]' ]; then
  names=$(missing)
  [ -z "$names" ] ||
    refuse "$branch is the head of open pull request $(numbered "$heads"), so a request names pull-request, head-sha, issue and check: this one names no $names"
elif [ -n "$PULL_REQUEST" ]; then
  refuse "$GITHUB_REF is the head of no open pull request of $GITHUB_REPOSITORY, and the request names pull-request #$PULL_REQUEST"
else
  # No open pull request has this ref as its head branch, and the request names no pull-request:
  # the open pull requests whose head is the run's commit, of any repository, on every page (the
  # header says why, and why the open list follows when the commit's own list keeps none).
  if ! commit_pulls=$(gh_read gh api --paginate -X GET "repos/$GITHUB_REPOSITORY/commits/$GITHUB_SHA/pulls" \
    -f per_page=100); then
    refuse "the read of the open pull requests whose head is commit $GITHUB_SHA failed"
  fi
  at_commit=$(jq -s -c --arg sha "$GITHUB_SHA" \
    '[.[][] | select(.state == "open" and .head.sha == $sha) | .number]' <<<"$commit_pulls")
  if [ "$at_commit" = '[]' ]; then
    if ! open_pulls=$(gh_read gh api --paginate -X GET "repos/$GITHUB_REPOSITORY/pulls" -f state=open \
      -f per_page=100); then
      refuse "the read of the open pull requests whose head is commit $GITHUB_SHA failed"
    fi
    at_commit=$(jq -s -c --arg sha "$GITHUB_SHA" '[.[][] | select(.head.sha == $sha) | .number]' <<<"$open_pulls")
  fi
  [ "$at_commit" = '[]' ] ||
    refuse "commit $GITHUB_SHA is the head of open pull request $(numbered "$at_commit"), so a request names pull-request, head-sha, issue and check: this one names no $(missing)"
fi

if [ -n "$PULL_REQUEST" ]; then
  if ! pull=$(gh_read gh api "repos/$GITHUB_REPOSITORY/pulls/$PULL_REQUEST"); then
    refuse "the read of pull request #$PULL_REQUEST failed"
  fi
  # Joined by the unit separator, which no field can hold and which `read` does not run together.
  pull_fields=$(jq -r '[.state, .head.ref, .head.repo.full_name, .head.sha] | map(. // "" | tostring) | join("\u001f")' <<<"$pull")
  IFS=$'\x1f' read -r state ref repository sha <<<"$pull_fields"
  [ "$state" = open ] || refuse "pull request #$PULL_REQUEST is $state, not open"
  [ "$ref" = "$branch" ] || refuse "pull request #$PULL_REQUEST's head branch is $ref, not $branch"
  [ "$repository" = "$GITHUB_REPOSITORY" ] ||
    refuse "pull request #$PULL_REQUEST comes from $repository, not $GITHUB_REPOSITORY"
  [ "$sha" = "$GITHUB_SHA" ] || refuse "pull request #$PULL_REQUEST's head is $sha, not this run's commit $GITHUB_SHA"
fi

# The flags to write, read off every job of ci.yaml, those CI_OK_EXEMPT names among them: those the
# `if:` of each job of the closure tests, every step gate
# (`.github/scripts/ci-job-graph.jq#step_gates`), and every flag no job's `if:` tests.
writes=$(graph -r --argjson flags "$flags" --argjson members "$requested" '
  ([.workflow.jobs[] | .if | read_flags($flags)] | add // [] | unique) as $tested
  | (step_gates($flags) | keys) as $gates
  | ([.workflow.jobs[$members[]] | .if | read_flags($flags)] | add // [] | unique) as $own
  | $own + $gates + ($flags - $tested) | unique | .[]')
for flag in $writes; do
  put "$flag" true
done
put matched_filters all
put requested_jobs "$requested"
echo "::notice title=ci request::accepted job=$(escaped "$JOB") closure=$(escaped "$requested") $(values)"
