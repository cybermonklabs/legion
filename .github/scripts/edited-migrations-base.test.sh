#!/usr/bin/env bash
# Tests for `edited-migrations-base.sh`: the base ci.yaml's changes job writes into the shard plan
# for every base-reading check, for each event a run starts on, and the keyed mode in which a
# Bazel target reads that base back as CI_BASE_SHA, or with --main-merge-base that base's merge
# base with main.
#
# Each case but the last three clones a fixture origin the way actions/checkout leaves a run's
# tree, one commit deep at the commit the run tests (over file://, so git honours --depth), and
# runs the script there with the event, sha, ref and migration-base Actions would hand it. The
# fixture's history has the real shapes: a main that is one line of commits, as the queue lands
# them; a branch forked from it 100 commits below both tips, past the script's first fetch depth;
# a branch that merged main after it forked; branches that hold a newer commit of main only along
# a path longer than the second fetch, or than the third, beside a short path to an older one; a
# merge queue of three groups, each entry's commit on the one ahead of it and the first on main's
# tip; and a history that shares no commit with main. One case
# breaks the checkout's object store once the fetch has written main's ref, so git merge-base
# fails with 128 rather than answers. The last three cases run the script in a whole clone
# instead, as a developer's clone or worktree is, where a fetch with a depth would make the clone
# shallow: each finds the same base and leaves the clone whole.
#
# Run from anywhere: .github/scripts/edited-migrations-base.test.sh
set -euo pipefail
shopt -s inherit_errexit

# The fixtures are judged on git's defaults wherever the harness runs, so every git variable the
# environment sets goes before any git runs. GIT_CONFIG_GLOBAL and GIT_CONFIG_NOSYSTEM, below, keep
# out only the configuration files, not configuration in the environment: a Legion pod sets
# core.hooksPath=/dev/null through GIT_CONFIG_COUNT, GIT_CONFIG_KEY_0 and GIT_CONFIG_VALUE_0, so
# the failing merge-base row's hook never ran there. GIT_CONFIG_PARAMETERS (what `git -c` hands
# on), GIT_NO_REPLACE_OBJECTS or GIT_DIR would change a case too.
while read -r name; do
  unset "$name"
done < <(compgen -e GIT_)
# The event-mode cases run with no CI_BASE_SHA, which would put the script in its keyed mode, and
# no replacement's identity; the keyed and replacement cases set them themselves.
unset CI_BASE_SHA REPLACES_RUN MERGE_GROUP_BASE

script_dir=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
script="$script_dir/edited-migrations-base.sh"

# shellcheck source=.github/scripts/test-lib.sh
source "$script_dir/test-lib.sh"

work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT

git_fixture() {
  GIT_CONFIG_GLOBAL=/dev/null GIT_CONFIG_NOSYSTEM=1 git -c user.name='CI test' \
    -c user.email=ci-test@example.com "$@"
}

origin="$work/origin.git"
git_fixture init -q --bare "$origin"
# GitHub serves any commit reachable from a ref by its sha; a bare repository serves only its
# tips unless told otherwise.
git_fixture -C "$origin" config uploadpack.allowReachableSHA1InWant true
stream="$work/history.fi"
printf 'blob\nmark :1\ndata <<EOF\nCREATE TABLE t (id int);\nEOF\n\n' > "$stream"
mark=1

commit() {
  mark=$((mark + 1))
  {
    if [ -z "${2:-}" ]; then
      printf 'reset refs/fixture/commits\n\n'
    fi
    printf 'commit refs/fixture/commits\nmark :%d\ncommitter CI test <ci-test@example.com> %d +0000\ndata <<EOF\n%s\nEOF\n' \
      "$mark" "$((1700000000 + mark))" "$1"
    if [ -n "${2:-}" ]; then
      printf 'from :%d\n' "$2"
    fi
    if [ -n "${3:-}" ]; then
      printf 'merge :%d\n' "$3"
    fi
    printf 'M 100644 :1 0001_init.sql\n\n'
  } >> "$stream"
}

line() {
  local count=$1 label=$2 parent=${3:-} i
  for ((i = 1; i <= count; i++)); do
    commit "$label $i" "$parent"
    parent=$mark
  done
}

