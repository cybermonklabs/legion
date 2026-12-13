#!/usr/bin/env bash
# merge-group-entries.sh <number>|--staging: the pull requests a merge group or staging lands, one
# line each, oldest first, as `<sha> <number>`: a squash commit of the range and the pull request
# whose number its subject ends with. It is the one reader of that range:
# .github/scripts/priority-conflicts.sh holds every pull request of it to the priority pull
# requests, and .github/scripts/find-pr-payload.sh hands check-pr-text.sh the payload of each, for
# `.github/workflows/ci.yaml#pr-title` job.
#
# The range runs from main's commit under the group or staging to its head. The queue builds each
# group on the head of the group ahead of it, so the range holds the group's own pull request and
# every entry ahead of it that has not merged yet, which the queue lands with this group when this
# group passes (.github/ci-notes/ci.md#the-commit-a-change-is-measured-against). Main's commit
# under the group or staging is what .github/scripts/edited-migrations-base.sh prints after it
# fetches main into the repository. That run is bounded at `base_seconds` (below), the bound of
# ci.yaml's base step, so a fetch that hangs fails the caller's check by name and leaves its job
# the rest of its time. Main's queue squashes each pull request into one commit whose subject ends
# with ` (#<number>)`, so each commit of the range names its pull request there, and the queue
# builds a group as one line of those commits, so the oldest one's parent is main's commit under
# the group.
#
# Three ranges are refused rather than guessed at, since a check of the wrong pull requests would
# judge somebody else's change: one that holds no commit, one with a commit whose subject names no
# pull request, and one that does not hold <number>, the pull request the group's branch names.
# A staging has no queue branch naming a member, so --staging omits the third check.
#
# Its inputs:
#   <number>           the pull request the group's branch (merge_group.head_ref) names, which each
#                      caller reads first, so that it refuses a branch that names none before any
#                      read.
#   --staging          instead of <number>, for a push of a merge bot staging ref.
#   GITHUB_EVENT_NAME  merge_group, or push with --staging; other events are refused.
#   GITHUB_REF         the staging ref, required with --staging.
#   GITHUB_SHA         the group or staging head. The repository's HEAD must be this commit, since the base
#                      script reads HEAD: the checkout's is, and priority-conflicts.sh points the
#                      HEAD of the repository it fetched at it.
#
# Stdout holds the lines and nothing else. Every message goes to stderr: the base script's lines as
# they come, and each refusal as an ::error:: line, which names a commit by its sha alone, never by
# its subject, which is pull request text. It exits 0 with the lines; 1, after an ::error:: line
# that says which, for an invalid event or staging ref, for a GITHUB_SHA that is unset or empty,
# for each of the three ranges above, for a base script that failed or ran past `base_seconds`,
# and for a git that could not list the range; and 2, after an ::error:: line, for a call that
# names neither one number nor --staging.
#
# Run inside the repository whose HEAD is the group or staging head:
#   .github/scripts/merge-group-entries.sh <number>|--staging
# Its tests are in find-pr-payload.test.sh, beside those of that caller, whose fixture origin and
# checkout they share; priority-conflicts.test.sh runs it through its own caller.
set -euo pipefail
shopt -s inherit_errexit
script_dir=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)

if [ $# -ne 1 ] || { [ "$1" != --staging ] && ! [[ $1 =~ ^[0-9]+$ ]]; }; then
  echo "::error::usage: merge-group-entries.sh <number>|--staging" >&2
  exit 2
fi
number=$1
if [ "$number" = --staging ]; then
  uuid_v7='[0-9a-f]{8}-[0-9a-f]{4}-7[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}'
  staging_ref="^refs/heads/automation/merge-bot/${uuid_v7}/[1-9][0-9]*$"
  if [ "${GITHUB_EVENT_NAME:-}" != push ] || ! [[ ${GITHUB_REF:-} =~ $staging_ref ]]; then
    echo "::error::--staging requires a push of a merge bot staging ref" >&2
    exit 1
  fi
  group="the merge bot staging $GITHUB_REF"
elif [ "${GITHUB_EVENT_NAME:-}" != merge_group ]; then
  echo "::error::merge-group-entries.sh reads a merge group's range, and a ${GITHUB_EVENT_NAME:-} run has none" >&2
  exit 1
else
  group="the merge group of #$number"
fi
if [ -z "${GITHUB_SHA:-}" ]; then
  echo "::error::GITHUB_SHA must name the head of $group, the commit its range ends at" >&2
  exit 1
fi
head=$GITHUB_SHA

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
if [ "$number" != --staging ] && [[ " ${numbers[*]} " != *" $number "* ]]; then
  echo "::error::the commits of $group name ${numbers[*]/#/#} and not #$number, the pull request its branch names" >&2
  exit 1
fi
printf '%s\n' "${entries[@]}"
