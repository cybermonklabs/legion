#!/usr/bin/env bash
# edited-migrations-base picks the commit a run's tree is measured against, fetches it into the
# checkout, and prints its sha. actions/checkout leaves the tree one commit deep, and each reader
# reads the base with git, so the fetch comes before them.
# The `targets` job of .github/workflows/ci.yaml runs it, on every route, and writes what it prints
# to base.txt: .github/scripts/ci-targets/impacted.sh hands it to bazel-diff as the base it compares
# the head with, and the test legs give it to the tests that read history as LEGION_BASE_SHA
# (.github/scripts/with-legion-base.sh;
# .github/ci-notes/ci-job-targets.md#the-comparison-base). Each test leg runs it again with
# --hold and base.txt's commit, in `ci-leg.sh validate`, so its own checkout holds that same base.
# A leg chooses no base of its own: main can move between the targets job and a leg, and on a
# merge group whose group ahead merged in between, main's merge base with HEAD is that group's
# head, newer than the base the targets job chose and selected with.
# On a merge group, .github/scripts/merge-group-entries.sh runs it to list the pull requests from
# the base to the group's head for the two checks that read them: priority-conflicts.sh, which runs
# that script in a repository it fetched, and find-pr-payload.sh, through which the pr-title job
# checks each one's text. dispatch-ui's clone gate (packages/dispatch/web/scripts/clone-gate.ts)
# reads the base's clone baseline.
#
# The base is the commit the run's tree lands onto:
#   * any event but workflow_dispatch and merge_group: the first parent of the commit the run
#     checked out. That is the base of a pull request's merge commit, and of main's tip on a
#     scheduled run, which checks the tip's own change.
#   * a merge group: the merge base of HEAD with main, the commit of main's first-parent line
#     under the group. The queue builds each group on the head of the group ahead of it, so the
#     first parent would check the group's own entry alone; from main a group checks every entry
#     ahead of it too, so a group that passes has checked every entry it lands. With the queue's
#     `HEADGREEN` grouping, the queue merges the entries ahead of a passing group whose own groups
#     failed, and this is what makes that safe
#     (.github/ci-notes/ci-job-targets.md#the-comparison-base). Once the group ahead has
#     merged, main's tip is that group's head, and that is the base.
#   * a workflow_dispatch on a merge-group ref: the merge base of HEAD with main, as for a
#     merge_group event. A supplied migration-base must be that base or an ancestor of it: one
#     that is not would skip entries the group lands, so the script exits 2. An older one is what
#     the bot read before main moved onto an entry ahead, and the run still checks from the merge
#     base.
#   * another workflow_dispatch that names migration-base: that commit. The bypass check
#     (main-bypass-check.yaml) dispatches ci.yaml at main's tip after a push the queue never
#     tested, which can carry several commits, and passes the commit main pointed at before
#     that push.
#   * a workflow_dispatch on main that names none: no base. The tip's first parent would judge
#     the push's last commit alone, so the script exits 2, a check that could not be taken.
#   * a workflow_dispatch on any other ref that names none: the merge base of HEAD with main,
#     the newest commit of main the branch holds, which is what the branch lands onto. This is
#     a run of a branch started by hand (`gh workflow run ci.yaml --ref <branch>`).
#   For either merge base the script fetches the two histories deeper until git finds a commit
#   both hold and every commit above it is fetched with its parents, so no newer one can hide
#   past the fetch, and exits 2 when the whole of both shares none, or when git merge-base fails
#   rather than answers.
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
#   GITHUB_SHA         the commit the run checked out, as Actions sets it, which the script
#                      fetches the history of.
#   HEAD               of the repository it runs in: that same commit, whose parents and merge
#                      base with main it reads. A checkout's HEAD is; priority-conflicts.sh points
#                      the HEAD of the repository it fetched at the group's head before
#                      merge-group-entries.sh runs this script there.
#   GITHUB_REF         workflow_dispatch only: the ref the run was started on.
#   MIGRATION_BASE     workflow_dispatch only: ci.yaml's migration-base input; may be empty.
#
# Stdout holds the base's sha, or the no-base fact CI_COMPARISON_KIND=none, and nothing else.
# Every message goes to stderr: the line that names the base and why, a refusal as an ::error::
# line, and git's own output. Any other command that
# fails, a fetch among them, exits with that command's status, so the check fails closed.
#
# Every fetch goes through fetch-depth-if-shallow.sh: in CI's shallow checkout it fetches with
# the depth written here, which deepens the checkout only as far as the base needs; in a whole
# clone, such as a developer's, it fetches with no depth, since a depth would make the clone
# shallow and cut the history that every worktree of the clone reads.
#
# A deeper fetch that only checks history around a base the checkout already holds with its files
# takes commits and trees and leaves the files out (--filter=blob:none): the question it answers
# reads commits alone. Those are the dispatch's migration-base, whose own first fetch brings its
# files in a checkout that is not yet a partial clone, and the merge-group dispatch's ancestry
# check under a merge base already found. A merge train's batch merges main as a second parent, so
# its migration-base is off its first-parent line, and the range the registry reads runs down to
# the batch's fork point: the checkout holds it whole only with HEAD hundreds of commits deep, on
# every parent, and with their files that fetch took minutes. The filter makes the checkout a
# partial clone of origin: git stores the filter and applies it to each later fetch in the
# checkout that names none, and a check that reads a file a filtered fetch left out makes git
# fetch that file as it reads it. The deeper fetches that search for a merge base keep the files
# in a checkout that is not yet a partial clone: the base they find is one of those commits, and
# a check that reads the checkout's objects through objects/info/alternates, without its remote
# (packages/dispatch/scripts/check-clones-ci.sh), reads the base's files with no fetch.
#
# Run inside the checkout: .github/scripts/edited-migrations-base.sh [--require-ancestor | --hold <sha>].
# On a dispatch with migration-base, --require-ancestor requires that commit to be an
# ancestor of the checked commit and exits 2 otherwise. It deepens the checked commit
# until the registry's first-parent range has no shallow boundary.
# --hold <sha> chooses nothing, whatever the event: it fetches that commit, requires it to be an
# ancestor of the checked commit, deepens the checked commit as --require-ancestor does, and
# prints it. ci-leg.sh hands it the base the targets job wrote to base.txt. Its deeper fetches keep
# the files: a leg's tests read the checkout's objects inside Bazel's sandbox, which cannot fetch a
# file a filtered fetch left out, and before --hold a leg's checkout was no partial clone either.
# A test leg of ci.yaml runs edited-migrations-base.test.sh.
set -euo pipefail
shopt -s inherit_errexit

