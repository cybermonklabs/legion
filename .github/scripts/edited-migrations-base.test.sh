#!/usr/bin/env bash
# Tests for `edited-migrations-base.sh`: the base ci.yaml measures a run's tree against, for each
# event a run of it starts on.
#
# Each case gives the script the repository a job of ci.yaml runs it in: a clone one commit deep
# at the commit the run tests, as actions/checkout leaves it (over file://, so git honours
# --depth), with the real .github/scripts/fetch-main-history.sh run in it, as the job's step
# "Fetch HEAD's and main's history, without their files" does. That leaves a partial clone holding
# HEAD's and main's whole history and no file of an older commit, and the script then reads git
# and fetches nothing. The fixture's history has the real shapes: a main that is one line of
# commits, as the queue lands them; a branch forked from it; a branch that merged main after it
# forked; a branch that holds a newer commit of main along a long path beside a short path to an
# older one, whose merge base is the newer one; a merge queue of three groups, each entry's commit
# on the one ahead of it and the first on main's tip; a no-fast-forward merge, whose second parent
# is off main's first-parent line; a merge train's batch that merged main's tip as a second
# parent; and a history that shares no commit with main.
#
# The cases that prove the script reads the history rather than fetching it give it a repository
# that lacks what it needs: a checkout the history step never ran in, which is shallow; one whose
# fetch brought HEAD's history alone, so refs/remotes/origin/main names nothing; and a
# migration-base no commit of the repository. Each is refused by name, because a fetch here would
# hide a job that skipped the history step and would make a developer's whole clone shallow. One
# case gives the script a git whose merge-base fails with 128 rather than answers.
# Three cases run the script in a whole clone instead, as a developer's clone or worktree is: each
# finds the same base and leaves the clone whole. The last three write the no-base fact outside
# Actions only, and only for a run with no base.
#
# Run from anywhere: .github/scripts/edited-migrations-base.test.sh
# CI runs it as //.github/scripts:edited_migrations_base_test, in a test leg of ci.yaml.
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

script_dir=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
script="$script_dir/edited-migrations-base.sh"
history_script="$script_dir/fetch-main-history.sh"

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
# GitHub serves any commit reachable from a ref by its sha, and a filtered fetch; a bare repository
# serves only its tips, and no filter, unless told otherwise.
git_fixture -C "$origin" config uploadpack.allowReachableSHA1InWant true
git_fixture -C "$origin" config uploadpack.allowFilter true
stream="$work/history.fi"
: > "$stream"
mark=0

# commit <text> [<parent mark> [<merge mark>]]: a commit whose 0001_init.sql holds <text>, so each
# commit's file is an object of its own, and a case tells a commit the checkout holds the file of
# from one it does not.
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
    printf 'M 100644 inline 0001_init.sql\ndata <<EOF\n%s\nEOF\n\n' "$1"
  } >> "$stream"
}

line() {
  local count=$1 label=$2 parent=${3:-} i
  for ((i = 1; i <= count; i++)); do
    commit "$label $i" "$parent"
    parent=$mark
  done
}