# Main: 1000 commits in one line below every branch, then 200 more, which the comments below count
# from 1. The 1000 keep main's root past the third fetch the script makes, 1024 commits deep, so
# a case that settles by then settles in a checkout that is still shallow. The feature branch
# forks at main's 100th and adds 100 of its own, so its fork point is 100 commits below both tips.
line 1000 'main, below the branches'
line 50 'main, early' "$mark"
early_mark=$mark
line 50 'main, up to the fork' "$early_mark"
fork_mark=$mark
line 50 'main, after the fork' "$fork_mark"
later_mark=$mark
line 25 'main, late' "$later_mark"
newer_mark=$mark
line 25 'main, latest' "$newer_mark"
main_tip_mark=$mark
line 100 'feature' "$fork_mark"
feature_mark=$mark
line 3 'merged branch, before the merge' "$early_mark"
commit 'Merge main into the branch' "$mark" "$later_mark"
line 2 'merged branch, after the merge' "$mark"
merged_mark=$mark
# A branch that holds main's 175th commit only through 300 commits of its own, more than the
# script's second fetch, and that then merged a branch of one commit on main's 150th: two paths
# back to main, the short one to an older commit of main than the long one.
line 300 'two paths, the long one' "$newer_mark"
long_mark=$mark
commit 'two paths, the short one' "$later_mark"
short_mark=$mark
commit 'Merge the short path' "$long_mark" "$short_mark"
two_paths_mark=$mark
commit 'Merge the long path' "$short_mark" "$long_mark"
mirror_mark=$mark
# The same short branch merged into a path of 1100 commits on main's 175th, more than the script's
# third fetch: the fetch that settles it holds the whole of both histories.
line 1100 'two paths, the longest one' "$newer_mark"
commit 'Merge the short path into the longest' "$mark" "$short_mark"
whole_mark=$mark
# An ordinary no-fast-forward merge keeps main as its first parent. Its base is 151 first-parent
# commits below the merge, but three side commits expose the base through the second parent first.
line 3 'no-fast-forward side' "$early_mark"
no_ff_side_mark=$mark
commit 'Merge no-fast-forward side into main' "$main_tip_mark" "$no_ff_side_mark"
no_ff_mark=$mark
# The commit the queue builds for a group's first entry: the change, on main's tip. The queue
# builds each group on the head of the group ahead of it, so the second entry's commit is on the
# first's, and the third's on the second's.
commit 'merge group entry' "$main_tip_mark"
entry_mark=$mark
commit 'merge group entry 2' "$entry_mark"
entry2_mark=$mark
commit 'merge group entry 3' "$entry2_mark"
entry3_mark=$mark
line 3 'unrelated root'
unrelated_mark=$mark

