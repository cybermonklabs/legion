#!/usr/bin/env bash
set -euo pipefail
shopt -s inherit_errexit
script_dir=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)

if [ $# -ne 1 ] || { [ "$1" != --staging ] && ! [[ $1 =~ ^[0-9]+$ ]]; }; then
  echo "::error::usage: merge-group-entries.sh <number>|--staging" >&2
  exit 2
fi
number=$1
if [ "$number" = --staging ]; then
  if [ "${GITHUB_EVENT_NAME:-}" != push ] || [[ ${GITHUB_REF:-} != refs/heads/automation/merge-bot/* ]]; then
    echo "::error::--staging requires a push of the merge bot's staging branch (refs/heads/automation/merge-bot/)" >&2
    exit 1
  fi
  group="the merge bot staging ${GITHUB_REF}"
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