# Main: one line of commits with the branches' fork points in it. The counts are small, since no
# reader of this history walks it by a depth any more: every repository a case builds holds each
# history whole.
line 5 'main, below the branches'
line 5 'main, early' "$mark"
early_mark=$mark
line 5 'main, up to the fork' "$early_mark"
fork_mark=$mark
line 5 'main, after the fork' "$fork_mark"
later_mark=$mark
line 5 'main, late' "$later_mark"
newer_mark=$mark
line 5 'main, latest' "$newer_mark"
main_tip_mark=$mark
line 10 'feature' "$fork_mark"
feature_mark=$mark
line 3 'merged branch, before the merge' "$early_mark"
commit 'Merge main into the branch' "$mark" "$later_mark"
line 2 'merged branch, after the merge' "$mark"
merged_mark=$mark
# A branch that holds main's newer commit through a long path of its own, and then merged a branch
# of one commit on an older commit of main: two paths back to main, and the merge base is the
# newer commit, the one only the long path reaches.
line 20 'two paths, the long one' "$newer_mark"
long_mark=$mark
commit 'two paths, the short one' "$later_mark"
short_mark=$mark
commit 'Merge the short path' "$long_mark" "$short_mark"
two_paths_mark=$mark
# An ordinary no-fast-forward merge keeps main as its first parent, and its second parent is off
# main's first-parent line.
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
# A merge train's batch, as on a force-march/ ref: commits on an older commit of main, a merge of
# main's tip as their second parent, and two commits after it. The run names main's tip as its
# migration-base, which is off the batch's first-parent line, so the range the registry reads runs
# down to the fork point.
line 6 'batch, before the merge' "$fork_mark"
commit 'Merge main into the batch' "$mark" "$main_tip_mark"
line 2 'batch, after the merge' "$mark"
batch_mark=$mark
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
entry=${shas[$entry_mark]}
entry2=${shas[$entry2_mark]}
entry3=${shas[$entry3_mark]}
no_ff_side=${shas[$no_ff_side_mark]}
no_ff=${shas[$no_ff_mark]}
batch=${shas[$batch_mark]}
root=$(git_fixture -C "$origin" rev-list --max-parents=0 "$main_tip")
queue_ref="gh-readonly-queue/main/pr-7-$feature"
queue2_ref="gh-readonly-queue/main/pr-8-$entry"
queue3_ref="gh-readonly-queue/main/pr-9-$entry2"
unrelated=${shas[$unrelated_mark]}
{
  printf 'update refs/heads/%s %s\n' main "$main_tip" feature "$feature" merged "$merged" \
    no-ff "$no_ff" two-paths "$two_paths" "$queue_ref" "$entry" "$queue2_ref" "$entry2" \
    "$queue3_ref" "$entry3" unrelated "$unrelated" force-march/batch "$batch" root "$root"
  printf 'delete refs/fixture/commits\n'
} > "$work/refs"
git_fixture -C "$origin" update-ref --stdin < "$work/refs"

# The stand-ins the history step runs beside git: its own pkill and pgrep would kill every git
# process of the machine the harness runs on, as fetch-main-history.test.sh says, so each records
# its arguments instead and finds no process. A case fails if the step ever calls one, since that
# means a fetch of the fixture origin did not complete.
stubs="$work/stubs"
mkdir -p "$stubs"
for tool in pkill pgrep; do
  printf '#!/usr/bin/env bash\necho "%s $*" >> "%s/calls"\nexit 1\n' "$tool" "$stubs" > "$stubs/$tool"
  chmod +x "$stubs/$tool"
done

# shallow_checkout <branch>: the tree actions/checkout leaves for a run on <branch>, one commit
# deep, in a directory of its own; prints the directory.
shallow_checkout() {
  local dir
  dir=$(mktemp -d "$work/checkout.XXXXXX")
  git_fixture clone -q --depth=1 --no-tags --single-branch --branch "$1" "file://$origin" "$dir"
  echo "$dir"
}

# fresh_checkout <branch>: that same tree with the history step run in it, as every job of ci.yaml
# that reads history runs it after its checkout; prints the directory.
fresh_checkout() {
  local dir
  dir=$(shallow_checkout "$1")
  (cd "$dir" && PATH="$stubs:$PATH" GIT_CONFIG_GLOBAL=/dev/null GIT_CONFIG_NOSYSTEM=1 "$history_script") > /dev/null
  echo "$dir"
}

# checkout <branch>: fresh_checkout's tree for <branch> and origin's main of the moment, made once
# and shared by the cases that read it, since the script writes nothing in it; prints the
# directory. A case that changes its checkout makes a fresh one.
checkout() {
  local key
  key="$(tr / _ <<< "$1")@$(git_fixture -C "$origin" rev-parse refs/heads/main)"
  mkdir -p "$work/made"
  [ -L "$work/made/$key" ] || ln -s "$(fresh_checkout "$1")" "$work/made/$key"
  readlink "$work/made/$key"
}

