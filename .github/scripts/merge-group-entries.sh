#!/usr/bin/env bash
# merge-group-entries.sh <number>|--staging: the pull requests a merge group or staging run lands,
# one line each, oldest first, as `<sha> <number>`: a squash commit of the range and the pull
# request whose number its subject ends with. It is the one reader of that range:
# .github/scripts/find-pr-payload.sh hands check-pr-text.sh the payload of each, for
# `.github/workflows/ci.yaml#pr-title` job, and the merge bot's runtime test
# (packages/envoy/cmd/dispatch/merge_bot_runtime_test.go) reads a staging run's range with
# --staging.
#
# The range runs from the comparison base to the head. The queue builds each group on the head of
# the group ahead, so a merge group's range includes every entry ahead that has not merged yet.
# A staging's range does too, since a staging is built on main or on the staged commit of the
# group chained ahead of it. The base is what
# .github/scripts/edited-migrations-base.sh prints. That script fetches nothing: it reads the
# history of the repository this script runs in, which holds HEAD's whole history and main's at
# refs/remotes/origin/main, and refuses a shallow one. In CI that repository is the job's checkout
# after the step that runs .github/scripts/fetch-main-history.sh. The run is bounded at
# `base_seconds` (below), the bound of ci.yaml's base step: it bounds git's reads of that history,
# all of them in the repository's own object store, since the base script reads with lazy fetching
# off, so a read that hangs leaves the job the rest of its time.
# Main's queue squashes each pull request into one commit whose subject ends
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
#   --staging          instead of <number>, for the merge bot's staging push.
#   GITHUB_EVENT_NAME  merge_group, or push with --staging.
#   GITHUB_REF         with --staging: the merge bot's refs/heads/automation/merge-bot/ branch.
#   GITHUB_SHA         the group or staging head. The repository's HEAD must be this commit, since
#                      the base script reads HEAD.
#
# Stdout holds the lines and nothing else. Every message goes to stderr: the base script's lines as
# they come, and each refusal as an ::error:: line, which names a commit by its sha alone, never by
# its subject, which is pull request text. It exits 0 with the lines; 1, after an ::error:: line
# that says which, for an invalid event or staging input, an unset or empty GITHUB_SHA, an empty
# range, a commit without a pull request, a merge group missing its named pull request, a base
# script that failed or ran past `base_seconds`, or a git that could not list the range; and 2
# for a call that names neither a number nor --staging.
#
# Run inside the repository whose HEAD is the group or staging head:
#   .github/scripts/merge-group-entries.sh <number>|--staging
# Its tests are in find-pr-payload.test.sh, beside those of that caller, whose fixture origin and
# checkout they share.
. "$(dirname "${BASH_SOURCE[0]}")/ci-log-command.sh" || exit "$?"
set -euo pipefail
shopt -s inherit_errexit
script_dir=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)

if [ $# -ne 1 ] || { [ "$1" != --staging ] && ! [[ $1 =~ ^[0-9]+$ ]]; }; then
  { printf '%s' 'usage: merge-group-entries.sh <number>|--staging' | ci_log_command error || exit "$?"; }
  exit 2
fi
number=$1
if [ "$number" = --staging ]; then
  if [ "${GITHUB_EVENT_NAME:-}" != push ] || [[ ${GITHUB_REF:-} != refs/heads/automation/merge-bot/* ]]; then
    { printf '%s' "--staging requires a push of the merge bot's staging branch (refs/heads/automation/merge-bot/)" | ci_log_command error || exit "$?"; }
    exit 1
  fi
  group="the merge bot staging ${GITHUB_REF}"
elif [ "${GITHUB_EVENT_NAME:-}" != merge_group ]; then
  { printf '%s' "merge-group-entries.sh reads a merge group's range, and a ${GITHUB_EVENT_NAME:-} run has none" | ci_log_command error || exit "$?"; }
  exit 1
else
  group="the merge group of #$number"
fi
if [ -z "${GITHUB_SHA:-}" ]; then
  { printf '%s' "GITHUB_SHA must name the head of $group, the commit its range ends at" | ci_log_command error || exit "$?"; }
  exit 1
fi
head=$GITHUB_SHA

# The base script's lines go to stderr as they come.
base_seconds=180
status=0
base=$(timeout -k 5 "$base_seconds" "$script_dir/edited-migrations-base.sh") || status=$?
if [ "$status" -eq 124 ] || [ "$status" -eq 137 ]; then
  { printf '%s' "edited-migrations-base.sh did not find main's commit under $group within its bound of $base_seconds s (exit $status), so which pull requests the group lands is unknown" | ci_log_command error || exit "$?"; }
  exit 1
fi
if [ "$status" -ne 0 ]; then
  { printf '%s' "edited-migrations-base.sh exited $status, so main's commit under $group, and which pull requests the group lands, is unknown; its lines are above" | ci_log_command error || exit "$?"; }
  exit 1
fi

if ! log=$(git log --reverse --format='%H %s' "$base..$head"); then
  { printf '%s' "git could not list the commits of $group from main's commit under it, $base, to its head $head" | ci_log_command error || exit "$?"; }
  exit 1
fi
if [ -z "$log" ]; then
  { printf '%s' "$group holds no commit between main's commit under it, $base, and its head $head" | ci_log_command error || exit "$?"; }
  exit 1
fi
squash='\(#([0-9]+)\)$'
entries=()
numbers=()
while read -r sha subject; do
  if ! [[ $subject =~ $squash ]]; then
    { printf '%s' "commit $sha of $group names no pull request: main's queue squashes each pull request into a commit whose subject ends with (#<number>), so which pull requests the group lands is unknown" | ci_log_command error || exit "$?"; }
    exit 1
  fi
  numbers+=("${BASH_REMATCH[1]}")
  entries+=("$sha ${BASH_REMATCH[1]}")
done <<<"$log"
if [ "$number" != --staging ] && [[ " ${numbers[*]} " != *" $number "* ]]; then
  { printf '%s' "the commits of $group name ${numbers[*]/#/#} and not #$number, the pull request its branch names" | ci_log_command error || exit "$?"; }
  exit 1
fi
printf '%s\n' "${entries[@]}"
