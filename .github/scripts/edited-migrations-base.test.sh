#!/usr/bin/env bash
set -euo pipefail
shopt -s inherit_errexit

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
git_fixture -C "$origin" config uploadpack.allowReachableSHA1InWant true
git_fixture -C "$origin" config uploadpack.allowFilter true
stream="$work/history.fi"
: > "$stream"
mark=0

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
line 20 'two paths, the long one' "$newer_mark"
long_mark=$mark
commit 'two paths, the short one' "$later_mark"
short_mark=$mark
commit 'Merge the short path' "$long_mark" "$short_mark"
two_paths_mark=$mark
line 3 'no-fast-forward side' "$early_mark"
no_ff_side_mark=$mark
commit 'Merge no-fast-forward side into main' "$main_tip_mark" "$no_ff_side_mark"
no_ff_mark=$mark
commit 'merge group entry' "$main_tip_mark"
entry_mark=$mark
commit 'merge group entry 2' "$entry_mark"
entry2_mark=$mark
commit 'merge group entry 3' "$entry2_mark"
entry3_mark=$mark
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
staging_ref="automation/merge-bot/019404f0-0000-7000-8000-000000000001/1"
runner_staging_ref="automation/merge-bot-run/019404f0-0000-7000-8000-000000000002/1"
unrelated=${shas[$unrelated_mark]}
{
  printf 'update refs/heads/%s %s\n' main "$main_tip" feature "$feature" merged "$merged" \
    no-ff "$no_ff" two-paths "$two_paths" "$queue_ref" "$entry" "$queue2_ref" "$entry2" \
    "$queue3_ref" "$entry3" "$staging_ref" "$entry2" "$runner_staging_ref" "$entry2" unrelated "$unrelated" \
    force-march/batch "$batch" root "$root"
  printf 'delete refs/fixture/commits\n'
} > "$work/refs"
git_fixture -C "$origin" update-ref --stdin < "$work/refs"

stubs="$work/stubs"
mkdir -p "$stubs"
for tool in pkill pgrep; do
  printf '#!/usr/bin/env bash\necho "%s $*" >> "%s/calls"\nexit 1\n' "$tool" "$stubs" > "$stubs/$tool"
  chmod +x "$stubs/$tool"
done

shallow_checkout() {
  local dir
  dir=$(mktemp -d "$work/checkout.XXXXXX")
  git_fixture clone -q --depth=1 --no-tags --single-branch --branch "$1" "file://$origin" "$dir"
  echo "$dir"
}

fresh_checkout() {
  local dir
  dir=$(shallow_checkout "$1")
  (cd "$dir" && PATH="$stubs:$PATH" GIT_CONFIG_GLOBAL=/dev/null GIT_CONFIG_NOSYSTEM=1 "$history_script") > /dev/null
  echo "$dir"
}

checkout() {
  local key
  key="$(tr / _ <<< "$1")@$(git_fixture -C "$origin" rev-parse refs/heads/main)"
  mkdir -p "$work/made"
  [ -L "$work/made/$key" ] || ln -s "$(fresh_checkout "$1")" "$work/made/$key"
  readlink "$work/made/$key"
}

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

stored() {
  local objects
  objects=$(git -C "$1" cat-file --batch-all-objects --batch-check='%(objectname)' 2> /dev/null) || {
    echo unreadable
    return
  }
  grep -qxF -- "$2" <<< "$objects" && echo true || echo false
}

holds() { stored "$1" "$2"; }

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

echo "case: a merge group behind another compares with main's tip M, not with E1, the head of the group ahead"
dir=$(checkout "$queue2_ref")
pick "$dir" merge_group "refs/heads/$queue2_ref" "$entry2" ''
check "it answers" "$(is "$status" 0)"
check "the base is main's tip, not the first entry" "$(is "$out" "$main_tip")"
check "it names the base and why" \
  "$(contains "$err" "^edited-migrations base: $main_tip, the merge base of HEAD $entry2 with main $main_tip: a merge group lands onto main, ")"
check "both queue entries are in the checked history" \
  "$(is "$(git -C "$dir" rev-list --first-parent --count "$out..HEAD")" 2)"

echo "case: the merge bot's staging push of a chained group checks from main, not from the group ahead"
dir=$(checkout "$staging_ref")
pick "$dir" push "refs/heads/$staging_ref" "$entry2" ''
check "it answers" "$(is "$status" 0)"
check "the base is main's tip, not the group ahead's head" "$(is "$out" "$main_tip")"
check "it names the base and why" \
  "$(contains "$err" "^edited-migrations base: $main_tip, the merge base of HEAD $entry2 with main $main_tip: a staging is a merge group of the bot's: ")"
check "both chained entries are in the checked history" \
  "$(is "$(git -C "$dir" rev-list --first-parent --count "$out..HEAD")" 2)"
echo "case: the merge bot's runner staging push of a chained group checks from main, not from the group ahead"
dir=$(checkout "$runner_staging_ref")
pick "$dir" push "refs/heads/$runner_staging_ref" "$entry2" ''
check "it answers" "$(is "$status" 0)"
check "the base is main's tip, not the group ahead's head" "$(is "$out" "$main_tip")"
check "it names the base and why" \
  "$(contains "$err" "^edited-migrations base: $main_tip, the merge base of HEAD $entry2 with main $main_tip: a staging is a merge group of the bot's: ")"
dir=$(checkout "$queue2_ref")
pick "$dir" push "refs/heads/$queue2_ref" "$entry2" ''
check "a push of another branch compares with its first parent" "$(is "$out" "$entry")"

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