# pick <checkout> <event> <ref> <sha> <migration-base> [--require-ancestor]: sets the runner's
# inputs and captures the script's stdout, stderr and exit code. A timeout bounds a broken loop.
# GITHUB_ACTIONS is true, as in a run of ci.yaml, unless the case sets actions to another value.
pick() {
  local dir=$1 event=$2 ref=$3 sha=$4 base=$5
  shift 5
  set +e
  out=$(cd "$dir" && GITHUB_ACTIONS=${actions-true} GITHUB_EVENT_NAME=$event GITHUB_REF=$ref GITHUB_SHA=$sha MIGRATION_BASE=$base \
    GIT_CONFIG_GLOBAL=/dev/null GIT_CONFIG_NOSYSTEM=1 timeout 120 "$script" "$@" 2> "$work/err")
  status=$?
  set -e
  err=$(cat "$work/err")
}

# stored <checkout> <object id>: true when the checkout's own object store holds the object. The
# history step's fetch leaves the files out (--filter=blob:none), which makes the checkout a
# partial clone of origin, where git fetches any object it lacks from origin as it reads it: a read
# such as `git cat-file -e` would answer true for every object origin holds. The list of the
# store's objects reads no further than the store (git warns, on stderr, that it lists no object
# the remote holds, which is the point). A list git could not make answers neither true nor false.
stored() {
  local objects
  objects=$(git -C "$1" cat-file --batch-all-objects --batch-check='%(objectname)' 2> /dev/null) || {
    echo unreadable
    return
  }
  grep -qxF -- "$2" <<< "$objects" && echo true || echo false
}

# holds <checkout> <sha>: true when the commit is in the checkout, for the check to read.
holds() { stored "$1" "$2"; }

# file_of <commit>: the object of the commit's 0001_init.sql in the fixture origin.
file_of() { git_fixture -C "$origin" rev-parse "$1:0001_init.sql"; }

echo "fixture: the checkout a case runs in is what the history step leaves, and its shallow twin is what actions/checkout leaves"
dir=$(shallow_checkout feature)
check "actions/checkout's tree is shallow" "$(is "$(git -C "$dir" rev-parse --is-shallow-repository)" true)"
check "  and holds no commit of main beside the one it checked out" "$(is "$(holds "$dir" "$fork")" false)"
dir=$(fresh_checkout feature)
check "the history step leaves it whole" "$(is "$(git -C "$dir" rev-parse --is-shallow-repository)" false)"
check "  holding the branch's fork point" "$(holds "$dir" "$fork")"
check "  and main's tip at refs/remotes/origin/main" \
  "$(is "$(git -C "$dir" rev-parse -q --verify refs/remotes/origin/main)" "$main_tip")"
check "  without the files of the commits it brought" "$(is "$(stored "$dir" "$(file_of "$fork")")" false)"
check "  which a reader of such a file fetches from origin as it reads it" \
  "$(is "$(git -C "$dir" show "$fork:0001_init.sql" 2> /dev/null)" 'main, up to the fork 5')"

echo "case: a workflow_dispatch from a branch that names no migration-base compares with the branch's merge base with main"
dir=$(checkout feature)
pick "$dir" workflow_dispatch refs/heads/feature "$feature" ''
check "it answers" "$(is "$status" 0)"
check "the base is the fork point, the newest commit of main the branch holds" "$(is "$out" "$fork")"
check "it names the base and why" \
  "$(contains "$err" "^edited-migrations base: $fork, the merge base of HEAD $feature with main $main_tip: this workflow_dispatch run on refs/heads/feature names no migration-base, and a branch lands onto main\$")"
check "it raises no error" "$(is "$(contains "$err" '::error::')" false)"

