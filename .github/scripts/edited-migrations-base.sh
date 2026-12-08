#!/usr/bin/env bash
# edited-migrations-base picks the base a run's tree lands onto, fetches it into the checkout, and
# prints its sha. actions/checkout leaves the tree one commit deep, and each caller reads the base's
# files with git, so it fetches before they run. ci.yaml's changes job runs it once for the whole
# run and writes the commit it prints into the shard plan as ci_base_sha
# (.github/ci-notes/ci.md#the-commit-a-change-is-measured-against); every base-reading target of
# the shard and lint jobs reads that commit as CI_BASE_SHA, which its configuration passes with
# --test_env=CI_BASE_SHA. Targets that need its fetch can use this script's keyed mode (below).
# ci.yaml's changelog-fragments job runs it for check-changelog-fragments.py, and merge-group-entries.sh
# lists the pull requests from main's commit under a merge group to the group's head for
# priority-conflicts.sh and find-pr-payload.sh, through which pr-title checks each one's text.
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
#     (.github/ci-notes/ci.md#the-commit-a-change-is-measured-against). Once the group ahead has
#     merged, main's tip is that group's head, and that is the base.
#   * the merge queue's replacement run of a group (a workflow_dispatch on the group's queue branch
#     whose step sets REPLACES_RUN from the outputs of a replacement ci-replacement.sh accepted):
#     the base that group's own run recorded, MERGE_GROUP_BASE, never found again. Main moves
#     between the group's run and its replacement, and a merge base found later would measure
#     against another main than the group's run did, as the case above shows. The script fetches
#     that commit and the history between it and the group's head, every parent of it, so a caller
#     can walk the group's range, and exits 2 where MERGE_GROUP_BASE is no whole commit id, is not
#     the migration-base the dispatch names beside it, or is no ancestor of the group's head.
#   * a workflow_dispatch that names migration-base: that commit. The bypass check
#     (main-bypass-check.yaml) dispatches ci.yaml at main's tip after a push the queue never
#     tested, which can carry several commits, and passes the commit main pointed at before
#     that push.
#   * a workflow_dispatch on main that names none: no base. The tip's first parent would judge
#     the push's last commit alone, so the script exits 2, a check that could not be taken.
#   * a workflow_dispatch on any other ref that names none: the merge base of HEAD with main,
#     the newest commit of main the branch holds, which is what the branch lands onto. This is
#     a run of a branch started by hand (`gh workflow run ci.yaml --ref <branch>`).
#   For either merge base, and for the keyed mode's --main-merge-base (below), the script fetches
#   the two histories deeper until git finds a commit both hold and every commit above it is
#   fetched with its parents, so no newer one can hide past the fetch, and exits 2 when the whole
#   of both shares none, or when git merge-base fails rather than answers.
#
# Its inputs, from the step's env and the runner's:
#   GITHUB_EVENT_NAME  the event, as Actions sets it.
#   GITHUB_SHA         the commit the run checked out, as Actions sets it, which the script
#                      fetches the history of.
#   HEAD               of the repository it runs in: that same commit, whose parents and merge
#                      base with main it reads. A checkout's HEAD is; priority-conflicts.sh points
#                      the HEAD of the repository it fetched at the group's head before
#                      merge-group-entries.sh runs this script there.
#   GITHUB_REF         workflow_dispatch only: the ref the run was started on.
#   MIGRATION_BASE     workflow_dispatch only: ci.yaml's migration-base input; may be empty.
#   REPLACES_RUN, MERGE_GROUP_BASE  workflow_dispatch only, on the merge queue's replacement run
#                      alone: the merge_group run it replaces and the base that group recorded, as
#                      ci-replacement.sh accepted them (its outputs replaces_run and base_sha); both
#                      empty on every other run.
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
# Run inside the checkout: .github/scripts/edited-migrations-base.sh [--require-ancestor], or with
# --main-merge-base in the keyed mode (below).
# On a dispatch with migration-base, --require-ancestor requires that commit to be an
# ancestor of the checked commit and exits 2 otherwise. It deepens the checked commit
# until the registry's first-parent range has no shallow boundary.
#
# The keyed mode: where CI_BASE_SHA is set, as a Bazel target's environment sets it, the base is
# that commit, the one the changes job found with this script, and no event, ref, sha or input is
# read. The script fetches the commit where the checkout lacks it and prints it. With
# --require-ancestor it also requires the commit to be an ancestor of HEAD and deepens HEAD until no
# commit between them is a shallow one, so both of the registry check's modes can walk the range.
# With --main-merge-base it prints instead the merge base of that commit with main, the newest
# commit of main the base holds, found and fetched as a merge group's is. Rule 10 of
# check-ci-images.sh judges the browser image's recipe against that commit, because the change
# that reaches main is the whole stack a base off main sits on. Where CI_BASE_SHA is a commit of
# main, that merge base is CI_BASE_SHA itself. --main-merge-base without CI_BASE_SHA exits 2.
# An empty or non-commit CI_BASE_SHA is malformed and exits 2. A dispatch of main without a
# migration-base never writes a shard plan: the changes job stops on the event mode's exit 2.
# Its tests are in edited-migrations-base.test.sh.
set -euo pipefail
shopt -s inherit_errexit