script_dir=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)

case "$#:${1:-}" in
  0:|1:--require-ancestor) ;;
  2:--hold) ;;
  *) echo "usage: edited-migrations-base.sh [--require-ancestor | --hold <sha>]" >&2; exit 2 ;;
esac

# Retry only while the predicate says more history could answer the question. files is
# with-files, or without-files for a fetch that leaves the files out (the header says which).
deepen_until() {
  local predicate=$1 depth=$2 files=$3 status
  local -a filter=()
  case "$files" in
    with-files) ;;
    without-files) filter=(--filter=blob:none) ;;
    *) echo "::error::deepen_until: files is '$files', not with-files or without-files" >&2; return 2 ;;
  esac
  shift 3
  while :; do
    if "$predicate"; then
      return 0
    else
      status=$?
    fi
    [ "$status" -eq 1 ] || return "$status"
    "$script_dir/fetch-depth-if-shallow.sh" --depth="$depth" --no-tags "${filter[@]}" origin "$@" >&2
    depth=$((depth * 4))
  done
}

no_shallow_commit_in() {
  local shallow_file all uncut
  local -a cut_off=()
  shallow_file=$(git rev-parse --git-path shallow) || return 2
  [ -s "$shallow_file" ] || return 0
  mapfile -t cut_off < "$shallow_file" || return 2
  all=$(git rev-list --count "$@") || return 2
  uncut=$(git rev-list --count "$@" --not "${cut_off[@]}") || return 2
  [ "$all" -eq "$uncut" ]
}

# ancestor_ready: whether $held, a commit the checkout holds, is an ancestor of $sha with every
# commit of the first-parent range between them fetched with its parents; 1 while more history
# could still answer, and 2, naming it, when $sha's whole history is fetched and does not hold it.
# $held_name says what $held is in that refusal.
ancestor_ready() {
  local status
  if git merge-base --is-ancestor "$held" "$sha"; then
    # The registry walks base..head along the first parent. An off-line base
    # needs only the range to the common history, not the whole checkout.
    no_shallow_commit_in --first-parent "$sha" "^$held"
    return "$?"
  else
    status=$?
  fi
  if [ "$status" -ne 1 ]; then
    echo "::error::git could not check ancestry from $sha to $held (exit $status)" >&2
    return 2
  fi
  # An unrelated shallow ref does not make HEAD's ancestry incomplete.
  if no_shallow_commit_in "$sha"; then
    echo "::error::$held_name $held is not an ancestor of $sha" >&2
    return 2
  else
    return "$?"
  fi
}

