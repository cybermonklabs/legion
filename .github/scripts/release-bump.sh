#!/usr/bin/env bash
# Computes the next release version from conventional commits, shared by the
# release workflows.
#
# Usage: release-bump.sh <prev-version> <range> [--patch-path <path>]... [-- <paths...>]
#
# Prints exactly one token:
#   X.Y.Z  next version, when a version-bumping commit exists in the range
#   none   commits exist in the range but none bump the version
#   empty  no commits touch the given paths in the range
#
# A git read that fails prints no token: it is an exit other than 0, never an
# answer of none or empty, which would skip a release.
#
# Both commit subjects and bodies are classified, and a "BREAKING CHANGE:"
# footer in a body bumps the major version, per the conventional-commits spec.
# This repository's own squash settings decide a squash merge's message:
# {"squash_merge_commit_title":"PR_TITLE","squash_merge_commit_message":"BLANK"}
# (gh api repos/cybermonklabs/legion, read 2026-11-06), so the subject is the
# pull request's title with its number, and the body holds nothing but the
# "Co-authored-by:" lines GitHub adds, one for each author of the branch's
# commits, the squash commit's own author included (e00cfac3b, pull request
# #2851, has one author and carries one line; eb69b0a75, #2823, carries two).
# No release classifies such a line, so the title is the only text a release
# reads from a squash merge: a "type!:" title still bumps the major version,
# and a "BREAKING CHANGE:" footer written only in a branch commit body never
# reaches main. This script also reads ranges of plain commits, whose subjects
# and bodies are classified as above.
#
# --patch-path <path> (repeatable) names a path whose commits bump at least the
# patch version whatever their type: a path the package ships as runtime rather
# than documentation, such as skills/, which the plugins copy into their
# tarballs, so a docs: commit there still releases. A feat: or breaking commit
# there bumps minor or major as anywhere else. Each --patch-path must also be one
# of <paths>, since only commits touching <paths> are read.
#
# <prev-version> must be a plain X.Y.Z, each field a number without leading
# zeros, which the arithmetic below would read as octal. It comes from a release
# tag's name, which anyone who can push a tag chooses, so anything else is
# refused: exit 2, with an ::error:: naming the value and the range.
set -euo pipefail

# Credentialed jobs run this script through release-push.sh, which admits no new repository file,
# so it calls the step's writer itself; with no token file it prints the plain command, escaped as
# ci-log-command escapes it.
bump_error() {
  local message=$1
  if [ -n "${CI_LOG_STEP_TOKEN_FILE:-}" ]; then
    case ${CI_LOG_STEP_WRITER:-} in
      /*) ;;
      *) printf '%s\n' 'release-bump.sh: CI_LOG_STEP_WRITER must name an absolute executable' >&2; return 1 ;;
    esac
    if [ ! -f "$CI_LOG_STEP_WRITER" ] || [ ! -x "$CI_LOG_STEP_WRITER" ]; then
      printf 'release-bump.sh: CI_LOG_STEP_WRITER=%s is not executable\n' "$CI_LOG_STEP_WRITER" >&2
      return 1
    fi
    printf '%s' "$message" | "$CI_LOG_STEP_WRITER" error
    return
  fi
  message=${message//'%'/%25}
  message=${message//$'\r'/%0D}
  printf '::error::%s\n' "${message//$'\n'/%0A}" >&2
}

usage='usage: release-bump.sh <prev-version> <range> [--patch-path <path>]... [-- <paths...>]'
prev_version=${1:?$usage}
range=${2:?commit range (e.g. tag..HEAD, or HEAD for full history)}
if ! [[ $prev_version =~ ^(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)$ ]]; then
  printf -v shown_version '%q' "$prev_version"
  printf -v shown_range '%q' "$range"
  bump_error "release-bump.sh: previous version $shown_version (range $shown_range) is not a plain X.Y.Z version; refusing it" || exit "$?"
  exit 2
fi
shift 2

patch_paths=()
while [ $# -gt 0 ] && [ "$1" != "--" ]; do
  case $1 in
    --patch-path)
      if [ $# -lt 2 ] || [ -z "$2" ] || [ "$2" = "--" ]; then
        echo "release-bump.sh: --patch-path needs a path; $usage" >&2
        exit 2
      fi
      patch_paths+=("$2")
      shift 2
      ;;
    *) echo "release-bump.sh: unknown argument '$1'; $usage" >&2; exit 2 ;;
  esac
done
for patch_path in "${patch_paths[@]}"; do
  if [ $# -gt 1 ] && ! grep -qxF -- "$patch_path" <<< "$(printf '%s\n' "${@:2}")"; then
    echo "release-bump.sh: --patch-path $patch_path is not one of the paths after --, so no commit touching it is read" >&2
    exit 2
  fi
done

# Whether a commit in the range touches the paths is read from the commits git lists, never from
# their messages: a commit whose message is empty, or whitespace alone, still touches them. Each
# read is a plain assignment, so a log git fails to make fails the script.
touching=$(git rev-list -n 1 "$range" "$@")
if [ -z "$touching" ]; then
  echo "empty"
  exit 0
fi
messages=$(git log "$range" --format='%s%n%b' "$@" | sed -E 's/^[*-] +//')

bump=none
while IFS= read -r msg; do
  if grep -qE '^[a-z]+(\(.+\))?!:|^BREAKING[- ]CHANGE:' <<< "$msg"; then
    bump=major
    break
  elif grep -qE '^feat(\(.+\))?:' <<< "$msg"; then
    bump=minor
  elif grep -qE '^(fix|refactor|perf)(\(.+\))?:' <<< "$msg"; then
    [ "$bump" = none ] && bump="patch"
  fi
done <<< "$messages"

# A commit touching a --patch-path bumps the patch version. git's status is
# read: a log it fails to make is no "no such commit", which would print none
# and skip the release.
if [ "$bump" = none ] && [ ${#patch_paths[@]} -gt 0 ]; then
  patch_commit=$(git log -1 "$range" --format=%H -- "${patch_paths[@]}") || {
    bump_error "release-bump.sh: reading the commits in $range that touch a --patch-path failed, so whether one bumps the patch version is unknown; refusing to answer none" || exit "$?"
    exit 1
  }
  [ -z "$patch_commit" ] || bump="patch"
fi

if [ "$bump" = none ]; then
  echo "none"
  exit 0
fi

IFS='.' read -r major minor patch <<< "$prev_version"
case "$bump" in
  major) major=$((major + 1)); minor=0; patch=0 ;;
  minor) minor=$((minor + 1)); patch=0 ;;
  patch) patch=$((patch + 1)) ;;
esac
echo "${major}.${minor}.${patch}"