echo "case: a branch that merged main after it forked compares with the commit of main it merged, not its fork point"
dir=$(checkout merged)
pick "$dir" workflow_dispatch refs/heads/merged "$merged" ''
check "it answers" "$(is "$status" 0)"
check "the base is the merged commit of main" "$(is "$out" "$later")"
check "it names the base and why" \
  "$(contains "$err" "^edited-migrations base: $later, the merge base of HEAD $merged with main $main_tip: ")"

echo "case: a branch with a long path to a newer commit of main and a short one to an older compares with the newer"
check "the merge base of the whole histories is the newer commit" \
  "$(is "$(git_fixture -C "$origin" merge-base "$two_paths" "$main_tip")" "$newer")"
dir=$(checkout two-paths)
# The CI step runs the script from packages/envoy, a directory below the checkout's root.
mkdir -p "$dir/packages/envoy"
pick "$dir/packages/envoy" workflow_dispatch refs/heads/two-paths "$two_paths" ''
check "it answers" "$(is "$status" 0)"
check "the base is the merge base of the whole histories, the newer commit of main" "$(is "$out" "$newer")"
check "it names the base and why" \
  "$(contains "$err" "^edited-migrations base: $newer, the merge base of HEAD $two_paths with main $main_tip: ")"

echo "case: a migration-base named on a branch's dispatch is the base, over the merge base"
dir=$(checkout feature)
pick "$dir" workflow_dispatch refs/heads/feature "$feature" "$early"
check "it answers" "$(is "$status" 0)"
check "the base is the commit named" "$(is "$out" "$early")"
check "it names the base and why" \
  "$(contains "$err" "^edited-migrations base: $early, the migration-base this workflow_dispatch run on refs/heads/feature names\$")"

echo "case: a branch whose whole history shares no commit with main is refused, naming the input that would settle it"
dir=$(checkout unrelated)
pick "$dir" workflow_dispatch refs/heads/unrelated "$unrelated" ''
check "it exits 2, a check that could not be taken" "$(is "$status" 2)"
check "it names both commits and the input" \
  "$(contains "$err" "^::error::HEAD $unrelated and main $main_tip share no commit, so this workflow_dispatch run on refs/heads/unrelated has no base to compare its migrations with; name one with -f migration-base=<commit>\$")"
check "it prints no base" "$(is "$out" "")"
check "it does not call that a failure of git merge-base" \
  "$(is "$(contains "$err" 'git merge-base .* exited')" false)"

echo "case: a git merge-base that fails rather than answers is named, with git's message"
# A git on PATH ahead of the real one that answers `git merge-base <a> <b>` with exit 128 and a
# message of its own, as a missing or unreadable object makes git do, and hands every other call
# to the real git. A broken object store cannot stand in here: in the partial clone the history
# step leaves, git tries to fetch a missing object from origin and, for a broken replace ref,
# retries without end.
broken_git="$work/broken-git"
mkdir -p "$broken_git"
real_git=$(command -v git)
cat > "$broken_git/git" <<STUB
#!/usr/bin/env bash
if [ "\$1" = merge-base ] && [ "\$2" != --is-ancestor ]; then
  echo "fatal: unable to read tree of \$3 (a planted fault)" >&2
  exit 128
fi
exec "$real_git" "\$@"
STUB
chmod +x "$broken_git/git"
dir=$(checkout feature)
PATH="$broken_git:$PATH" pick "$dir" workflow_dispatch refs/heads/feature "$feature" ''
check "it exits 2, a check that could not be taken" "$(is "$status" 2)"
check "it names git merge-base, both arguments and the code" \
  "$(contains "$err" "^::error::git merge-base HEAD $main_tip exited 128, not 0 (a base) or 1 (no base), so this workflow_dispatch run on refs/heads/feature could not tell its base; git's message is above\$")"
check "it prints git's own message" "$(contains "$err" "^fatal: unable to read tree of $main_tip (a planted fault)\$")"
check "it does not call the fault a history that shares no commit" "$(is "$(contains "$err" 'share no commit')" false)"
check "it prints no base" "$(is "$out" "")"

