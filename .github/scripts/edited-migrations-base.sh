#!/usr/bin/env bash
# edited-migrations-base picks the commit a run's tree is measured against and prints its sha. It
# fetches nothing: it reads the history of the repository it runs in, which holds HEAD's whole
# history and, where the base is a merge base with main, main's whole history at
# refs/remotes/origin/main. In CI that repository is the job's checkout after the step that runs
# .github/scripts/fetch-main-history.sh, the one fetch of that history, without file contents,
# that every job of .github/workflows/ci.yaml that reads history makes after actions/checkout; a
# developer's whole clone holds it too. A shallow repository is refused (exit 2): its history ends
# at a cut, so a merge base or an ancestry read in it could be wrong, and a fetch here would make a
# developer's whole clone shallow or hide a job that skipped the history step.
# The `targets` job of .github/workflows/ci.yaml runs it, on every route, and writes what it prints
# to base.txt: .github/scripts/ci-targets/impacted.sh hands it to bazel-diff as the base it compares
# the head with, and the test legs give it to the tests that read history as LEGION_BASE_SHA
# (.github/scripts/with-legion-base.sh;
# .github/ci-notes/ci-job-targets.md#the-comparison-base). Each test leg checks in
# `ci-leg.sh validate` that its own checkout holds that commit as an ancestor of HEAD. The pr-title
# job runs it for the quality report's base. On a merge group, .github/scripts/merge-group-entries.sh
# runs it to list the pull requests from the base to the group's head for find-pr-payload.sh,
# through which the pr-title job checks each one's text. The clone gate
# (//packages/dispatch:check_clones, which runs packages/dispatch/web/scripts/clone-gate.ts) reads
# the base's clone baseline.
#
# The base is the commit the run's tree lands onto:
#   * a pull request, a scheduled run, or any other event than those below: the first parent of
#     the commit the run checked out. That is the base of a pull request's merge commit, and of
#     main's tip on a scheduled run, which checks the tip's own change.
#   * a merge group: the merge base of HEAD with main, the commit of main's first-parent line
#     under the group. The queue builds each group on the head of the group ahead of it, so the
#     first parent would check the group's own entry alone; from main a group checks every entry
#     ahead of it too, so a group that passes has checked every entry it lands. With the queue's
#     `HEADGREEN` grouping, the queue merges the entries ahead of a passing group whose own groups
#     failed, and this is what makes that safe
#     (.github/ci-notes/ci-job-targets.md#the-comparison-base). Once the group ahead has
#     merged, main's tip is that group's head, and that is the base.
#   * a push of the merge bot's refs/heads/automation/merge-bot/ branch (a staging): the merge
#     base of HEAD with main, as for a merge_group event. A staging is built on main or on the
#     staged commit of the group chained ahead of it, so from main it checks that group's entries
#     too, as a merge group checks every entry ahead of it.
#   * another workflow_dispatch that names migration-base: that commit. The bypass check
#     (main-bypass-check.yaml) dispatches ci.yaml at main's tip after a push the queue never
#     tested, which can carry several commits, and passes the commit main pointed at before
#     that push.
#   * a workflow_dispatch on main that names none: no base. The tip's first parent would judge
#     the push's last commit alone, so the script exits 2, a check that could not be taken.
#   * a workflow_dispatch on any other ref that names none: the merge base of HEAD with main,
#     the newest commit of main the branch holds, which is what the branch lands onto. This is
#     a run of a branch started by hand (`gh workflow run ci.yaml --ref <branch>`).
#   For either merge base, two histories that share no commit exit 2, and so does a git merge-base
#   that fails rather than answers.
#   * a run outside GitHub Actions (GITHUB_ACTIONS is not true) that names no event: no base.
#     The script prints the no-base fact CI_COMPARISON_KIND=none in place of a sha; this is the
#     one place that writes it, and ci-leg.sh exports it in place of LEGION_BASE_SHA. The checks
#     that compare a change with its base (check-daemon-api-contract.sh, dispatch-modules-mode.sh,
#     clone-gate.ts, pmdoc/gen's differential.sh and edited-migrations) then run their head-only
#     rules. A run with a base writes no CI_COMPARISON_KIND, and a run of ci.yaml, which always
#     names its event, never has none: in Actions a missing event fails.
#
# Its inputs, from the step's env and the runner's:
#   GITHUB_ACTIONS     true in Actions, as the runner sets it.
#   GITHUB_EVENT_NAME  the event, as Actions sets it.
#   GITHUB_SHA         the commit the run checked out, as Actions sets it, whose ancestry
#                      --require-ancestor reads.
#   HEAD               of the repository it runs in: that same commit, whose parents and merge
#                      base with main it reads, as a checkout's HEAD is.
#   GITHUB_REF         workflow_dispatch and push: the ref the run was started on.
#   MIGRATION_BASE     workflow_dispatch only: ci.yaml's migration-base input; may be empty.
#
# Stdout holds the base's sha, or the no-base fact CI_COMPARISON_KIND=none, and nothing else.
# Every message goes to stderr: the line that names the base and why, a refusal as an ::error::
# line, and git's own output. Any other command that fails exits with that command's status, so
# the check fails closed.
#
# Run inside the repository: .github/scripts/edited-migrations-base.sh [--require-ancestor].
# On a dispatch with migration-base, --require-ancestor requires that commit to be an ancestor of
# the checked commit and exits 2 otherwise.
# A test leg of ci.yaml runs edited-migrations-base.test.sh.
. "$(dirname "${BASH_SOURCE[0]}")/ci-log-command.sh" || exit "$?"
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
  { printf '%s' "this repository is shallow (git rev-parse --is-shallow-repository printed '$shallow'), so its history ends at a cut and the base of $sha cannot be read from it: a job of ci.yaml runs .github/scripts/fetch-main-history.sh after its checkout, which fetches HEAD's and main's whole history" | ci_log_command error || exit "$?"; }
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
  { printf '%s' "git could not read whether $3 $1 is an ancestor of $2 (git merge-base --is-ancestor exited $status); git's message is above" | ci_log_command error || exit "$?"; }
  exit 2
}

