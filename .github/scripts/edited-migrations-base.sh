#!/usr/bin/env bash
# edited-migrations-base picks the base the edited-migrations check compares a run's tree with
# (.github/workflows/ci-job-envoy-go-build.yaml, the step "Check that no migration a database
# may have run is edited without its replaces line"), fetches it into the checkout, and prints
# its sha. actions/checkout leaves the tree one commit deep, and the check reads the base's files
# with git, so the base has to be fetched before the check runs.
# ci.yaml's changes job runs it too, on a pull request, on the approval-time run of a large pull
# request (pull_request_review) and on a dispatch of a branch that selects by its diff, and hands
# the base it prints to the filter generation as CI_FILTERS_BASE
# (.github/ci-notes/ci.md#the-commit-a-change-is-measured-against). The text-checks job runs it
# too (.github/workflows/ci-job-text-checks.yaml, the step "Point origin/main at the commit this
# run's tree lands onto"), for tools/moves/registry's TestRegistryMoves.
#
# The base is the commit the run's tree lands onto:
#   * any event but workflow_dispatch: the first parent of the commit the run checked out. That
#     is the base of a pull request's merge commit, of a merge-group entry's commit (main, or the
#     entry before it, whose own run checks its change), and of main's tip on a scheduled run,
#     which checks the tip's own change.
#   * a workflow_dispatch that names migration-base: that commit. The bypass check
#     (main-bypass-check.yaml) dispatches ci.yaml at main's tip after a push the queue never
#     tested, which can carry several commits, and passes the commit main pointed at before
#     that push.
#   * a workflow_dispatch on main that names none: no base. The tip's first parent would judge
#     the push's last commit alone, so the script exits 2, a check that could not be taken.
#   * a workflow_dispatch on any other ref that names none: the merge base of HEAD with main,
#     the newest commit of main the branch holds, which is what the branch lands onto. This is
#     a run of a branch started by hand (`gh workflow run ci.yaml --ref <branch>`).
#     The script fetches the two histories deeper until git finds a commit both hold and every
#     commit above it is fetched with its parents, so no newer one can hide past the fetch, and
#     exits 2 when the whole of both shares none, or when git merge-base fails rather than answers.
#
# Its inputs, from the step's env and the runner's:
#   GITHUB_EVENT_NAME  the event, as Actions sets it.
#   GITHUB_SHA         the commit the run checked out, as Actions sets it.
#   GITHUB_REF         workflow_dispatch only: the ref the run was started on.
#   MIGRATION_BASE     workflow_dispatch only: ci.yaml's migration-base input; may be empty.
#
# Stdout holds the base's sha and nothing else. Every message goes to stderr: the line that names
# the base and why, a refusal as an ::error:: line, and git's own output. Any other command that
# fails, a fetch among them, exits with that command's status, so the check fails closed.
#
# Every fetch goes through fetch-depth-if-shallow.sh: in CI's shallow checkout it fetches with
# the depth written here, which deepens the checkout only as far as the base needs; in a whole
# clone, such as a developer's, it fetches with no depth, since a depth would make the clone
# shallow and cut the history that every worktree of the clone reads.
#
# Run inside the checkout: .github/scripts/edited-migrations-base.sh [--require-ancestor].
# The flag fetches an explicit migration-base and HEAD's first-parent history as far as a registry
# check needs it. Its tests are in edited-migrations-base.test.sh, which ci.yaml's test job runs.
set -euo pipefail
shopt -s inherit_errexit

script_dir=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)

event=${GITHUB_EVENT_NAME:?GITHUB_EVENT_NAME must name the event}
sha=${GITHUB_SHA:?GITHUB_SHA must name the commit the run checked out}
case "$#:${1:-}" in
  0:|1:--require-ancestor) ;;
  *) echo "usage: edited-migrations-base.sh [--require-ancestor]" >&2; exit 2 ;;
esac