echo "control: a push to main compares with the first parent of the commit it checked out"
dir=$(checkout main)
pick "$dir" push refs/heads/main "$main_tip" ''
check "it answers" "$(is "$status" 0)"
check "the base is the tip's first parent" "$(is "$out" "$main_parent")"
check "it names the base and why" \
  "$(contains "$err" "^edited-migrations base: $main_parent, the first parent of $main_tip, the commit this push run checked out\$")"

echo "case: a commit with no first parent in the repository is refused, not fetched for"
dir=$(checkout root)
pick "$dir" push refs/heads/root "$root" ''
check "it exits 2, a check that could not be taken" "$(is "$status" 2)"
check "it names the commit and that it has no first parent" \
  "$(contains "$err" "^::error::HEAD $root, the commit this push run checked out, has no first parent this repository holds, so it has no base\$")"
check "it prints no base" "$(is "$out" "")"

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
check "both queue entries are in the checked history" \
  "$(is "$(git -C "$dir" rev-list --first-parent --count "$out..HEAD")" 2)"

echo "case: a dispatch of a stacked merge group must check from main, not from the preceding group"
for ancestor_flag in '' --require-ancestor; do
  # A narrower base: group 1's head, or the head itself. Neither is an ancestor of main's tip.
  for wrong in "$entry" "$entry2"; do
    dir=$(checkout "$queue2_ref")
    if [ -n "$ancestor_flag" ]; then
      pick "$dir" workflow_dispatch "refs/heads/$queue2_ref" "$entry2" "$wrong" "$ancestor_flag"
    else
      pick "$dir" workflow_dispatch "refs/heads/$queue2_ref" "$entry2" "$wrong"
    fi
    check "a narrower migration-base is refused" "$(is "$status" 2)"
    check "a refused base emits no base" "$(is "$out" "")"
    check "the refusal names the merge-group base it would narrow" \
      "$(contains "$err" "^::error::migration-base $wrong is not an ancestor of the merge-group base $main_tip, so the run would skip entries the group lands\$")"
  done
  # The merge base itself, and an older commit of main under it: both check every entry.
  for supplied in "$main_tip" "$early"; do
    dir=$(checkout "$queue2_ref")
    if [ -n "$ancestor_flag" ]; then
      pick "$dir" workflow_dispatch "refs/heads/$queue2_ref" "$entry2" "$supplied" "$ancestor_flag"
    else
      pick "$dir" workflow_dispatch "refs/heads/$queue2_ref" "$entry2" "$supplied"
    fi
    check "the merge base or an older commit of main is accepted" "$(is "$status" 0)"
    check "the base is main's merge base, not the supplied one" "$(is "$out" "$main_tip")"
    check "both queue entries are in the checked history" \
      "$(is "$(git -C "$dir" rev-list --first-parent --count "$out..HEAD")" 2)"
  done
done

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
# The bot read main's tip as the base; then main moved onto E1 before CI ran. The base the run
# was given is older than the merge base now, which still checks every entry left to land.
for supplied in "$entry" "$main_tip" "$early"; do
  dir=$(checkout "$queue2_ref")
  pick "$dir" workflow_dispatch "refs/heads/$queue2_ref" "$entry2" "$supplied" --require-ancestor
  check "after main moved, the dispatch accepts the base it was given" "$(is "$status" 0)"
  check "  and checks from main's new merge base" "$(is "$out" "$entry")"
done
dir=$(checkout "$queue2_ref")
pick "$dir" workflow_dispatch "refs/heads/$queue2_ref" "$entry2" "$entry2" --require-ancestor
check "after main moved, the head itself is still refused" "$(is "$status" 2)"
check "  and prints nothing" "$(is "$out" "")"
git_fixture -C "$origin" update-ref refs/heads/main "$main_tip" "$entry"

