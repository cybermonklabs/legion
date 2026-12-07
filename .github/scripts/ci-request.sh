#!/usr/bin/env bash
# The admission step of ci.yaml's changes job: what a workflow_dispatch asks for, decided after the
# checkout and before the base step, so a refused dispatch sets up no work and uploads no plan. It
# writes the mode the planner (tools/bazelci/cmd/bazel-shards, its --dispatch-mode and
# --requested-job) plans by. On every other event it writes nothing and reads nothing from GitHub:
# a pull request, a merge group, a schedule and an approval's call keep the planner's event policy.
#
# A dispatch is decided in this order, the first that applies:
#   1. Replacement intent: replaces-run or attempt named, or reconcile=true. The dispatch goes, with
#      this whole environment, to ci-replacement.sh beside this file, whose outputs and exit status
#      are the step's. This script writes nothing and reads nothing from GitHub then, and no other
#      mode is tried, so a replacement that fails its own tests never falls through to a request.
#   2. The deep run of the formal models (formal-models-deep true). On exactly refs/heads/main it
#      is mode deep at once, with no requested job or read: its ancillary jobs still run. Off main
#      it must name job=formal-models, run on a branch and name no two-builds-previous, and every
#      rule of a request (5) then applies.
#   3. Exactly refs/heads/main: mode all, with no read. Main, MAIN, a tag main, main/x and any other
#      ref are never main. The request's inputs, two-builds-previous among them, are not read; a
#      notice names each one given.
#   4. The release comparison: two-builds-previous and no job, off main. It is refused at the head
#      branch of an open pull request of this repository and at the head commit of an open pull
#      request of any repository, by the reads of a request (below), even when the four values are
#      named, which it does not read.
#   5. A request of one source job: the part of a pattern set's from before its first slash, read
#      from .github/ci/configurations.json. Every configured source is build or test work, a
#      held-back one and the browser preview dispatch-browser-pr among them. A job no pattern set
#      names (ci.yaml's own jobs, pr-title, private-names and changelog-fragments among them) is
#      unknown and refused, and so is a name that differs from a source job in case alone.
#   6. Anything else is refused: no job off main, or job beside two-builds-previous.
#
# A request names four values: pull-request, a positive integer with no leading zero; head-sha, 40
# lower-case hexadecimal characters, which must be both GITHUB_SHA and the checked-out commit;
# issue, a Dispatch issue key (an upper-case letter, 1 to 9 upper-case letters or digits, a hyphen
# and a number); and check, any id that is not empty, taken whole, with no limit of its own. Each
# value given is checked, and the request is refused when:
#   - the branch is the head of an open pull request of this repository and the request does not
#     name all four values;
#   - it names a pull request on a ref that is the head of none (an alias branch or a tag at the
#     same commit among them);
#   - with no pull request named, off such a branch, the run's commit is the head of an open pull
#     request of any repository: GitHub shows a check run on its commit, so a run on any ref at a
#     pull request's head shows on that pull request;
#   - the pull request it names, read directly, is not open, has another head branch or comes from
#     another repository, or its head is not the run's commit.
#
# The reads, each through gh-read.sh's gh_read, and each list as an explicit GET (gh sends a call
# with -f fields as a POST otherwise) of every page, 100 a page:
#   - on a branch, the open pull requests whose head is the branch, with the branch passed whole as
#     -f head=<owner>:<branch>, which keeps +, &, # and % as a query string would not; only those
#     whose head repository is this one count, since a fork of the same owner can fill a page with
#     pull requests of the same branch name;
#   - where no open pull request has the branch as its head and the request names no pull request,
#     the commit's pull requests (repos/<repo>/commits/<sha>/pulls), keeping each open one whose
#     head is the commit, then, when that keeps none, the open list of the repository, keeping each
#     whose head is the commit: the commit's list omits the head of a fork's pull request, and for
#     a commit of main it names only the merged pull request that brought it;
#   - the pull request a request names (repos/<repo>/pulls/<n>).
# A read that GitHub refuses at every attempt is a refusal that names it, never an empty list.
#
# Outputs, to $GITHUB_OUTPUT, each in the delimiter form, written together once the mode is known:
#   dispatch_mode   all, request, release, deep or refused;
#   requested_job   the source job in mode request or an off-main deep request; none on main;
#   refusal         the reason, in mode refused alone.
# An accepted request prints a notice naming its job and the four values, and a refusal one holding
# its reason; every input a notice prints has %, CR and LF escaped, as GitHub reads a workflow
# command, and no input is ever run. A refusal exits 0. A fault of the script (a configuration file
# that is missing or is no JSON, an output it cannot write, a failed git or jq) fails the step and
# is never a refusal, so the script has no ERR trap.
#
# Its environment, each input through the step's env:, never interpolated into its run: JOB,
# PULL_REQUEST, HEAD_SHA, ISSUE, CHECK and TWO_BUILDS_PREVIOUS; REPLACES_RUN, ATTEMPT and RECONCILE;
# FORMAL_MODELS_DEEP; MIGRATION_BASE, which only the replacement selector reads; GH_TOKEN and
# STEP_TIMEOUT_MINUTES, for gh-read.sh; and the runner's GITHUB_EVENT_NAME, GITHUB_REF, GITHUB_SHA,
# GITHUB_REPOSITORY, GITHUB_REPOSITORY_OWNER and GITHUB_OUTPUT.
#
# Run from the checkout's root, as the step runs it: .github/scripts/ci-request.sh
# Its tests are in ci-request.test.sh.
set -euo pipefail
shopt -s inherit_errexit

