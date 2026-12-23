#!/usr/bin/env bash
# Standalone clone-gate history selector for runs that do not supply a comparison base.
# Reads Git history from the checkout and writes only the base SHA, or CI_COMPARISON_KIND=none
# for a local invocation with no event. It refuses a shallow checkout instead of fetching.
#
# For a pull request the branch's merge commit supplies its first parent; a staging push or
# a merge group uses the merge base with origin/main. A dispatch can name MIGRATION_BASE,
# optionally checked with --require-ancestor. A dispatch of main without that input fails.
#
# Usage: bazel/edited-migrations-base.sh [--require-ancestor]
set -euo pipefail
shopt -s inherit_errexit

case "$#:${1:-}" in
  0:|1:--require-ancestor) ;;
  *) echo "usage: edited-migrations-base.sh [--require-ancestor]" >&2; exit 2 ;;
esac
if [ -z "${GITHUB_EVENT_NAME:-}" ] && [ "${GITHUB_ACTIONS:-}" != true ]; then
  echo "edited-migrations base: none: this run is outside GitHub Actions and names no event, so it has no base (CI_COMPARISON_KIND=none)" >&2
  echo "CI_COMPARISON_KIND=none"
  exit 0
fi
event=${GITHUB_EVENT_NAME:?GITHUB_EVENT_NAME must name the event}
sha=${GITHUB_SHA:?GITHUB_SHA must name the commit the run checked out}
# Every git read below stays in the repository's own object store. The history step makes the
# checkout a partial clone of origin, where git would otherwise fetch from origin any commit it
# lacks the moment a read names it, so a migration-base off HEAD's and main's history would be
# fetched and used rather than refused. Git honours GIT_NO_LAZY_FETCH from the 2024-04 security
# releases on (2.39.4, 2.43.4, 2.45.0 and Ubuntu's 2.43.0-1ubuntu7.x among them).
export GIT_NO_LAZY_FETCH=1

shallow=$(git rev-parse --is-shallow-repository)
if [ "$shallow" != false ]; then
  echo "::error::this repository is shallow (git rev-parse --is-shallow-repository printed '$shallow'), so its history ends at a cut and the base of $sha cannot be read from it: a job of ci.yaml runs bazel/fetch-main-history.sh after its checkout, which fetches HEAD's and main's whole history" >&2
  exit 2
fi

# is_ancestor <ancestor> <descendant> <what>: 0 when <ancestor> is an ancestor of <descendant>, 1
# when it is not; any other answer of git (128 for an object the repository lacks) prints an
# ::error:: naming <what> and exits 2.
is_ancestor() {
  local status
  if git merge-base --is-ancestor "$1" "$2"; then
    return 0
  else
    status=$?
  fi
  [ "$status" -eq 1 ] && return 1
  echo "::error::git could not read whether $3 $1 is an ancestor of $2 (git merge-base --is-ancestor exited $status); git's message is above" >&2
  exit 2
}

staging_push=false
if [ "$event" = push ] && [[ ${GITHUB_REF:-} == refs/heads/automation/merge-bot/* ]]; then
  staging_push=true
fi
if [ "$event" != workflow_dispatch ] && [ "$event" != merge_group ] && [ "$staging_push" = false ]; then
  if ! base=$(git rev-parse --verify --quiet 'HEAD^1^{commit}'); then
    echo "::error::HEAD $sha, the commit this $event run checked out, has no first parent this repository holds, so it has no base" >&2
    exit 2
  fi
  echo "edited-migrations base: $base, the first parent of $sha, the commit this $event run checked out" >&2
  echo "$base"
  exit 0
fi

# Merge groups, the merge bot's staging pushes, and branch dispatches without migration-base take
# the merge base of HEAD with main below; run, why and remedy name the run in its messages.
if [ "$event" = merge_group ]; then
  run="this merge_group run"
  why="a merge group lands onto main, and from there it checks every entry ahead of it in the queue too"
  remedy=
elif [ "$staging_push" = true ]; then
  run="this push of the merge bot's $GITHUB_REF"
  why="a staging is a merge group of the bot's: it lands onto main, and from there it checks every group chained ahead of it too"
  remedy=
else
  ref=${GITHUB_REF:?GITHUB_REF must name the ref the run was started on}
  run="this workflow_dispatch run on $ref"
  why="$run names no migration-base, and a branch lands onto main"
  remedy="; name one with -f migration-base=<commit>"
fi
if [ "$event" = workflow_dispatch ] && [ -n "${MIGRATION_BASE:-}" ] &&
  ! git rev-parse --verify --quiet --end-of-options "$MIGRATION_BASE^{commit}" > /dev/null; then
  echo "::error::migration-base $MIGRATION_BASE names no commit this repository holds, so $run cannot check from it" >&2
  exit 2
fi
if [ "$event" = workflow_dispatch ] && [ -n "${MIGRATION_BASE:-}" ]; then
  if [ "${1:-}" = --require-ancestor ] && ! is_ancestor "$MIGRATION_BASE" "$sha" migration-base; then
    echo "::error::migration-base $MIGRATION_BASE is not an ancestor of $sha" >&2
    exit 2
  fi
  echo "edited-migrations base: $MIGRATION_BASE, the migration-base this workflow_dispatch run on $ref names" >&2
  echo "$MIGRATION_BASE"
  exit 0
fi
if [ "$event" = workflow_dispatch ] && [ "$ref" = refs/heads/main ]; then
  echo "::error::this workflow_dispatch run names no migration-base, so the check cannot tell which commits it lands; main-bypass-check.yaml passes the commit main pointed at before the push" >&2
  exit 2
fi

main=refs/remotes/origin/main
# The ref's value alone: whether its commit can be read is git merge-base's to answer, below.
if ! main_sha=$(git rev-parse --verify --quiet "$main"); then
  echo "::error::$main names no commit this repository holds, so $run has no main to find its base on: bazel/fetch-main-history.sh fetches it" >&2
  exit 2
fi
# git merge-base exits 1 when the two whole histories share no commit; any other code is a fault
# (git exits 128 on a missing or unreadable object), not an answer, so the script prints git's
# message and exits 2 naming the code.
if base=$(git merge-base HEAD "$main_sha"); then
  found=0
else
  found=$?
fi
if [ "$found" -gt 1 ]; then
  echo "::error::git merge-base HEAD $main_sha exited $found, not 0 (a base) or 1 (no base), so $run could not tell its base; git's message is above" >&2
  exit 2
fi
if [ "$found" -eq 1 ]; then
  echo "::error::HEAD $sha and main $main_sha share no commit, so $run has no base to compare its migrations with$remedy" >&2
  exit 2
fi
echo "edited-migrations base: $base, the merge base of HEAD $sha with main $main_sha: $why" >&2
echo "$base"
