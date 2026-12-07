#!/usr/bin/env bash
# merge-group-entries.sh <number>: the pull requests a merge group lands, one line each, oldest
# first, as `<sha> <number>`: a squash commit of the group's range and the pull request whose
# number its subject ends with. It is the one reader of that range:
# .github/scripts/priority-conflicts.sh holds every pull request of it to the priority pull
# requests, and .github/scripts/find-pr-payload.sh hands check-pr-text.sh the payload of each, for
# `.github/workflows/ci.yaml#pr-title` job.
#
# The range runs from main's commit under the group to the group's head. The queue builds each
# group on the head of the group ahead of it, so the range holds the group's own pull request and
# every entry ahead of it that has not merged yet, which the queue lands with this group when this
# group passes (.github/ci-notes/ci.md#the-commit-a-change-is-measured-against). Main's commit
# under the group is what .github/scripts/edited-migrations-base.sh prints for a merge group, after
# it fetches main into the repository, and for the merge queue's replacement run of a group, the
# base that group recorded, which it fetches with the history up to the group's head and never
# finds again. That run is bounded at `base_seconds` (below), 180 seconds, so a fetch that hangs
# fails the caller's check by name and leaves its job the rest of its time.
# Main's queue squashes each pull request into one commit whose subject ends
# with ` (#<number>)`, so each commit of the range names its pull request there, and the queue
# builds a group as one line of those commits, so the oldest one's parent is main's commit under
# the group.
#
# Three ranges are refused rather than guessed at, since a check of the wrong pull requests would
# judge somebody else's change: one that holds no commit, one with a commit whose subject names no
# pull request, and one that does not hold <number>, the pull request the group's branch names.
#
# Its inputs:
#   <number>           the pull request the group's branch (merge_group.head_ref) names, which each
#                      caller reads first, so that it refuses a branch that names none before any
#                      read.
#   GITHUB_EVENT_NAME  merge_group, or workflow_dispatch on the merge queue's replacement run of a
#                      group, whose step sets REPLACES_RUN and MERGE_GROUP_BASE from the outputs of
#                      the replacement ci-replacement.sh accepted (edited-migrations-base.sh's
#                      header): its range is that group's. Any other event has no such range, and
#                      is refused.
#   GITHUB_SHA         the group's head. The repository's HEAD must be this commit, since the base
#                      script reads HEAD: the checkout's is, and priority-conflicts.sh points the
#                      HEAD of the repository it fetched at it.
#
# Stdout holds the lines and nothing else. Every message goes to stderr: the base script's lines as
# they come, and each refusal as an ::error:: line, which names a commit by its sha alone, never by
# its subject, which is pull request text. It exits 0 with the lines; 1, after an ::error:: line
# that says which, for an event that is neither a merge group nor its replacement run, for a
# GITHUB_SHA that is unset or empty, for each of the three ranges above, for a base script that
# failed or ran past `base_seconds`, and for a git that could not list the range; and 2, after an
# ::error:: line, for a call that names no one number.
#
# Run inside the repository whose HEAD is the group's head:
#   .github/scripts/merge-group-entries.sh <number>
# Its tests are in find-pr-payload.test.sh, beside those of that caller, whose fixture origin and
# checkout they share; priority-conflicts.test.sh runs it through its own caller.
set -euo pipefail
shopt -s inherit_errexit
script_dir=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)

if [ $# -ne 1 ] || ! [[ $1 =~ ^[0-9]+$ ]]; then
  echo "::error::usage: merge-group-entries.sh <number>, the pull request the merge group's branch names" >&2
  exit 2
fi
number=$1
if [ "${GITHUB_EVENT_NAME:-}" != merge_group ] &&
  ! { [ "${GITHUB_EVENT_NAME:-}" = workflow_dispatch ] && [ -n "${REPLACES_RUN:-}" ]; }; then
  echo "::error::merge-group-entries.sh reads a merge group's range, and a ${GITHUB_EVENT_NAME:-} run has none" >&2
  exit 1
fi
if [ -z "${GITHUB_SHA:-}" ]; then
  echo "::error::GITHUB_SHA must name the head of the merge group of #$number, the commit its range ends at" >&2
  exit 1
fi
head=$GITHUB_SHA
group="the merge group of #$number"

# The base script's lines go to stderr as they come.
base_seconds=180
status=0
base=$(timeout -k 5 "$base_seconds" "$script_dir/edited-migrations-base.sh") || status=$?
if [ "$status" -eq 124 ] || [ "$status" -eq 137 ]; then
  echo "::error::edited-migrations-base.sh did not find main's commit under $group within its bound of $base_seconds s (exit $status), so which pull requests the group lands is unknown" >&2
  exit 1
fi
if [ "$status" -ne 0 ]; then
  echo "::error::edited-migrations-base.sh exited $status, so main's commit under $group, and which pull requests the group lands, is unknown; its lines are above" >&2
  exit 1
fi

if ! log=$(git log --reverse --format='%H %s' "$base..$head"); then
  echo "::error::git could not list the commits of $group from main's commit under it, $base, to its head $head" >&2
  exit 1
fi
if [ -z "$log" ]; then
  echo "::error::$group holds no commit between main's commit under it, $base, and its head $head" >&2
  exit 1
fi
squash='\(#([0-9]+)\)$'
entries=()
numbers=()
while read -r sha subject; do
  if ! [[ $subject =~ $squash ]]; then
    echo "::error::commit $sha of $group names no pull request: main's queue squashes each pull request into a commit whose subject ends with (#<number>), so which pull requests the group lands is unknown" >&2
    exit 1
  fi
  numbers+=("${BASH_REMATCH[1]}")
  entries+=("$sha ${BASH_REMATCH[1]}")
done <<<"$log"
if [[ " ${numbers[*]} " != *" $number "* ]]; then
  echo "::error::the commits of $group name ${numbers[*]/#/#} and not #$number, the pull request its branch names" >&2
  exit 1
fi
printf '%s\n' "${entries[@]}"