staging_push=false
if [ "$event" = push ] && [[ ${GITHUB_REF:-} == refs/heads/automation/merge-bot/* ]]; then
  staging_push=true
fi
if [ "$event" != workflow_dispatch ] && [ "$event" != merge_group ] && [ "$staging_push" = false ]; then
  if ! base=$(git rev-parse --verify --quiet 'HEAD^1^{commit}'); then
    { printf '%s' "HEAD $sha, the commit this $event run checked out, has no first parent this repository holds, so it has no base" | ci_log_command error || exit "$?"; }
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
  { printf '%s' "migration-base $MIGRATION_BASE names no commit this repository holds, so $run cannot check from it" | ci_log_command error || exit "$?"; }
  exit 2
fi
if [ "$event" = workflow_dispatch ] && [ -n "${MIGRATION_BASE:-}" ]; then
  if [ "${1:-}" = --require-ancestor ] && ! is_ancestor "$MIGRATION_BASE" "$sha" migration-base; then
    { printf '%s' "migration-base $MIGRATION_BASE is not an ancestor of $sha" | ci_log_command error || exit "$?"; }
    exit 2
  fi
  echo "edited-migrations base: $MIGRATION_BASE, the migration-base this workflow_dispatch run on $ref names" >&2
  echo "$MIGRATION_BASE"
  exit 0
fi
if [ "$event" = workflow_dispatch ] && [ "$ref" = refs/heads/main ]; then
  { printf '%s' 'this workflow_dispatch run names no migration-base, so the check cannot tell which commits it lands; main-bypass-check.yaml passes the commit main pointed at before the push' | ci_log_command error || exit "$?"; }
  exit 2
fi

main=refs/remotes/origin/main
# The ref's value alone: whether its commit can be read is git merge-base's to answer, below.
if ! main_sha=$(git rev-parse --verify --quiet "$main"); then
  { printf '%s' "$main names no commit this repository holds, so $run has no main to find its base on: .github/scripts/fetch-main-history.sh fetches it" | ci_log_command error || exit "$?"; }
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
  { printf '%s' "git merge-base HEAD $main_sha exited $found, not 0 (a base) or 1 (no base), so $run could not tell its base; git's message is above" | ci_log_command error || exit "$?"; }
  exit 2
fi
if [ "$found" -eq 1 ]; then
  { printf '%s' "HEAD $sha and main $main_sha share no commit, so $run has no base to compare its migrations with$remedy" | ci_log_command error || exit "$?"; }
  exit 2
fi
echo "edited-migrations base: $base, the merge base of HEAD $sha with main $main_sha: $why" >&2
echo "$base"