script_dir=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
# shellcheck source=.github/scripts/gh-read.sh
source "$script_dir/gh-read.sh"

[ "$GITHUB_EVENT_NAME" = workflow_dispatch ] || exit 0

if [ -n "$REPLACES_RUN" ] || [ -n "$ATTEMPT" ] || [ "$RECONCILE" = true ]; then
  exec "$script_dir/ci-replacement.sh"
fi

deep_job=formal-models

# The step's outputs, each in the delimiter form, held until finish writes them all at once.
records=''
# put <name> <value>: one output.
put() {
  local delimiter record
  delimiter=ghadelimiter_$(< /proc/sys/kernel/random/uuid)
  if [[ $2 == *"$delimiter"* ]]; then
    echo "ci-request.sh: the value of $1 holds its delimiter $delimiter" >&2
    exit 1
  fi
  printf -v record '%s<<%s\n%s\n%s\n' "$1" "$delimiter" "$2" "$delimiter"
  records+=$record
}
# finish: writes the outputs to $GITHUB_OUTPUT in one append; one that cannot be written fails
# the step here, before any notice says what was decided.
finish() { printf '%s' "$records" >> "$GITHUB_OUTPUT"; }

# escaped <text>: the text with %, CR and LF escaped, as the message of a workflow command.
escaped() {
  local text=${1//%/%25}
  text=${text//$'\r'/%0D}
  printf '%s' "${text//$'\n'/%0A}"
}

# refuse <reason>: the dispatch is refused, and the step ends here, successfully.
refuse() {
  put dispatch_mode refused
  put refusal "$1"
  finish
  echo "::notice title=ci request::refused: $(escaped "$1")"
  exit 0
}

# values: the four values of a request, as a notice prints them.
values() {
  printf 'pull-request=%s head-sha=%s issue=%s check=%s' "$(escaped "$PULL_REQUEST")" "$(escaped "$HEAD_SHA")" \
    "$(escaped "$ISSUE")" "$(escaped "$CHECK")"
}

# given: each input of a request that is not empty, as a notice prints them; empty when none is.
given() {
  local input variable text=''
  for input in job:JOB pull-request:PULL_REQUEST head-sha:HEAD_SHA issue:ISSUE check:CHECK \
    two-builds-previous:TWO_BUILDS_PREVIOUS; do
    variable=${input#*:}
    [ -z "${!variable}" ] || text+="${text:+ }${input%%:*}=$(escaped "${!variable}")"
  done
  printf '%s' "$text"
}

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

branch=''
[[ $GITHUB_REF != refs/heads/* ]] || branch=${GITHUB_REF#refs/heads/}

# read_branch_heads: sets heads to the open pull requests of this repository whose head is the
# run's branch, as a JSON list of numbers, read on every page; [] on a tag. Refuses when the read
# fails.
read_branch_heads() {
  local pulls
  heads='[]'
  [ -n "$branch" ] || return 0
  pulls=$(gh_read gh api --paginate -X GET "repos/$GITHUB_REPOSITORY/pulls" -f state=open \
    -f head="$GITHUB_REPOSITORY_OWNER:$branch" -f per_page=100) ||
    refuse "the read of the open pull requests whose head is $branch failed"
  heads=$(jq -s -c --arg repository "$GITHUB_REPOSITORY" \
    '[.[][] | select(.head.repo.full_name == $repository) | .number]' <<<"$pulls")
}

# read_commit_heads: sets at_commit to the open pull requests, of any repository, whose head is the
# run's commit, as a JSON list of numbers: the commit's own pull requests, then, when they keep
# none, the open list (the header says why). Refuses when a read fails.
read_commit_heads() {
  local pulls
  pulls=$(gh_read gh api --paginate -X GET "repos/$GITHUB_REPOSITORY/commits/$GITHUB_SHA/pulls" -f per_page=100) ||
    refuse "the read of the pull requests of commit $GITHUB_SHA failed"
  at_commit=$(jq -s -c --arg sha "$GITHUB_SHA" \
    '[.[][] | select(.state == "open" and .head.sha == $sha) | .number]' <<<"$pulls")
  [ "$at_commit" = '[]' ] || return 0
  pulls=$(gh_read gh api --paginate -X GET "repos/$GITHUB_REPOSITORY/pulls" -f state=open -f per_page=100 \
    --jq '.[] | {number, sha: .head.sha}') ||
    refuse "the read of the open pull requests, for those whose head is commit $GITHUB_SHA, failed"
  at_commit=$(jq -s -c --arg sha "$GITHUB_SHA" '[.[] | select(.sha == $sha) | .number]' <<<"$pulls")
}

deep=''
[ "$FORMAL_MODELS_DEEP" != true ] || deep=true

if [ "$GITHUB_REF" = refs/heads/main ]; then
  unread=$(given)
  if [ -n "$deep" ]; then
    put dispatch_mode deep
    finish
    [ -z "$unread" ] ||
      echo "::notice title=ci request::a deep dispatch of refs/heads/main plans $deep_job alone, so these inputs are not read: $unread"
    echo "formal-models-deep on refs/heads/main: mode deep, $deep_job alone"
    exit 0
  fi
  put dispatch_mode all
  finish
  [ -z "$unread" ] ||
    echo "::notice title=ci request::a dispatch of refs/heads/main plans every source job, so these inputs are not read: $unread"
  echo "a dispatch of refs/heads/main: mode all"
  exit 0
fi

if [ -n "$deep" ]; then
  [ -z "$TWO_BUILDS_PREVIOUS" ] ||
    refuse "formal-models-deep and two-builds-previous are both named: a deep run is a request of $deep_job alone, and the release comparison plans dispatch-two-builds alone"
  [ -n "$branch" ] || refuse "formal-models-deep off refs/heads/main runs on a branch, and $GITHUB_REF is no branch"
  if [ "$JOB" != "$deep_job" ]; then
    named="no job"
    [ -z "$JOB" ] || named="job $JOB"
    refuse "formal-models-deep off refs/heads/main is a request of job $deep_job, and this dispatch names $named"
  fi
fi

if [ -n "$TWO_BUILDS_PREVIOUS" ] && [ -z "$JOB" ]; then
  read_branch_heads
  [ "$heads" = '[]' ] ||
    refuse "$branch is the head of open pull request $(numbered "$heads"), and the release comparison (two-builds-previous) runs at no pull request's head: dispatch it on the release's tag"
  read_commit_heads
  [ "$at_commit" = '[]' ] ||
    refuse "commit $GITHUB_SHA is the head of open pull request $(numbered "$at_commit"), and the release comparison (two-builds-previous) runs at no pull request's head: dispatch it on the release's tag"
  put dispatch_mode release
  finish
  echo "two-builds-previous names $(escaped "$TWO_BUILDS_PREVIOUS"): mode release, the release comparison"
  [ -z "$PULL_REQUEST$HEAD_SHA$ISSUE$CHECK" ] ||
    echo "::notice title=ci request::the release comparison names no job, so these values are not read: $(values)"
  exit 0
fi

# A source job is the part of a pattern set's from before its first slash. Read before any other
# test of the request, so a configuration file that cannot be read fails the step.
known=$(jq -r --arg job "$JOB" 'any(.configurations[].pattern_sets[].from; split("/")[0] == $job)' \
  .github/ci/configurations.json)

[ -n "$JOB" ] || refuse "no job is named: a dispatch of a branch or a tag names one source job in job"
[ -z "$TWO_BUILDS_PREVIOUS" ] ||
  refuse "job and two-builds-previous are both named: the release comparison names no job"
[ "$known" = true ] ||
  refuse "job $JOB is no source job: no pattern set of .github/ci/configurations.json comes from it"

[ -z "$PULL_REQUEST" ] || [[ $PULL_REQUEST =~ ^[123456789][0123456789]*$ ]] ||
  refuse "pull-request '$PULL_REQUEST' is not a positive integer"
[ -z "$HEAD_SHA" ] || [[ $HEAD_SHA =~ ^[0123456789abcdef]{40}$ ]] ||
  refuse "head-sha '$HEAD_SHA' is not 40 lower-case hexadecimal characters"
[ -z "$ISSUE" ] || [[ $ISSUE =~ ^[ABCDEFGHIJKLMNOPQRSTUVWXYZ][ABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789]{1,9}-[0123456789]+$ ]] ||
  refuse "issue '$ISSUE' is not a Dispatch issue key: an upper-case letter, 1 to 9 upper-case letters or digits, a hyphen and a number"

if [ -n "$HEAD_SHA" ]; then
  [ "$HEAD_SHA" = "$GITHUB_SHA" ] || refuse "head-sha $HEAD_SHA is not this run's commit $GITHUB_SHA"
  checkout=$(git rev-parse HEAD)
  [ "$HEAD_SHA" = "$checkout" ] || refuse "head-sha $HEAD_SHA is not the checked-out commit $checkout"
fi

read_branch_heads
if [ "$heads" != '[]' ]; then
  absent=$(missing)
  [ -z "$absent" ] ||
    refuse "$branch is the head of open pull request $(numbered "$heads"), so a request names pull-request, head-sha, issue and check: this one names no $absent"
elif [ -n "$PULL_REQUEST" ]; then
  refuse "$GITHUB_REF is the head of no open pull request of $GITHUB_REPOSITORY, and the request names pull-request #$PULL_REQUEST"
else
  read_commit_heads
  [ "$at_commit" = '[]' ] ||
    refuse "commit $GITHUB_SHA is the head of open pull request $(numbered "$at_commit"), so a request names pull-request, head-sha, issue and check: this one names no $(missing)"
fi

if [ -n "$PULL_REQUEST" ]; then
  pull=$(gh_read gh api "repos/$GITHUB_REPOSITORY/pulls/$PULL_REQUEST") ||
    refuse "the read of pull request #$PULL_REQUEST failed"
  # Joined by the unit separator, which no field holds and which read does not run together.
  pull_fields=$(jq -r '[.state, .head.ref, .head.repo.full_name, .head.sha] | map(. // "" | tostring) | join("\u001f")' \
    <<<"$pull")
  IFS=$'\x1f' read -r state ref repository sha <<<"$pull_fields"
  [ "$state" = open ] || refuse "pull request #$PULL_REQUEST is $state, not open"
  [ "$ref" = "$branch" ] || refuse "pull request #$PULL_REQUEST's head branch is $ref, not $branch"
  [ "$repository" = "$GITHUB_REPOSITORY" ] ||
    refuse "pull request #$PULL_REQUEST comes from $repository, not $GITHUB_REPOSITORY"
  [ "$sha" = "$GITHUB_SHA" ] || refuse "pull request #$PULL_REQUEST's head is $sha, not this run's commit $GITHUB_SHA"
fi

if [ -n "$deep" ]; then
  put dispatch_mode deep
  put requested_job "$deep_job"
  finish
  echo "::notice title=ci request::accepted the deep run of job=$deep_job $(values)"
  exit 0
fi
put dispatch_mode request
put requested_job "$JOB"
finish
echo "::notice title=ci request::accepted job=$(escaped "$JOB") $(values)"