# --hold runs whatever the event, so it comes before the no-event exit below: a hold that took that
# exit would print the no-base fact for a base it never checked, and its caller would read a pass.
if [ "${1:-}" = --hold ]; then
  sha=${GITHUB_SHA:?GITHUB_SHA must name the commit the run checked out}
  held=$2
  held_name="the change base"
  [[ $held =~ ^[0-9a-f]{40}$ ]] || { echo "::error::--hold takes one 40-hex commit id, not \"$held\"" >&2; exit 2; }
  "$script_dir/fetch-depth-if-shallow.sh" --depth=1 --no-tags origin "$held" >&2
  # A pull request's base is the first parent of its merge commit, which a fetch two deep holds;
  # a merge group's is a few entries below its head.
  deepen_until ancestor_ready 2 with-files "$sha"
  echo "edited-migrations base: $held, the base this run's targets job chose, held at $sha" >&2
  echo "$held"
  exit 0
fi

if [ -z "${GITHUB_EVENT_NAME:-}" ] && [ "${GITHUB_ACTIONS:-}" != true ]; then
  echo "edited-migrations base: none: this run is outside GitHub Actions and names no event, so it has no base (CI_COMPARISON_KIND=none)" >&2
  echo "CI_COMPARISON_KIND=none"
  exit 0
fi
event=${GITHUB_EVENT_NAME:?GITHUB_EVENT_NAME must name the event}
sha=${GITHUB_SHA:?GITHUB_SHA must name the commit the run checked out}

if [ "$event" != workflow_dispatch ] && [ "$event" != merge_group ]; then
  "$script_dir/fetch-depth-if-shallow.sh" --depth=2 --no-tags origin "$sha" >&2
  base=$(git rev-parse HEAD^1)
  echo "edited-migrations base: $base, the first parent of $sha, the commit this $event run checked out" >&2
  echo "$base"
  exit 0
fi

# Merge groups, dispatches of merge-group refs, and branch dispatches without migration-base take
# the merge base of HEAD with main below; run, why and remedy name the run in its messages.
queue_dispatch=false
if [ "$event" = merge_group ]; then
  run="this merge_group run"
  why="a merge group lands onto main, and from there it checks every entry ahead of it in the queue too"
  remedy=