git_fixture -C "$origin" fast-import --quiet --export-marks="$work/marks" < "$stream"
shas=()
while read -r m s; do
  shas[${m#:}]=$s
done < "$work/marks"
early=${shas[$early_mark]}
fork=${shas[$fork_mark]}
later=${shas[$later_mark]}
newer=${shas[$newer_mark]}
main_tip=${shas[$main_tip_mark]}
main_parent=$(git_fixture -C "$origin" rev-parse "$main_tip^1")
feature=${shas[$feature_mark]}
merged=${shas[$merged_mark]}
two_paths=${shas[$two_paths_mark]}
mirror=${shas[$mirror_mark]}
whole=${shas[$whole_mark]}
entry=${shas[$entry_mark]}
entry2=${shas[$entry2_mark]}
entry3=${shas[$entry3_mark]}
no_ff_side=${shas[$no_ff_side_mark]}
no_ff=${shas[$no_ff_mark]}
queue_ref="gh-readonly-queue/main/pr-7-$feature"
queue2_ref="gh-readonly-queue/main/pr-8-$entry"
queue3_ref="gh-readonly-queue/main/pr-9-$entry2"
unrelated=${shas[$unrelated_mark]}
{
  printf 'update refs/heads/%s %s\n' main "$main_tip" feature "$feature" merged "$merged" \
    no-ff "$no_ff" two-paths "$two_paths" two-paths-mirror "$mirror" two-paths-whole "$whole" \
    "$queue_ref" "$entry" "$queue2_ref" "$entry2" "$queue3_ref" "$entry3" unrelated "$unrelated"
  printf 'delete refs/fixture/commits\n'
} > "$work/refs"
git_fixture -C "$origin" update-ref --stdin < "$work/refs"

# checkout <branch>: the tree actions/checkout leaves for a run on <branch>, one commit deep, in
# a directory of its own; prints the directory.
checkout() {
  local dir
  dir=$(mktemp -d "$work/checkout.XXXXXX")
  git_fixture clone -q --depth=1 --no-tags --single-branch --branch "$1" "file://$origin" "$dir"
  echo "$dir"
}

# pick <checkout> <event> <ref> <sha> <migration-base> [--require-ancestor]: sets the runner's
# inputs and captures the script's stdout, stderr and exit code. A timeout bounds a broken loop.
pick() {
  local dir=$1 event=$2 ref=$3 sha=$4 base=$5
  shift 5
  set +e
  out=$(cd "$dir" && GITHUB_EVENT_NAME=$event GITHUB_REF=$ref GITHUB_SHA=$sha MIGRATION_BASE=$base \
    GIT_CONFIG_GLOBAL=/dev/null GIT_CONFIG_NOSYSTEM=1 timeout 120 "$script" "$@" 2> "$work/err")
  status=$?
  set -e
  err=$(cat "$work/err")
}

# holds <checkout> <sha>: true when the commit is in the checkout, for the check to read.
holds() { git -C "$1" cat-file -e "$2^{commit}" 2> /dev/null && echo true || echo false; }

# keyed <checkout> <CI_BASE_SHA> [--require-ancestor]: runs the script as a Bazel target does, in
# its keyed mode, with CI_BASE_SHA set (empty where given empty) and no event, ref, sha or input
# but those KEYED_ENV names; captures stdout, stderr and the exit code as pick does.
keyed() {
  local dir=$1 base=$2
  shift 2
  set +e
  out=$(cd "$dir" && env -u GITHUB_EVENT_NAME -u GITHUB_REF -u GITHUB_SHA -u MIGRATION_BASE \
    "${KEYED_ENV[@]}" CI_BASE_SHA="$base" GIT_CONFIG_GLOBAL=/dev/null GIT_CONFIG_NOSYSTEM=1 \
    timeout 120 "$script" "$@" 2> "$work/err")
  status=$?
  set -e
  err=$(cat "$work/err")
}
KEYED_ENV=()

has_lines() {
  local line
  while IFS= read -r line; do
    grep -qxF -- "$line" <<< "$1" || {
      echo false
      return
    }
  done <<< "$2"
  echo true
}

echo "fixture: the feature's fork point is past the script's first fetch, 64 commits deep"
check "100 commits of main are above the fork point" \
  "$(is "$(git_fixture -C "$origin" rev-list --count "$fork..$main_tip")" 100)"
check "100 commits of the feature are above it" \
  "$(is "$(git_fixture -C "$origin" rev-list --count "$fork..$feature")" 100)"

echo "fixture: the two-path branch holds the newer commit of main only past the second fetch, and an older one within the first"
check "302 commits of the branch are above the newer commit of main" \
  "$(is "$(git_fixture -C "$origin" rev-list --count "$newer..$two_paths")" 302)"
check "the short path reaches the older commit of main two commits below the branch's tip" \
  "$(is "$(git_fixture -C "$origin" rev-parse "$two_paths^2^")" "$later")"
check "50 commits of main are above the older commit, so main's first fetch holds it" \
  "$(is "$(git_fixture -C "$origin" rev-list --count "$later..$main_tip")" 50)"
check "the merge base of the whole histories is the newer commit" \
  "$(is "$(git_fixture -C "$origin" merge-base "$two_paths" "$main_tip")" "$newer")"

echo "case: a workflow_dispatch from a branch that names no migration-base compares with the branch's merge base with main"
dir=$(checkout feature)
pick "$dir" workflow_dispatch refs/heads/feature "$feature" ''
check "it answers" "$(is "$status" 0)"
check "the base is the fork point, the newest commit of main the branch holds" "$(is "$out" "$fork")"
check "it names the base and why" \
  "$(contains "$err" "^edited-migrations base: $fork, the merge base of HEAD $feature with main $main_tip: this workflow_dispatch run on refs/heads/feature names no migration-base, and a branch lands onto main\$")"
check "it raises no error" "$(is "$(contains "$err" '::error::')" false)"
check "the base is in the checkout" "$(holds "$dir" "$fork")"
check "it stops at the second fetch, 256 commits deep: main's 256th commit below its tip is not in the checkout" \
  "$(is "$(holds "$dir" "$(git_fixture -C "$origin" rev-parse "$main_tip~256")")" false)"

echo "case: a branch that merged main after it forked compares with the commit of main it merged, not its fork point"
dir=$(checkout merged)
pick "$dir" workflow_dispatch refs/heads/merged "$merged" ''
check "it answers" "$(is "$status" 0)"
check "the base is the merged commit of main" "$(is "$out" "$later")"
check "it names the base and why" \
  "$(contains "$err" "^edited-migrations base: $later, the merge base of HEAD $merged with main $main_tip: ")"
check "the base is in the checkout" "$(holds "$dir" "$later")"

echo "case: a branch that holds a newer commit of main only past the second fetch, beside a short path to an older one, compares with the newer one"
dir=$(checkout two-paths)
# The CI step runs the script from packages/envoy, a directory below the checkout's root.
mkdir -p "$dir/packages/envoy"
pick "$dir/packages/envoy" workflow_dispatch refs/heads/two-paths "$two_paths" ''
check "it answers" "$(is "$status" 0)"
check "the base is the merge base of the whole histories, the newer commit of main" "$(is "$out" "$newer")"
check "it names the base and why" \
  "$(contains "$err" "^edited-migrations base: $newer, the merge base of HEAD $two_paths with main $main_tip: ")"
check "the base is in the checkout" "$(holds "$dir" "$newer")"
check "it settles while the checkout is still shallow, short of main's root" \
  "$(is "$(git -C "$dir" rev-parse --is-shallow-repository)" true)"

echo "case: the same two paths, with the long one as the merge's second parent, compare with the newer commit too"
dir=$(checkout two-paths-mirror)
pick "$dir" workflow_dispatch refs/heads/two-paths-mirror "$mirror" ''
check "it answers" "$(is "$status" 0)"
check "the base is the newer commit of main" "$(is "$out" "$newer")"
check "it settles while the checkout is still shallow, short of main's root" \
  "$(is "$(git -C "$dir" rev-parse --is-shallow-repository)" true)"

echo "case: two paths whose long one is past the third fetch compare with the newer commit once the fetch holds both whole histories"
dir=$(checkout two-paths-whole)
pick "$dir" workflow_dispatch refs/heads/two-paths-whole "$whole" ''
check "it answers" "$(is "$status" 0)"
check "the base is the newer commit of main" "$(is "$out" "$newer")"
check "it settles once the checkout is whole" \
  "$(is "$(git -C "$dir" rev-parse --is-shallow-repository)" false)"

echo "case: a migration-base named on a branch's dispatch is the base, over the merge base"
dir=$(checkout feature)
pick "$dir" workflow_dispatch refs/heads/feature "$feature" "$early"
check "it answers" "$(is "$status" 0)"
check "the base is the commit named" "$(is "$out" "$early")"
check "it names the base and why" \
  "$(contains "$err" "^edited-migrations base: $early, the migration-base this workflow_dispatch run on refs/heads/feature names\$")"
check "the base is in the checkout" "$(holds "$dir" "$early")"

echo "case: a branch whose whole history shares no commit with main is refused, naming the input that would settle it"
dir=$(checkout unrelated)
pick "$dir" workflow_dispatch refs/heads/unrelated "$unrelated" ''
check "it exits 2, a check that could not be taken" "$(is "$status" 2)"
check "it names both commits and the input" \
  "$(contains "$err" "^::error::HEAD $unrelated and main $main_tip share no commit, so this workflow_dispatch run on refs/heads/unrelated has no base to compare its migrations with; name one with -f migration-base=<commit>\$")"
check "it prints no base" "$(is "$out" "")"
check "it does not call that a failure of git merge-base" \
  "$(is "$(contains "$err" 'git merge-base .* exited')" false)"

echo "case: a git merge-base that fails rather than answers is named, with git's message, and not fetched past"
dir=$(checkout feature)
# A reference-transaction hook: when the script's first fetch has written main's ref, it points
# a replace ref for main's tip at an object that does not exist. The fetch has already checked
# what it received and succeeds; every later read of main's tip, git merge-base's first, fails
# with exit 128 and a message that names the missing replacement, as a missing or unreadable
# object would. Git 2.43 words it `fatal: replacement <id> not found for <tip>`; other versions
# word it otherwise.
cat > "$dir/.git/hooks/reference-transaction" <<'HOOK'
#!/bin/sh
[ "$1" = committed ] || exit 0
while read -r _ new ref; do
  if [ "$ref" = refs/remotes/origin/main ]; then
    replace=$(git rev-parse --git-path refs/replace)
    mkdir -p "$replace"
    echo 1111111111111111111111111111111111111111 > "$replace/$new"
  fi
done
HOOK
chmod +x "$dir/.git/hooks/reference-transaction"
pick "$dir" workflow_dispatch refs/heads/feature "$feature" ''
check "it exits 2, a check that could not be taken" "$(is "$status" 2)"
check "it names git merge-base, both arguments and the code" \
  "$(contains "$err" "^::error::git merge-base HEAD $main_tip exited 128, not 0 (a base) or 1 (no base), so this workflow_dispatch run on refs/heads/feature could not tell its base; git's message is above\$")"
# git's message is what the git on this machine writes, so the check takes it from git merge-base
# itself, run in the checkout the script left, where the replace ref still stands, and looks for
# each of its lines in the script's stderr. With no message, or with git's 0 or 1, it would pass
# on nothing, so either fails it.
set +e
git_err=$(cd "$dir" && GIT_CONFIG_GLOBAL=/dev/null GIT_CONFIG_NOSYSTEM=1 \
  git merge-base HEAD "$main_tip" 2>&1 > /dev/null)
git_status=$?
set -e
passed_through=false
if [ -n "$git_err" ] && [ "$git_status" -ne 0 ] && [ "$git_status" -ne 1 ]; then
  passed_through=$(has_lines "$err" "$git_err")
fi
check "it prints git's own message, each line git merge-base writes in that checkout" "$passed_through"
check "it does not call the fault a history that shares no commit" "$(is "$(contains "$err" 'share no commit')" false)"
check "it prints no base" "$(is "$out" "")"
check "it fetches no deeper: HEAD's history is still the first fetch's 64 commits" \
  "$(is "$(git -C "$dir" rev-list --count HEAD)" 64)"

echo "control: a push to main compares with the first parent of the commit it checked out"
dir=$(checkout main)
pick "$dir" push refs/heads/main "$main_tip" ''
check "it answers" "$(is "$status" 0)"
check "the base is the tip's first parent" "$(is "$out" "$main_parent")"
check "it names the base and why" \
  "$(contains "$err" "^edited-migrations base: $main_parent, the first parent of $main_tip, the commit this push run checked out\$")"
check "the base is in the checkout" "$(holds "$dir" "$main_parent")"

echo "control: a merge group's first entry compares with its merge base with main, main's tip, which is its first parent too"
dir=$(checkout "$queue_ref")
pick "$dir" merge_group "refs/heads/$queue_ref" "$entry" ''
check "it answers" "$(is "$status" 0)"
check "the base is main's tip" "$(is "$out" "$main_tip")"
check "it names the base and why" \
  "$(contains "$err" "^edited-migrations base: $main_tip, the merge base of HEAD $entry with main $main_tip: a merge group lands onto main, and from there it checks every entry ahead of it in the queue too\$")"

# The queue builds the second group on the first group's head, E1, which is the event's
# merge_group.base_sha and the commit's first parent; a passing second group must have checked E1's
# change too, or the queue could land E1 on the word of a group that never checked it.
echo "case: a merge group behind another compares with main's tip M, not with E1, the head of the group ahead"
dir=$(checkout "$queue2_ref")
pick "$dir" merge_group "refs/heads/$queue2_ref" "$entry2" ''
check "it answers" "$(is "$status" 0)"
check "the base is main's tip, not the first entry" "$(is "$out" "$main_tip")"
check "it names the base and why" \
  "$(contains "$err" "^edited-migrations base: $main_tip, the merge base of HEAD $entry2 with main $main_tip: a merge group lands onto main, ")"
check "the base is in the checkout" "$(holds "$dir" "$main_tip")"
check "main's tip is refs/remotes/origin/main" \
  "$(is "$(git -C "$dir" rev-parse -q --verify refs/remotes/origin/main)" "$main_tip")"
check "it settles while the checkout is still shallow, short of main's root" \
  "$(is "$(git -C "$dir" rev-parse --is-shallow-repository)" true)"

# Main moves to E1 for these two runs alone and back after them: every case below reads main at
# main's tip.
echo "case: once the group ahead has merged, a merge group compares with main's new tip, that group's head"
git_fixture -C "$origin" update-ref refs/heads/main "$entry" "$main_tip"
dir=$(checkout "$queue2_ref")
pick "$dir" merge_group "refs/heads/$queue2_ref" "$entry2" ''
check "it answers" "$(is "$status" 0)"
check "the base is E1, main's tip now" "$(is "$out" "$entry")"
check "it names the base and why" \
  "$(contains "$err" "^edited-migrations base: $entry, the merge base of HEAD $entry2 with main $entry: a merge group lands onto main, ")"
dir=$(checkout "$queue3_ref")
pick "$dir" merge_group "refs/heads/$queue3_ref" "$entry3" ''
check "a group two entries behind the merged one: it answers" "$(is "$status" 0)"
check "  and its base is E1 too, not E2, the head of the group ahead of it" "$(is "$out" "$entry")"
git_fixture -C "$origin" update-ref refs/heads/main "$main_tip" "$entry"

echo "control: a workflow_dispatch on main that names no migration-base still exits 2"
dir=$(checkout main)
pick "$dir" workflow_dispatch refs/heads/main "$main_tip" ''
check "it exits 2, a check that could not be taken" "$(is "$status" 2)"
check "it names the input main-bypass-check.yaml passes" \
  "$(contains "$err" '^::error::this workflow_dispatch run names no migration-base, so the check cannot tell which commits it lands; main-bypass-check.yaml passes the commit main pointed at before the push$')"
check "it prints no base" "$(is "$out" "")"
check "it fetches nothing: the checkout is still one commit deep" \
  "$(is "$(git -C "$dir" rev-list --count HEAD)" 1)"

echo "control: a workflow_dispatch on main that names a migration-base compares with it"
dir=$(checkout main)
pick "$dir" workflow_dispatch refs/heads/main "$main_tip" "$early"
check "it answers" "$(is "$status" 0)"
check "the base is the commit named" "$(is "$out" "$early")"
check "it names the base and why" \
  "$(contains "$err" "^edited-migrations base: $early, the migration-base this workflow_dispatch run on refs/heads/main names\$")"
check "the base is in the checkout" "$(holds "$dir" "$early")"
check "file-only migration reads do not deepen HEAD" "$(is "$(git -C "$dir" rev-list --count HEAD)" 1)"

echo "case: a main bypass dispatch connects its shallow head to the pinned base for registry checks"
for pinned_base in "$main_parent" "$early"; do
  dir=$(checkout main)
  pick "$dir" workflow_dispatch refs/heads/main "$main_tip" "$pinned_base" --require-ancestor
  check "it answers" "$(is "$status" 0)"
  check "  and returns the pinned base" "$(is "$out" "$pinned_base")"
  check "the registry check can read the merge base" \
    "$(is "$(git -C "$dir" merge-base HEAD "$pinned_base" || true)" "$pinned_base")"
done

echo "case: a base for the registry check must be an ancestor of the dispatched head"
dir=$(checkout unrelated)
pick "$dir" workflow_dispatch refs/heads/unrelated "$unrelated" "$main_tip" --require-ancestor
check "it refuses an unrelated base" "$(is "$status" 2)"
check "it prints no base" "$(is "$out" "")"

echo "control: a no-fast-forward merge finds a first-parent base past the initial depth without unshallowing"
check "the no-fast-forward merge keeps main as its first parent" \
  "$(is "$(git_fixture -C "$origin" rev-parse "$no_ff^1")" "$main_tip")"
check "the first-parent base is 151 commits below the merge, past the initial 64-commit fetch" \
  "$(is "$(git_fixture -C "$origin" rev-list --first-parent --count "$early..$no_ff")" 151)"
check "the base is already visible on the short side of a 64-deep checkout" \
  "$(is "$(git_fixture -C "$origin" rev-list --count "$early..$no_ff_side")" 3)"
dir=$(checkout no-ff)
pick "$dir" workflow_dispatch refs/heads/no-ff "$no_ff" "$early" --require-ancestor
check "it answers" "$(is "$status" 0)"
check "  and returns the first-parent base" "$(is "$out" "$early")"
check "the checkout can walk the required first-parent range" \
  "$(is "$(git -C "$dir" rev-list --first-parent --count "$early..HEAD")" 151)"
check "it leaves the history shallow after it finds the first-parent base" \
  "$(is "$(git -C "$dir" rev-parse --is-shallow-repository)" true)"

echo "control: an off-line base needs only the same range the registry reads"
check "the off-line base is the no-fast-forward merge's second parent" \
  "$(is "$(git_fixture -C "$origin" rev-parse "$no_ff^2")" "$no_ff_side")"
check "the off-line base is not on the merge's first-parent line" \
  "$(is "$(contains "$(git_fixture -C "$origin" rev-list --first-parent "$no_ff")" "^$no_ff_side\$")" false)"
dir=$(checkout no-ff)
pick "$dir" workflow_dispatch refs/heads/no-ff "$no_ff" "$no_ff_side" --require-ancestor
check "it answers" "$(is "$status" 0)"
check "  and returns the off-line ancestor for the registry check to refuse by domain rule" "$(is "$out" "$no_ff_side")"
check "every record in the required range has its expected parents" \
  "$(is "$(git -C "$dir" rev-list --first-parent --parents "$no_ff_side..HEAD")" \
    "$(git_fixture -C "$origin" rev-list --first-parent --parents "$no_ff_side..$no_ff")")"
check "it does not fetch the rest of the first-parent line to the root" \
  "$(is "$(git -C "$dir" rev-parse --is-shallow-repository)" true)"

# The changes job's base of a pull request's run is the first parent of the merge commit GitHub
# built; a dispatch of that same commit on a branch of its own (c-hits' dispatch at M) takes the
# merge base of the commit with main, which is that first parent too, so both runs key every
# base-reading target alike.
echo "case: a dispatch of a pull request's merge commit has the base that pull request's run had"
dir=$(checkout no-ff)
pick "$dir" pull_request refs/pull/7/merge "$no_ff" ''
check "the pull request's run answers" "$(is "$status" 0)"
check "  and its base is the merge commit's first parent, main's tip" "$(is "$out" "$main_tip")"
pr_base=$out
dir=$(checkout no-ff)
pick "$dir" workflow_dispatch refs/heads/no-ff "$no_ff" ''
check "the dispatch of the same commit answers" "$(is "$status" 0)"
check "  and its base is the pull request's" "$(is "$out" "$pr_base")"

echo "case: a target reads the merge group's base, main's commit under the group, as CI_BASE_SHA and can walk every entry ahead of its own"
dir=$(checkout "$queue2_ref")
pick "$dir" merge_group "refs/heads/$queue2_ref" "$entry2" ''
check "the changes job's run answers main's tip, not E1, the head of the group ahead" "$(is "$out" "$main_tip")"
group_base=$out
dir=$(checkout "$queue2_ref")
keyed "$dir" "$group_base" --require-ancestor
check "the shard's target answers" "$(is "$status" 0)"
check "  and its base is the one the plan names" "$(is "$out" "$group_base")"
check "  it names the base and where it came from" \
  "$(contains "$err" "^edited-migrations base: $group_base, the base the shard plan names (CI_BASE_SHA)\$")"
check "  the base is in the target's checkout" "$(holds "$dir" "$group_base")"
check "  both entries of the range, E1 and E2, read from the base to the group's head" \
  "$(is "$(git -C "$dir" rev-list --first-parent --reverse "$group_base..HEAD" | tr '\n' ' ')" "$entry $entry2 ")"
dir=$(checkout "$queue2_ref")
keyed "$dir" "$group_base"
check "without --require-ancestor it answers" "$(is "$status" 0)"
check "  with the same base" "$(is "$out" "$group_base")"
check "  and fetches the base alone, not the range" "$(is "$(git -C "$dir" rev-list --count HEAD)" 1)"

echo "case: the keyed mode reads no event: a dispatch of main with no migration-base still takes CI_BASE_SHA"
dir=$(checkout main)
KEYED_ENV=(GITHUB_EVENT_NAME=workflow_dispatch GITHUB_REF=refs/heads/main "GITHUB_SHA=$main_tip" MIGRATION_BASE=)
keyed "$dir" "$main_parent"
KEYED_ENV=()
check "it exits 0" "$(is "$status" 0)"
check "it answers the commit CI_BASE_SHA names" "$(is "$out" "$main_parent")"
check "it raises no error" "$(is "$(contains "$err" '::error::')" false)"

echo "case: an explicitly empty CI_BASE_SHA is malformed"
dir=$(checkout main)
keyed "$dir" ''
check "it exits 2, a check that could not be taken" "$(is "$status" 2)"
check "it names the malformed declared input" \
  "$(contains "$err" "^::error::CI_BASE_SHA is '', not a whole commit id: the shard plan holds the commit this script printed in the changes job\$")"
check "it prints no base" "$(is "$out" "")"
check "it fetches nothing: the checkout is still one commit deep" \
  "$(is "$(git -C "$dir" rev-list --count HEAD)" 1)"

echo "case: a CI_BASE_SHA that is no whole commit id is refused"
dir=$(checkout main)
keyed "$dir" main
check "it exits 2" "$(is "$status" 2)"
check "it prints no base" "$(is "$out" "")"
keyed "$dir" "${main_parent:0:12}"
check "a short commit id exits 2 too" "$(is "$status" 2)"

echo "case: with --require-ancestor the keyed mode refuses a base that is no ancestor of HEAD"
dir=$(checkout unrelated)
keyed "$dir" "$main_tip" --require-ancestor
check "it exits 2" "$(is "$status" 2)"
check "it names the base and HEAD" "$(contains "$err" "^::error::the base $main_tip is not an ancestor of $unrelated\$")"
check "it prints no base" "$(is "$out" "")"

# The merge queue's replacement run of a group (plan of INFRA-7843, #replacement): a
# workflow_dispatch on the group's queue branch whose step hands the script REPLACES_RUN and
# MERGE_GROUP_BASE, the base the replaced group's run recorded, as ci-replacement.sh accepted them.
# replaced <checkout> <ref> <sha> <recorded base> <migration-base> [<script>]: runs the script (or a
# control's copy) through pick, on such a dispatch that replaces run 47251097814.
replaced() {
  REPLACES_RUN=47251097814 MERGE_GROUP_BASE=$4 script=${6:-$script} pick "$1" workflow_dispatch "$2" "$3" "$5"
}
# The controls: found-again, a copy that reads no recorded base and takes the replacement for a
# dispatch of its branch, as the script did at 4e46160e; any-base, a copy that takes the recorded
# base without its ancestry. Each beside the fetch helper it runs.
for copy in found-again any-base; do
  mkdir -p "$work/$copy"
  cp "$script_dir/fetch-depth-if-shallow.sh" "$work/$copy/"
done
sed 's/^if \[ "\$event" = workflow_dispatch \] && \[ -n "\${REPLACES_RUN:-}" \]; then$/if false; then/' \
  "$script" > "$work/found-again/edited-migrations-base.sh"
sed '/^  deepen_until recorded_ready 64 "\$sha"$/d' "$script" > "$work/any-base/edited-migrations-base.sh"
chmod +x "$work/found-again/edited-migrations-base.sh" "$work/any-base/edited-migrations-base.sh"
for copy in found-again any-base; do
  if cmp -s "$script" "$work/$copy/edited-migrations-base.sh"; then
    check "the $copy control changes the script" false
  fi
done

# Main moves to E1 for these runs alone, as once the group ahead merged, and back after them.
echo "case: a replacement of a merge group takes the base its group recorded, after main moved, and can walk the group's range"
# The group behind E1 recorded main's tip M; main is E1 now, which a base found again would take.
# Negative control: the found-again copy, which answers E1.
git_fixture -C "$origin" update-ref refs/heads/main "$entry" "$main_tip"
dir=$(checkout "$queue2_ref")
replaced "$dir" "refs/heads/$queue2_ref" "$entry2" "$main_tip" ''
recorded_taken=$( [ "$status" -eq 0 ] && [ "$out" = "$main_tip" ] && echo true || echo false)
check "it answers the recorded base, main's tip when the group ran, not E1" "$recorded_taken"
check "it names the base and where it came from" \
  "$(contains "$err" "^edited-migrations base: $main_tip, the base the group of run 47251097814 recorded (MERGE_GROUP_BASE), which this workflow_dispatch run on refs/heads/$queue2_ref replaces\$")"
check "it finds no merge base with main" "$(is "$(contains "$err" 'the merge base of HEAD')" false)"
check "both entries of the range, E1 and E2, read from the base to the group's head" \
  "$(is "$(git -C "$dir" rev-list --first-parent --reverse "$main_tip..HEAD" | tr '\n' ' ')" "$entry $entry2 ")"
replaced "$dir" "refs/heads/$queue2_ref" "$entry2" "$main_tip" "$main_tip"
check "a migration-base that is the recorded base answers the same" \
  "$( [ "$status" -eq 0 ] && [ "$out" = "$main_tip" ] && echo true || echo false)"
dir=$(checkout "$queue2_ref")
replaced "$dir" "refs/heads/$queue2_ref" "$entry2" "$main_tip" '' "$work/found-again/edited-migrations-base.sh"
check "negative control: the found-again copy answers E1, main's tip now" \
  "$( [ "$recorded_taken" = true ] && [ "$status" -eq 0 ] && [ "$out" = "$entry" ] && echo true || echo false)"
git_fixture -C "$origin" update-ref refs/heads/main "$main_tip" "$entry"

echo "case: a replacement with no recorded base, or with a migration-base that is not it, exits 2 and finds none"
# Negative control: the found-again copy, which finds a base, or takes the migration-base.
dir=$(checkout "$queue2_ref")
replaced "$dir" "refs/heads/$queue2_ref" "$entry2" '' ''
none_refused=$( [ "$status" -eq 2 ] && [ -z "$out" ] && echo true || echo false)
check "no recorded base: it exits 2 and prints no base" "$none_refused"
check "no recorded base: it names MERGE_GROUP_BASE" \
  "$(contains "$err" "^::error::this workflow_dispatch run on refs/heads/$queue2_ref replaces run 47251097814, and MERGE_GROUP_BASE is '', not the whole commit id of the base that group recorded")"
replaced "$dir" "refs/heads/$queue2_ref" "$entry2" "${main_tip:0:12}" ''
check "a recorded base that is no whole commit id: it exits 2 and prints no base" \
  "$( [ "$status" -eq 2 ] && [ -z "$out" ] && echo true || echo false)"
replaced "$dir" "refs/heads/$queue2_ref" "$entry2" "$main_tip" "$early"
other_refused=$( [ "$status" -eq 2 ] && [ -z "$out" ] && echo true || echo false)
check "another migration-base: it exits 2 and prints no base" "$other_refused"
check "another migration-base: it names both" \
  "$(contains "$err" "^::error::this workflow_dispatch run on refs/heads/$queue2_ref names migration-base $early, and the group of run 47251097814, which it replaces, recorded the base $main_tip\$")"
replaced "$dir" "refs/heads/$queue2_ref" "$entry2" '' '' "$work/found-again/edited-migrations-base.sh"
check "negative control: the found-again copy finds a base where none is recorded" \
  "$( [ "$none_refused" = true ] && [ "$status" -eq 0 ] && [ -n "$out" ] && echo true || echo false)"
replaced "$dir" "refs/heads/$queue2_ref" "$entry2" "$main_tip" "$early" "$work/found-again/edited-migrations-base.sh"
check "negative control: the found-again copy takes the other migration-base" \
  "$( [ "$other_refused" = true ] && [ "$status" -eq 0 ] && [ "$out" = "$early" ] && echo true || echo false)"

echo "case: a replacement whose recorded base is no ancestor of the group's head exits 2"
# Negative control: the any-base copy, which takes the recorded base without its ancestry.
dir=$(checkout "$queue2_ref")
replaced "$dir" "refs/heads/$queue2_ref" "$entry2" "$unrelated" ''
unrelated_refused=$( [ "$status" -eq 2 ] && [ -z "$out" ] && echo true || echo false)
check "it exits 2 and prints no base" "$unrelated_refused"
check "it names the base and the head" "$(contains "$err" "^::error::the base $unrelated is not an ancestor of $entry2\$")"
dir=$(checkout "$queue2_ref")
replaced "$dir" "refs/heads/$queue2_ref" "$entry2" "$unrelated" '' "$work/any-base/edited-migrations-base.sh"
check "negative control: the any-base copy answers it" \
  "$( [ "$unrelated_refused" = true ] && [ "$status" -eq 0 ] && [ "$out" = "$unrelated" ] && echo true || echo false)"

echo "control: a dispatch of the queue branch that replaces no run finds its merge base with main"
dir=$(checkout "$queue2_ref")
pick "$dir" workflow_dispatch "refs/heads/$queue2_ref" "$entry2" ''
check "it answers main's tip" "$( [ "$status" -eq 0 ] && [ "$out" = "$main_tip" ] && echo true || echo false)"

# A pull request stacked on another's branch has that branch's head as its base, and rule 10 of
# check-ci-images.sh judges the browser image's recipe against the commit of main under it.
echo "case: with --main-merge-base the keyed mode prints the merge base with main of a base on a branch off main"
dir=$(checkout main)
keyed "$dir" "$feature" --main-merge-base
check "it answers" "$(is "$status" 0)"
check "the base is the fork point, the newest commit of main the branch holds" "$(is "$out" "$fork")"
check "it names the base and why" \
  "$(contains "$err" "^edited-migrations base: $fork, the merge base of CI_BASE_SHA $feature with main $main_tip: the newest commit of main that base holds, which --main-merge-base asks for\$")"
check "it raises no error" "$(is "$(contains "$err" '::error::')" false)"
check "the merge base is in the checkout" "$(holds "$dir" "$fork")"

echo "case: with --main-merge-base a keyed base on main is its own merge base"
dir=$(checkout main)
keyed "$dir" "$main_parent" --main-merge-base
check "it answers" "$(is "$status" 0)"
check "the base is the commit CI_BASE_SHA names" "$(is "$out" "$main_parent")"
check "it names that commit as the merge base" \
  "$(contains "$err" "^edited-migrations base: $main_parent, the merge base of CI_BASE_SHA $main_parent with main $main_tip: ")"

echo "case: with --main-merge-base a keyed base whose whole history shares no commit with main is refused"
dir=$(checkout main)
keyed "$dir" "$unrelated" --main-merge-base
check "it exits 2, a check that could not be taken" "$(is "$status" 2)"
check "it names both commits" \
  "$(contains "$err" "^::error::CI_BASE_SHA $unrelated and main $main_tip share no commit, so no commit of main is under that base\$")"
check "it prints no base" "$(is "$out" "")"

echo "case: --main-merge-base without CI_BASE_SHA is refused"
dir=$(checkout main)
pick "$dir" pull_request refs/pull/7/merge "$main_tip" '' --main-merge-base
check "it exits 2" "$(is "$status" 2)"
check "it names the missing CI_BASE_SHA" \
  "$(contains "$err" '^::error::--main-merge-base prints the merge base of CI_BASE_SHA with main, and this run sets no CI_BASE_SHA$')"
check "it prints no base" "$(is "$out" "")"
check "it fetches nothing: the checkout is still one commit deep" \
  "$(is "$(git -C "$dir" rev-list --count HEAD)" 1)"

# whole_clone <branch>: a whole clone of <branch>, its every commit with its parents, as a
# developer's clone, and each worktree that shares it, holds the history; prints the directory.
whole_clone() {
  local dir
  dir=$(mktemp -d "$work/whole.XXXXXX")
  git_fixture clone -q --no-tags --single-branch --branch "$1" "file://$origin" "$dir"
  echo "$dir"
}

stays_whole() {
  [ "$(git -C "$1" rev-parse --is-shallow-repository)" = false ] &&
    [ "$(git -C "$1" rev-list --count "$2")" = "$(git_fixture -C "$origin" rev-list --count "$2")" ] &&
    echo true || echo false
}

echo "case: in a whole clone, a push compares with the tip's first parent and the clone stays whole"
dir=$(whole_clone main)
pick "$dir" push refs/heads/main "$main_tip" ''
check "it answers" "$(is "$status" 0)"
check "the base is the tip's first parent" "$(is "$out" "$main_parent")"
check "the clone is not shallow, and main's 1200 commits all still read" "$(stays_whole "$dir" "$main_tip")"

echo "case: in a whole clone, a migration-base named on a branch's dispatch is the base and the clone stays whole"
dir=$(whole_clone feature)
pick "$dir" workflow_dispatch refs/heads/feature "$feature" "$early"
check "it answers" "$(is "$status" 0)"
check "the base is the commit named" "$(is "$out" "$early")"
check "the clone is not shallow, and the branch's whole history still reads" "$(stays_whole "$dir" "$feature")"

# The two-path branch, whose base a shallow checkout settles at the third fetch while still
# shallow: a fetch with a depth would leave the whole clone shallow too, as a real main, far longer
# than any of the fetches, leaves it.
echo "case: in a whole clone, a branch's dispatch compares with the merge base of the whole histories and the clone stays whole"
dir=$(whole_clone two-paths)
pick "$dir" workflow_dispatch refs/heads/two-paths "$two_paths" ''
check "it answers" "$(is "$status" 0)"
check "the base is the newer commit of main" "$(is "$out" "$newer")"
check "it names the base and why" \
  "$(contains "$err" "^edited-migrations base: $newer, the merge base of HEAD $two_paths with main $main_tip: ")"
check "main is fetched whole: its 1200 commits all read" "$(stays_whole "$dir" "$main_tip")"
check "the clone is not shallow, and the branch's whole history still reads" "$(stays_whole "$dir" "$two_paths")"

summary "the base the edited-migrations check compares each run's tree with"