# Retry only while the predicate says more history could answer the question.
deepen_until() {
  local predicate=$1 depth=$2 status
  shift 2
  while :; do
    if "$predicate"; then
      return 0
    else
      status=$?
    fi
    [ "$status" -eq 1 ] || return "$status"
    "$script_dir/fetch-depth-if-shallow.sh" --depth="$depth" --no-tags origin "$@" >&2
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

# A revision exclusion is a graph reachability rule, not "stop at this first-parent commit".
# Read HEAD's first-parent line without an exclusion, and stop only when the line itself reaches
# base. If base is off that line, reaching its non-shallow end is complete history; the registry
# check then reports that base is outside its allowed first-parent range.
first_parent_line_reaches_base_without_shallow() {
  local base=$1 commit cut_off stopped=false incomplete=false
  shift
  while IFS= read -r commit; do
    [ "$stopped" = false ] || continue
    if [ "$commit" = "$base" ]; then
      stopped=true
      continue
    fi
    for cut_off; do
      if [ "$commit" = "$cut_off" ]; then
        incomplete=true
        stopped=true
        break
      fi
    done
  done
  [ "$incomplete" = false ]
}

# Return 1 only when a shallow boundary cuts HEAD's first-parent line before base. A base outside
# that line requires HEAD's whole first-parent history, so MergedRange can make the domain refusal.
first_parent_line_ready() {
  local head=$1 base=$2 shallow_file
  local -a cut_off=() statuses=()
  shallow_file=$(git rev-parse --git-path shallow) || return 2
  [ -s "$shallow_file" ] || return 0
  mapfile -t cut_off < "$shallow_file" || return 2
  if git rev-list --first-parent "$head" |
    first_parent_line_reaches_base_without_shallow "$base" "${cut_off[@]}"; then
    return 0
  else
    statuses=("${PIPESTATUS[@]}")
  fi
  [ "${statuses[0]}" -eq 0 ] || return 2
  return "${statuses[1]}"
}

if [ "$event" != workflow_dispatch ]; then
  "$script_dir/fetch-depth-if-shallow.sh" --depth=2 --no-tags origin "$sha" >&2
  base=$(git rev-parse HEAD^1)
  echo "edited-migrations base: $base, the first parent of $sha, the commit this $event run checked out" >&2
  echo "$base"
  exit 0
fi

ref=${GITHUB_REF:?GITHUB_REF must name the ref the run was started on}
if [ -n "${MIGRATION_BASE:-}" ]; then
  "$script_dir/fetch-depth-if-shallow.sh" --depth=1 --no-tags origin "$MIGRATION_BASE" >&2
  if [ "${1:-}" = --require-ancestor ]; then
    explicit_ancestor_ready() {
      local status
      if git merge-base --is-ancestor "$MIGRATION_BASE" "$sha"; then
        first_parent_line_ready "$sha" "$MIGRATION_BASE"
        return "$?"
      else
        status=$?
      fi
      if [ "$status" -ne 1 ]; then
        echo "::error::git could not check ancestry from $sha to $MIGRATION_BASE (exit $status)" >&2
        return 2
      fi
      # An unrelated shallow ref does not make HEAD's ancestry incomplete.
      if no_shallow_commit_in "$sha"; then
        echo "::error::migration-base $MIGRATION_BASE is not an ancestor of $sha" >&2
        return 2
      else
        return "$?"
      fi
    }
    deepen_until explicit_ancestor_ready 64 "$sha"
  fi
  echo "edited-migrations base: $MIGRATION_BASE, the migration-base this workflow_dispatch run on $ref names" >&2
  echo "$MIGRATION_BASE"
  exit 0
fi
if [ "$ref" = refs/heads/main ]; then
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
    echo "::error::git merge-base HEAD $main_sha exited $found, not 0 (a base) or 1 (no base), so this workflow_dispatch run on $ref could not tell its base; git's message is above" >&2
    return 2
  fi
  if [ "$found" -eq 0 ]; then
    no_shallow_commit_in HEAD "$main_sha" "^$base"
    return "$?"
  fi
  shallow_repo=$(git rev-parse --is-shallow-repository) || return 2
  if [ "$shallow_repo" = false ]; then
    echo "::error::HEAD $sha and main $main_sha share no commit, so this workflow_dispatch run on $ref has no base to compare its migrations with; name one with -f migration-base=<commit>" >&2
    return 2
  fi
  return 1
}
deepen_until branch_base_ready "$((depth * 4))" "$sha" "$main_sha"
echo "edited-migrations base: $base, the merge base of HEAD $sha with main $main_sha: this workflow_dispatch run on $ref names no migration-base, and a branch lands onto main" >&2
echo "$base"
