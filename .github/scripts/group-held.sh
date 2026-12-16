#!/usr/bin/env bash
# group-held: whether the merge queue still holds the group this run of ci.yaml tests. The steps
# that run it stop a removed group's work before it starts and withhold its verdict, while the
# tests it already runs finish and reach the remote cache (.github/ci-notes/group-held.md).
#
# A merge-group run tests the head of its gh-readonly-queue branch; the merge bot's dispatch and a
# named replacement dispatch on such a branch test its head too, and the train's run (a
# workflow_dispatch of a refs/heads/force-march/ ref) the head of its branch. The queue keeps a
# group's branch at the group's head while it holds the group, and deletes the branch when the
# group leaves it: merged, replaced by a newer group of the same pull request, or removed. Any
# other run tests no such branch: the script says so and exits 0.
#
# It reads the branch and the remote's HEAD (`git ls-remote` of
# $GITHUB_SERVER_URL/$GITHUB_REPOSITORY.git). It exits 0, held, when a read shows the branch at
# this run's head (GITHUB_SHA). It finds the group gone only on a confirmed change: two reads,
# GROUP_HELD_PAUSE_SECONDS apart (10 when unset), both made, both listing HEAD, and both showing
# the branch absent or at another commit, so a branch the queue deletes and makes again within
# seconds is not read as gone. A read that fails, or lists no HEAD, saw nothing.
#
# A group that merged is held too: its run tested the tree that landed, and its ci-ok is what the
# queue merged it on (with HEADGREEN grouping, a later group's pass merges every group ahead of it,
# so a group can merge while its own run still runs). After a confirmed change, one compare of this
# run's head with the base branch's tip (GitHub's REST compare, through curl with GH_TOKEN, which
# needs contents: read) counts the group merged when it answers identical or ahead: the base is the
# head, or holds it. The base is the queue branch's <base>, and main for the train. A compare that
# fails, or answers no status, saw nothing.
#
# Without an argument (the step of targets, of pr-title, of private-names and of each test leg),
# gone prints an ::error:: and exits 1, which ends the job at that step: its later steps skip, and
# its always() and post steps (the remote cache drain among them) run. A read or a compare that saw
# nothing lets the job go on, with a ::warning:: naming it: stopping a group the queue still holds
# would fail its check and take it out of the queue.
#
# With --withhold (ci-ok's step, right before it judges), a verdict needs a read that shows the
# branch at this run's head, or a compare that shows the base holds it: a read or a compare that saw
# nothing is made again, up to GROUP_HELD_VERDICT_READS times (4 when unset)
# GROUP_HELD_PAUSE_SECONDS apart, and one that never sees exits 1 UNKNOWN, so ci-ok fails and posts
# no pass. Gone force-cancels this run (GITHUB_RUN_ID, with GH_TOKEN, which
# needs actions: write) and waits, up to GROUP_HELD_WAIT_SECONDS (300 when unset), for GitHub to
# end the job. ci-ok needs every other job, so they have all ended by then: the force-cancel ends
# ci-ok alone, its check run concludes cancelled, with no verdict, and the run concludes cancelled.
# A refused force-cancel, or a job still running at the wait's end, exits 1, so ci-ok fails and
# still posts no pass. The judge step after it reads no branch, so a group the queue lets go in the
# seconds between the two steps still gets its verdict, on a head no group of the queue holds.
#
# Inputs: GITHUB_EVENT_NAME, GITHUB_REF, GITHUB_SHA, GITHUB_SERVER_URL, GITHUB_API_URL and
# GITHUB_REPOSITORY, as the runner sets them, GH_TOKEN, and GITHUB_RUN_ID for --withhold.
# Its harness is //.github/scripts:group_held_test.
#
# Usage: .github/scripts/group-held.sh [--withhold]
set -euo pipefail

withhold=false
case "${1:-}:$#" in
  :0) ;;
  --withhold:1) withhold=true ;;
  *)
    echo "::error::usage: group-held.sh [--withhold]" >&2
    exit 2
    ;;
esac