echo "control: a workflow_dispatch on main that names no migration-base still exits 2"
dir=$(checkout main)
pick "$dir" workflow_dispatch refs/heads/main "$main_tip" ''
check "it exits 2, a check that could not be taken" "$(is "$status" 2)"
check "it names the input main-bypass-check.yaml passes" \
  "$(contains "$err" '^::error::this workflow_dispatch run names no migration-base, so the check cannot tell which commits it lands; main-bypass-check.yaml passes the commit main pointed at before the push$')"
check "it prints no base" "$(is "$out" "")"

echo "control: a workflow_dispatch on main that names a migration-base compares with it"
dir=$(checkout main)
pick "$dir" workflow_dispatch refs/heads/main "$main_tip" "$early"
check "it answers" "$(is "$status" 0)"
check "the base is the commit named" "$(is "$out" "$early")"
check "it names the base and why" \
  "$(contains "$err" "^edited-migrations base: $early, the migration-base this workflow_dispatch run on refs/heads/main names\$")"

echo "case: a main bypass dispatch's pinned base is checked against the dispatched head"
for pinned_base in "$main_parent" "$early"; do
  dir=$(checkout main)
  pick "$dir" workflow_dispatch refs/heads/main "$main_tip" "$pinned_base" --require-ancestor
  check "it accepts the pinned base" "$(is "$status" 0)"
  check "it returns the pinned base" "$(is "$out" "$pinned_base")"
  check "the registry check can read the merge base" \
    "$(is "$(git -C "$dir" merge-base HEAD "$pinned_base" || true)" "$pinned_base")"
done

echo "case: a base for the registry check must be an ancestor of the dispatched head"
dir=$(checkout unrelated)
pick "$dir" workflow_dispatch refs/heads/unrelated "$unrelated" "$main_tip" --require-ancestor
check "it refuses an unrelated base" "$(is "$status" 2)"
check "it names the base and the head" \
  "$(contains "$err" "^::error::migration-base $main_tip is not an ancestor of $unrelated\$")"
check "it prints no base" "$(is "$out" "")"

echo "control: a first-parent base far below the head is accepted, and its whole range reads"
check "the no-fast-forward merge keeps main as its first parent" \
  "$(is "$(git_fixture -C "$origin" rev-parse "$no_ff^1")" "$main_tip")"
dir=$(checkout no-ff)
pick "$dir" workflow_dispatch refs/heads/no-ff "$no_ff" "$early" --require-ancestor
check "it accepts the first-parent base" "$(is "$status" 0)"
check "it returns the first-parent base" "$(is "$out" "$early")"
check "the checkout can walk the required first-parent range" \
  "$(is "$(git -C "$dir" rev-list --first-parent --count "$early..HEAD")" \
    "$(git_fixture -C "$origin" rev-list --first-parent --count "$early..$no_ff")")"

echo "control: an off-line base is an ancestor too, and the registry's range reads whole"
check "the off-line base is the no-fast-forward merge's second parent" \
  "$(is "$(git_fixture -C "$origin" rev-parse "$no_ff^2")" "$no_ff_side")"
check "the off-line base is not on the merge's first-parent line" \
  "$(is "$(contains "$(git_fixture -C "$origin" rev-list --first-parent "$no_ff")" "^$no_ff_side\$")" false)"
dir=$(checkout no-ff)
pick "$dir" workflow_dispatch refs/heads/no-ff "$no_ff" "$no_ff_side" --require-ancestor
check "it returns the off-line ancestor for the registry check to refuse by domain rule" "$(is "$status" 0)"
check "  and prints that ancestor" "$(is "$out" "$no_ff_side")"
check "every record in the required range has its expected parents" \
  "$(is "$(git -C "$dir" rev-list --first-parent --parents "$no_ff_side..HEAD")" \
    "$(git_fixture -C "$origin" rev-list --first-parent --parents "$no_ff_side..$no_ff")")"

echo "fixture: the batch's migration-base is off its first-parent line, above the fork point its range runs down to"
check "main's tip is not on the batch's first-parent line" \
  "$(is "$(contains "$(git_fixture -C "$origin" rev-list --first-parent "$batch")" "^$main_tip\$")" false)"