script_dir=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)

case "$#:${1:-}" in
  0:|1:--require-ancestor|1:--main-merge-base) ;;
  *) echo "usage: edited-migrations-base.sh [--require-ancestor | --main-merge-base]" >&2; exit 2 ;;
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

# ancestor_ready <base> <head>: true once <base> is an ancestor of <head> and no commit between
# them, along any parent, is a shallow one; false (1) while more history could answer; 2, after an
# ::error:: line, for a base that is no ancestor.
ancestor_ready() {
  local base=$1 head=$2 status
  if git merge-base --is-ancestor "$base" "$head"; then
    no_shallow_commit_in "$head" "^$base"
    return "$?"
  else
    status=$?
  fi
  if [ "$status" -ne 1 ]; then
    echo "::error::git could not check ancestry from $head to $base (exit $status)" >&2
    return 2
  fi
  # An unrelated shallow ref does not make HEAD's ancestry incomplete.
  if no_shallow_commit_in "$head"; then
    echo "::error::the base $base is not an ancestor of $head" >&2
    return 2
  else
    return "$?"
  fi
}

# main_merge_base sets main_sha to main's tip and base to the merge base of tip with main, and
# prints base. tip is the revision git merge-base reads (HEAD in the event mode, CI_BASE_SHA in the
# keyed mode's --main-merge-base) and sha the commit it names, whose history the script fetches;
# label names tip, and run, why and no_base name the run, in what it prints.
#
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
# older. So the loop takes a base only when no commit that tip or main holds and the base does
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
# On success, branch_base_ready sets base to the complete merge base.
branch_base_ready() {
  local found shallow_repo
  if base=$(git merge-base "$tip" "$main_sha"); then
    found=0
  else
    found=$?
  fi
  if [ "$found" -gt 1 ]; then
    echo "::error::git merge-base $tip $main_sha exited $found, not 0 (a base) or 1 (no base), so $run could not tell its base; git's message is above" >&2
    return 2
  fi
  if [ "$found" -eq 0 ]; then
    no_shallow_commit_in "$tip" "$main_sha" "^$base"
    return "$?"
  fi
  shallow_repo=$(git rev-parse --is-shallow-repository) || return 2
  if [ "$shallow_repo" = false ]; then
    echo "::error::$label $sha and main $main_sha share no commit, so $no_base" >&2
    return 2
  fi
  return 1
}
main_merge_base() {
  "$script_dir/fetch-depth-if-shallow.sh" --depth="$depth" --no-tags origin "$sha" "+refs/heads/main:$main" >&2
  main_sha=$(git rev-parse "$main")
  deepen_until branch_base_ready "$((depth * 4))" "$sha" "$main_sha"
  echo "edited-migrations base: $base, the merge base of $label $sha with main $main_sha: $why" >&2
  echo "$base"
}