event=${GITHUB_EVENT_NAME:?GITHUB_EVENT_NAME must name the event}
ref=${GITHUB_REF:?GITHUB_REF must name the ref the run is of}
head=${GITHUB_SHA:?GITHUB_SHA must name the run head}
pause=${GROUP_HELD_PAUSE_SECONDS:-10}
case "$event:$ref" in
  merge_group:refs/heads/gh-readonly-queue/* | workflow_dispatch:refs/heads/gh-readonly-queue/* | \
    workflow_dispatch:refs/heads/force-march/*)
    branch=${ref#refs/heads/}
    case $branch in
      gh-readonly-queue/*)
        base=${branch#gh-readonly-queue/}
        base=${base%/pr-*}
        ;;
      *) base=main ;;
    esac
    ;;
  *)
    echo "group-held: this run ($event of $ref) tests no queue group, so there is nothing to check"
    exit 0
    ;;
esac
remote="${GITHUB_SERVER_URL:-https://github.com}/${GITHUB_REPOSITORY:?GITHUB_REPOSITORY must name the repository}.git"

# held <why>: the run goes on.
held() {
  echo "group-held: $1, so this run goes on"
  exit 0
}

# read_branch <which>: one read of the remote's HEAD and the branch, made from / so that no checkout
# around the step (the browser legs' container's, owned by another user) is read as its repository.
# Prints the branch's commit, or `absent`; returns 1, with a ::warning::, for a read that failed or
# listed no HEAD.
read_branch() {
  local out status=0 listed tip
  out=$(cd / && timeout 30 git ls-remote "$remote" HEAD "refs/heads/$branch" 2>&1) || status=$?
  if [ "$status" != 0 ]; then
    echo "::warning::group-held: the $1 read of $remote failed (exit $status): $(tail -n 1 <<<"$out")" >&2
    return 1
  fi
  listed=$(awk '$2 == "HEAD" { print $1 }' <<<"$out")
  if [ -z "$listed" ]; then
    echo "::warning::group-held: UNKNOWN: the $1 read of $remote listed no HEAD, so it saw nothing" >&2
    return 1
  fi
  tip=$(awk -v ref="refs/heads/$branch" '$2 == ref { print $1 }' <<<"$out")
  echo "${tip:-absent}"
}

# shown <read>: a read's answer as words.
shown() { if [ "$1" = absent ]; then echo "absent"; else echo "at $1"; fi; }

# contains: one compare of this run's head with the base's tip. Prints yes (identical or ahead: the
# base is the head, or holds it) or no (behind or diverged); returns 1, with a ::warning::, for a
# compare that failed or answered no status.
contains() {
  local out status=0 answer
  local -a auth=()
  [ -z "${GH_TOKEN:-}" ] || auth=(-H "Authorization: Bearer $GH_TOKEN")
  out=$(curl -fsS --max-time 30 "${auth[@]}" -H "Accept: application/vnd.github+json" \
    "${GITHUB_API_URL:-https://api.github.com}/repos/$GITHUB_REPOSITORY/compare/$head...$base?per_page=1" 2>&1) ||
    status=$?
  if [ "$status" != 0 ]; then
    echo "::warning::group-held: the compare of $head with $base failed (exit $status): $(tail -n 1 <<<"$out")" >&2
    return 1
  fi
  answer=$(jq -r '.status // empty' <<<"$out" 2>/dev/null) || answer=
  case $answer in
    identical | ahead) echo yes ;;
    behind | diverged) echo no ;;
    *)
      echo "::warning::group-held: UNKNOWN: the compare of $head with $base answered no status, so it saw nothing" >&2
      return 1
      ;;
  esac
}

# observed <what> <command>...: for --withhold, the command made again while it sees nothing, up
# to GROUP_HELD_VERDICT_READS times; exits 1 UNKNOWN when none saw.
observed() {
  local what=$1 tries=${GROUP_HELD_VERDICT_READS:-4} try=1 answer
  shift
  until answer=$("$@"); do
    if [ "$try" -ge "$tries" ]; then
      echo "::error::group-held: UNKNOWN: $try tries of $what, $pause s apart, saw nothing, so ci-ok posts no verdict for a group it cannot show the queue still holds" >&2
      exit 1
    fi
    try=$((try + 1))
    sleep "$pause"
  done
  echo "$answer"
}

if [ "$withhold" = true ]; then
  first=$(observed "the first read of $branch" read_branch first)
else
  first=$(read_branch first) || held "the first read of $branch saw nothing"
fi
[ "$first" != "$head" ] || held "$branch is at this run's head $head"
sleep "$pause"
if [ "$withhold" = true ]; then
  second=$(observed "the second read of $branch" read_branch second)
else
  second=$(read_branch second) || held "the second read of $branch saw nothing"
fi
[ "$second" != "$head" ] || held "$branch is at this run's head $head again at the second read"

if [ "$withhold" = true ]; then
  merged=$(observed "the compare of $head with $base" contains)
else
  merged=$(contains) || held "the compare of $head with $base saw nothing"
fi
[ "$merged" != yes ] || held "$branch is gone and $base holds this run's head $head: the group merged"

what="the merge queue no longer holds this run's group: $branch was $(shown "$first"), and $pause s later $(shown "$second"), where this run's head is $head"
if [ "$withhold" = false ]; then
  echo "::error::$what. This job starts no more work for it; what the run's legs finished is in the remote cache."
  exit 1
fi

echo "group-held: $what. ci-ok withholds the verdict: it force-cancels this run, every other job of which has ended, so its check run concludes cancelled, with no verdict."
if ! gh api --silent --method POST "repos/$GITHUB_REPOSITORY/actions/runs/${GITHUB_RUN_ID:?GITHUB_RUN_ID must name this run}/force-cancel"; then
  echo "::error::group-held: GitHub refused the force-cancel of run $GITHUB_RUN_ID, so ci-ok fails rather than judge a group the queue no longer holds" >&2
  exit 1
fi
sleep "${GROUP_HELD_WAIT_SECONDS:-300}"
echo "::error::group-held: run $GITHUB_RUN_ID still runs ${GROUP_HELD_WAIT_SECONDS:-300} s after GitHub accepted its force-cancel, so ci-ok fails rather than judge a group the queue no longer holds" >&2
exit 1