echo "case: a batch's dispatch reads the history its range needs from the checkout"
dir=$(checkout force-march/batch)
pick "$dir" workflow_dispatch refs/heads/force-march/batch "$batch" "$main_tip" --require-ancestor
check "it answers" "$(is "$status" 0)"
check "the base is the migration-base named" "$(is "$out" "$main_tip")"
check "the registry's range reads whole: HEAD's first-parent line down to the fork point" \
  "$(is "$(git -C "$dir" rev-list --first-parent --parents "$main_tip..HEAD")" \
    "$(git_fixture -C "$origin" rev-list --first-parent --parents "$main_tip..$batch")")"

# The three cases the one-fetch design turns on: the script reads the history a job's step fetched,
# so it refuses a repository that lacks what it needs instead of fetching, which would hide a job
# that skipped that step and would make a developer's whole clone shallow.
echo "case: a checkout the history step never ran in is shallow, and every event is refused by name"
for row in "push refs/heads/main $main_tip main" "merge_group refs/heads/$queue2_ref $entry2 $queue2_ref"; do
  read -r event ref sha branch <<< "$row"
  dir=$(shallow_checkout "$branch")
  pick "$dir" "$event" "refs/heads/$ref" "$sha" ''
  check "a $event run in a shallow checkout exits 2" "$(is "$status" 2)"
  check "  naming the commit and the step that fetches the history" \
    "$(contains "$err" "^::error::this repository is shallow (git rev-parse --is-shallow-repository printed 'true'), so its history ends at a cut and the base of $sha cannot be read from it: a job of ci.yaml runs .github/scripts/fetch-main-history.sh after its checkout, which fetches HEAD's and main's whole history\$")"
  check "  and prints no base" "$(is "$out" "")"
  check "  and fetches nothing: the checkout is still one commit deep" \
    "$(is "$(git -C "$dir" rev-list --count HEAD)" 1)"
done

echo "case: a checkout whose fetch brought HEAD's history but no main is refused by name"
dir=$(shallow_checkout "$queue2_ref")
git -C "$dir" fetch -q --no-tags --filter=blob:none --unshallow origin "$entry2"
check "the checkout is whole" "$(is "$(git -C "$dir" rev-parse --is-shallow-repository)" false)"
check "  and names no origin/main" "$(is "$(git -C "$dir" rev-parse -q --verify refs/remotes/origin/main || echo none)" none)"
pick "$dir" merge_group "refs/heads/$queue2_ref" "$entry2" ''
check "it exits 2, a check that could not be taken" "$(is "$status" 2)"
check "it names the ref and the script that fetches it" \
  "$(contains "$err" "^::error::refs/remotes/origin/main names no commit this repository holds, so this merge_group run has no main to find its base on: .github/scripts/fetch-main-history.sh fetches it\$")"
check "it prints no base" "$(is "$out" "")"

echo "case: a migration-base no commit of the repository is refused by name"
dir=$(checkout feature)
pick "$dir" workflow_dispatch refs/heads/feature "$feature" 1111111111111111111111111111111111111111
check "it exits 2, a check that could not be taken" "$(is "$status" 2)"
check "it names the commit it cannot read" \
  "$(contains "$err" "^::error::migration-base 1111111111111111111111111111111111111111 names no commit this repository holds, so this workflow_dispatch run on refs/heads/feature cannot check from it\$")"
check "it prints no base" "$(is "$out" "")"

# Origin holds the merged branch's tip, which neither the feature branch's history nor main's
# holds, so the history step leaves the checkout a partial clone that lacks a commit origin can
# serve. Git would fetch it from origin the moment a read names it; the script must refuse it.
echo "case: a migration-base the checkout lacks and origin holds is refused, and is not fetched"
dir=$(fresh_checkout feature)
check "the control holds: the checkout is a partial clone of origin" \
  "$(is "$(git -C "$dir" config remote.origin.promisor)" true)"