else
  ref=${GITHUB_REF:?GITHUB_REF must name the ref the run was started on}
  run="this workflow_dispatch run on $ref"
  why="$run names no migration-base, and a branch lands onto main"
  remedy="; name one with -f migration-base=<commit>"
  case "$ref" in
    refs/heads/gh-readonly-queue/*)
      queue_dispatch=true
      why="a merge-group dispatch checks every entry it can land"
      remedy=
      ;;
  esac
fi
if [ "$event" = workflow_dispatch ] && [ "$queue_dispatch" = false ] && [ -n "${MIGRATION_BASE:-}" ]; then
  "$script_dir/fetch-depth-if-shallow.sh" --depth=1 --no-tags origin "$MIGRATION_BASE" >&2
  if [ "${1:-}" = --require-ancestor ]; then
    held=$MIGRATION_BASE
    held_name=migration-base
    deepen_until ancestor_ready 64 without-files "$sha"
  fi
  echo "edited-migrations base: $MIGRATION_BASE, the migration-base this workflow_dispatch run on $ref names" >&2
  echo "$MIGRATION_BASE"
  exit 0
fi
if [ "$event" = workflow_dispatch ] && [ "$ref" = refs/heads/main ]; then
  echo "::error::this workflow_dispatch run names no migration-base, so the check cannot tell which commits it lands; main-bypass-check.yaml passes the commit main pointed at before the push" >&2
  exit 2
fi

# The first pass fetches 64 commits of each history and each pass after it four times as many,
# and a pass that reaches both roots leaves the repository whole, so the loop ends there at the
# latest. In a whole clone the first fetch takes no depth and the repository stays whole, so the
# loop ends at its first pass. The passes after the first name main's tip by its sha: git sends
# no want for a refspec whose destination already holds the tip it would fetch, and main's history
# would then stay 64 commits deep.
#
# The base git merge-base finds in the fetched commits is sure to be the merge base of the whole
# histories when no commit above it was cut off. A branch can hold a newer commit of main only
# along a path longer than the fetch (a merge of main far down the branch) beside a short path to
# an older one (a merge, near its tip, of a branch built on an older commit of main): the fetch
# then joins the branch to the older commit of main and not to the newer, and git answers the
# older. So the loop takes a base only when no commit that HEAD or main holds and the base does
# not is a shallow commit, one the fetch left without its parents (git lists them in the shallow
# file). Then every commit above the base is fetched with all its parents, so a common commit above
# the base would be among them, and git would answer it instead. git rev-list counts the commits
# above the base twice, the second time with every shallow commit after --not: git reads no
# parents of a shallow commit, so that drops the shallow commit alone, and the two counts match
# only when none of them is above the base.
# The fetched commits cannot show that a commit cut off below a branch's fork point is under the
# base too, so a branch that merged main far above its fork point is fetched deeper as well: that
# costs time, not the answer.
# git merge-base exits 1 when the two commits share no ancestor in what is fetched, and the loop
# fetches deeper then too; any other code is a fault (git exits 128 on a missing or unreadable
# object), not an answer, so the script prints git's message and exits 2 naming the code.
main=refs/remotes/origin/main
depth=64
"$script_dir/fetch-depth-if-shallow.sh" --depth="$depth" --no-tags origin "$sha" "+refs/heads/main:$main" >&2
main_sha=$(git rev-parse "$main")
# On success, branch_base_ready sets base to the complete merge base.
branch_base_ready() {
  local found shallow_repo
  if base=$(git merge-base HEAD "$main_sha"); then
    found=0
  else
    found=$?
  fi
  if [ "$found" -gt 1 ]; then
    echo "::error::git merge-base HEAD $main_sha exited $found, not 0 (a base) or 1 (no base), so $run could not tell its base; git's message is above" >&2
    return 2
  fi
  if [ "$found" -eq 0 ]; then
    no_shallow_commit_in HEAD "$main_sha" "^$base"
    return "$?"
  fi
  shallow_repo=$(git rev-parse --is-shallow-repository) || return 2
  if [ "$shallow_repo" = false ]; then
    echo "::error::HEAD $sha and main $main_sha share no commit, so $run has no base to compare its migrations with$remedy" >&2
    return 2
  fi
  return 1
}
deepen_until branch_base_ready "$((depth * 4))" with-files "$sha" "$main_sha"
# On a merge-group dispatch, a supplied base newer than the merge base, or off main's line under
# it, would let a caller skip entries the group lands; one at or under the merge base checks no
# fewer. Ancestry is read only once every commit of the merge base's history down to the supplied
# one is fetched, so a base cut off by the shallow fetch is fetched deeper, not refused.
supplied_base_under() {
  local status
  if git merge-base --is-ancestor "$MIGRATION_BASE" "$base"; then
    return 0
  else
    status=$?
  fi
  if [ "$status" -ne 1 ]; then
    echo "::error::git could not check ancestry from $base to $MIGRATION_BASE (exit $status)" >&2
    return 2
  fi
  if no_shallow_commit_in "$base"; then
    echo "::error::migration-base $MIGRATION_BASE is not an ancestor of the merge-group base $base, so the run would skip entries the group lands" >&2
    return 2
  else
    return "$?"
  fi
}
if [ "$queue_dispatch" = true ] && [ -n "${MIGRATION_BASE:-}" ] && [ "$MIGRATION_BASE" != "$base" ]; then
  # A commit the merge-base walk already fetched keeps its parents; a depth-1 fetch of it would
  # cut them off again.
  if ! git cat-file -e "$MIGRATION_BASE^{commit}" 2> /dev/null; then
    "$script_dir/fetch-depth-if-shallow.sh" --depth=1 --no-tags origin "$MIGRATION_BASE" >&2
  fi
  deepen_until supplied_base_under "$((depth * 4))" without-files "$base"
fi
echo "edited-migrations base: $base, the merge base of HEAD $sha with main $main_sha: $why" >&2
echo "$base"