if [ "${CI_BASE_SHA+set}" = set ]; then
  if ! [[ $CI_BASE_SHA =~ ^[0-9a-f]{40}$ ]]; then
    echo "::error::CI_BASE_SHA is '$CI_BASE_SHA', not a whole commit id: the shard plan holds the commit this script printed in the changes job" >&2
    exit 2
  fi
  # --main-merge-base fetches the base with its history, so it comes before the fetch of the base
  # alone, which would only repeat part of that.
  if [ "${1:-}" = --main-merge-base ]; then
    tip=$CI_BASE_SHA
    label=CI_BASE_SHA
    sha=$CI_BASE_SHA
    run="this keyed run with --main-merge-base"
    why="the newest commit of main that base holds, which --main-merge-base asks for"
    no_base="no commit of main is under that base"
    main_merge_base
    exit 0
  fi
  if ! git cat-file -e "$CI_BASE_SHA^{commit}" 2>/dev/null; then
    "$script_dir/fetch-depth-if-shallow.sh" --depth=1 --no-tags origin "$CI_BASE_SHA" >&2
  fi
  if [ "${1:-}" = --require-ancestor ]; then
    head=$(git rev-parse --verify 'HEAD^{commit}')
    keyed_ready() { ancestor_ready "$CI_BASE_SHA" "$head"; }
    deepen_until keyed_ready 64 "$head"
  fi
  echo "edited-migrations base: $CI_BASE_SHA, the base the shard plan names (CI_BASE_SHA)" >&2
  echo "$CI_BASE_SHA"
  exit 0
fi
if [ "${1:-}" = --main-merge-base ]; then
  echo "::error::--main-merge-base prints the merge base of CI_BASE_SHA with main, and this run sets no CI_BASE_SHA" >&2
  exit 2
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

# A merge group, and a dispatch of a branch that names no migration-base, take the merge base of
# HEAD with main, at the end; run, why and remedy name the run in what the script prints there.
if [ "$event" = merge_group ]; then
  run="this merge_group run"
  why="a merge group lands onto main, and from there it checks every entry ahead of it in the queue too"
  remedy=
else
  ref=${GITHUB_REF:?GITHUB_REF must name the ref the run was started on}
  run="this workflow_dispatch run on $ref"
  why="$run names no migration-base, and a branch lands onto main"
  remedy="; name one with -f migration-base=<commit>"
fi
# The merge queue's replacement run of a group takes the base the group's own run recorded, and
# never finds one again (the header says why).
if [ "$event" = workflow_dispatch ] && [ -n "${REPLACES_RUN:-}" ]; then
  recorded=${MERGE_GROUP_BASE:-}
  if ! [[ $recorded =~ ^[0-9a-f]{40}$ ]]; then
    echo "::error::$run replaces run $REPLACES_RUN, and MERGE_GROUP_BASE is '$recorded', not the whole commit id of the base that group recorded, so the check cannot tell which commits it lands" >&2
    exit 2
  fi
  if [ -n "${MIGRATION_BASE:-}" ] && [ "$MIGRATION_BASE" != "$recorded" ]; then
    echo "::error::$run names migration-base $MIGRATION_BASE, and the group of run $REPLACES_RUN, which it replaces, recorded the base $recorded" >&2
    exit 2
  fi
  if ! git cat-file -e "$recorded^{commit}" 2>/dev/null; then
    "$script_dir/fetch-depth-if-shallow.sh" --depth=1 --no-tags origin "$recorded" >&2
  fi
  recorded_ready() { ancestor_ready "$recorded" "$sha"; }
  deepen_until recorded_ready 64 "$sha"
  echo "edited-migrations base: $recorded, the base the group of run $REPLACES_RUN recorded (MERGE_GROUP_BASE), which $run replaces" >&2
  echo "$recorded"
  exit 0
fi
if [ "$event" = workflow_dispatch ] && [ -n "${MIGRATION_BASE:-}" ]; then
  "$script_dir/fetch-depth-if-shallow.sh" --depth=1 --no-tags origin "$MIGRATION_BASE" >&2
  if [ "${1:-}" = --require-ancestor ]; then
    explicit_ancestor_ready() {
      local status
      if git merge-base --is-ancestor "$MIGRATION_BASE" "$sha"; then
        # The registry walks base..head along the first parent. An off-line base
        # needs only the range to the common history, not the whole checkout.
        no_shallow_commit_in --first-parent "$sha" "^$MIGRATION_BASE"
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
if [ "$event" = workflow_dispatch ] && [ "$ref" = refs/heads/main ]; then
  echo "::error::this workflow_dispatch run names no migration-base, so the check cannot tell which commits it lands; main-bypass-check.yaml passes the commit main pointed at before the push" >&2
  exit 2
fi

tip=HEAD
label=HEAD
no_base="$run has no base to compare its migrations with$remedy"
main_merge_base