check "  and lacks the merged branch's tip" "$(is "$(holds "$dir" "$merged")" false)"
pick "$dir" workflow_dispatch refs/heads/feature "$feature" "$merged"
check "it exits 2, a check that could not be taken" "$(is "$status" 2)"
check "it names the commit the repository does not hold" \
  "$(contains "$err" "^::error::migration-base $merged names no commit this repository holds, so this workflow_dispatch run on refs/heads/feature cannot check from it\$")"
check "it prints no base" "$(is "$out" "")"
check "it fetches nothing: the checkout still lacks the merged branch's tip" "$(is "$(holds "$dir" "$merged")" false)"

# whole_clone <branch>: a whole clone checked out at <branch>, every branch's commits with their
# parents and files and main at refs/remotes/origin/main, as a developer's clone, and each worktree
# that shares it, holds them; prints the directory.
whole_clone() {
  local dir
  dir=$(mktemp -d "$work/whole.XXXXXX")
  git_fixture clone -q --no-tags --branch "$1" "file://$origin" "$dir"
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
check "the clone is not shallow, and main's whole history still reads" "$(stays_whole "$dir" "$main_tip")"
check "the tip's files are still in the clone" "$(stored "$dir" "$(file_of "$main_tip")")"

echo "case: in a whole clone, a migration-base named on a branch's dispatch is the base and the clone stays whole"
dir=$(whole_clone feature)
pick "$dir" workflow_dispatch refs/heads/feature "$feature" "$early"
check "it answers" "$(is "$status" 0)"
check "the base is the commit named" "$(is "$out" "$early")"
check "the clone is not shallow, and the branch's whole history still reads" "$(stays_whole "$dir" "$feature")"

echo "case: in a whole clone, a branch's dispatch compares with the merge base of the whole histories and the clone stays whole"
dir=$(whole_clone two-paths)
pick "$dir" workflow_dispatch refs/heads/two-paths "$two_paths" ''
check "it answers" "$(is "$status" 0)"
check "the base is the newer commit of main" "$(is "$out" "$newer")"
check "it names the base and why" \
  "$(contains "$err" "^edited-migrations base: $newer, the merge base of HEAD $two_paths with main $main_tip: ")"
check "the clone is not shallow, and the branch's whole history still reads" "$(stays_whole "$dir" "$two_paths")"

# The no-base fact (CI_COMPARISON_KIND=none, #8626's readers): written for a run with no base alone.
echo "case: a run outside GitHub Actions that names no event has no base, and the script prints the no-base fact"
dir=$(checkout main)
actions='' pick "$dir" '' '' '' ''
check "it answers" "$(is "$status" 0)"
check "it prints the no-base fact and nothing else" "$(is "$out" "CI_COMPARISON_KIND=none")"
check "it says why" "$(contains "$err" '^edited-migrations base: none: this run is outside GitHub Actions and names no event')"
check "it reads no repository: a shallow checkout answers the same" \
  "$(is "$(actions='' pick "$(shallow_checkout main)" '' '' '' '' && echo "$out")" "CI_COMPARISON_KIND=none")"

echo "case: a run in GitHub Actions that names no event fails, and prints neither a base nor the no-base fact"
actions=true pick "$dir" '' '' "$main_tip" ''
check "it fails" "$(is "$([ "$status" -ne 0 ] && echo failed || echo passed)" failed)"
check "it prints nothing on stdout" "$(is "$out" "")"

echo "case: a run with a base prints its sha alone, with no CI_COMPARISON_KIND, outside Actions too"
actions='' pick "$dir" push refs/heads/main "$main_tip" ''
check "it answers" "$(is "$status" 0)"
check "it prints the tip's first parent and nothing else" "$(is "$out" "$main_parent")"

echo "control: every history step the cases ran completed on its first attempt"
check "no pkill or pgrep was called" \
  "$(is "$(cat "$stubs/calls" 2> /dev/null || echo none)" none)"

summary "the base the edited-migrations check compares each run's tree with"
