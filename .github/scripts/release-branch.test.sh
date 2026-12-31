#!/usr/bin/env bash
# Tests release-branch.sh against a local origin and a gh that answers from files.
set -euo pipefail
shopt -s inherit_errexit

script_dir=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
script="$script_dir/release-branch.sh"
work=$(mktemp -d)
trap 'rm -rf -- "$work"' EXIT
export GIT_CONFIG_GLOBAL=/dev/null GIT_CONFIG_NOSYSTEM=1 GITHUB_REPOSITORY=example/project

# shellcheck source=bazel/sh/test-lib.sh
source "$script_dir/../../bazel/sh/test-lib.sh"

# gh api [--paginate --slurp] <path>: the file $GH_ANSWERS/<path with / ? = & as _>, else a 404.
# A file that starts with "fail " answers that line as the error, with exit 1.
mkdir -p "$work/bin"
cat > "$work/bin/gh" <<'SH'
#!/usr/bin/env bash
[ "$1" = api ] || exit 2
shift
[ "${1:-}" != --paginate ] || { [ "$2" = --slurp ] || exit 2; shift 2; }
[ $# -eq 1 ] || exit 2
printf '%s\n' "$1" >> "$GH_CALLS"
file=$GH_ANSWERS/$(printf '%s' "$1" | tr '/?=&' '____')
if [ ! -f "$file" ]; then echo 'gh: Not Found (HTTP 404)' >&2; exit 1; fi
if [[ $(head -c 5 "$file") == 'fail ' ]]; then sed -n '1s/^fail //p' "$file" >&2; exit 1; fi
cat "$file"
SH
chmod +x "$work/bin/gh"
export PATH="$work/bin:$PATH" GH_CALLS="$work/gh-calls"

branch=release/legion-envoy-59.3.x
origin=$work/origin.git
seed=$work/seed
git init -q --bare -b main "$origin"
git init -q -b main "$seed"
git -C "$seed" config user.name Release
git -C "$seed" config user.email release@example.invalid
git -C "$seed" config commit.gpgsign false
git -C "$seed" config tag.gpgSign false
git -C "$seed" remote add origin "$origin"
commit() {
  printf '%s\n' "$1" > "$seed/file"
  git -C "$seed" add file
  git -C "$seed" commit -qm "$1"
  git -C "$seed" rev-parse HEAD
}
c0=$(commit main-0)
base=$(commit main-1)
git -C "$seed" tag legion-envoy-v59.3.0 "$base"
main_after=$(commit main-2)
git -C "$seed" checkout -q -b "$branch" "$base"
r1=$(commit repair-1)
r2=$(commit repair-2)
git -C "$seed" push -q origin main "$branch" legion-envoy-v59.3.0
tree() { git -C "$seed" log -1 --format=%T "$1"; }
h1=1111111111111111111111111111111111111111
h2=2222222222222222222222222222222222222222

answer() { printf '%s\n' "$2" > "$GH_ANSWERS/$(printf '%s' "$1" | tr '/?=&' '____')"; }
pull_answers() {
  local merge=$1 number=$2 head=$3 tree=$4
  answer "repos/example/project/commits/$merge/pulls?per_page=100" \
    "[[{\"number\":$number,\"merged_at\":\"2026-12-30T00:00:00Z\",\"merge_commit_sha\":\"$merge\",\"base\":{\"ref\":\"$branch\"}}]]"
  answer "repos/example/project/pulls/$number" \
    "{\"merged\":true,\"merge_commit_sha\":\"$merge\",\"base\":{\"ref\":\"$branch\"},\"head\":{\"sha\":\"$head\"},\"user\":{\"login\":\"alice\"}}"
  answer "repos/example/project/pulls/$number/reviews?per_page=100" \
    '[[{"id":1,"user":{"login":"alice"},"state":"COMMENTED"},{"id":2,"user":{"login":"bob"},"state":"APPROVED"}]]'
  answer "repos/example/project/commits/$head/check-runs?check_name=ci&filter=latest&per_page=100" \
    '[{"total_count":1,"check_runs":[{"name":"ci","app":{"id":15368},"status":"completed","conclusion":"success"}]}]'
  answer "repos/example/project/git/commits/$head" "{\"sha\":\"$head\",\"tree\":{\"sha\":\"$tree\"}}"
}
# A fresh answer set and checkout for each case; the origin's tags are reset to the base tag alone.
fresh() {
  export GH_ANSWERS="$work/answers-$1"
  rm -rf "$GH_ANSWERS" "$work/checkout" "$GH_CALLS" "$work/summary"
  mkdir -p "$GH_ANSWERS"
  pull_answers "$r1" 11 "$h1" "$(tree "$r1")"
  pull_answers "$r2" 12 "$h2" "$(tree "$r2")"
  git -C "$origin" for-each-ref --format='%(refname)' refs/tags/ | while read -r ref; do
    [ "$ref" = refs/tags/legion-envoy-v59.3.0 ] || git -C "$origin" update-ref -d "$ref"
  done
  git clone -q "$origin" "$work/checkout"
}
run() {
  set +e
  out=$(cd "$work/checkout" && GITHUB_STEP_SUMMARY="$work/summary" "$script" "$@" 2>&1)
  rc=$?
  set -e
}
refused() { [ "$rc" = 1 ] && contains "$out" "^::error::release-branch.sh: $1" || echo false; }

echo "case: a branch of two reviewed repairs whose ci passed builds the first patch"
fresh good
run check "$branch" "$r2"
check "exits 0 and names the commit, branch, base tag, version and tag" "$(is "$rc|$out" "0|commit=$r2
branch=refs/heads/$branch
base_tag=legion-envoy-v59.3.0
version=59.3.1
tag=legion-envoy-v59.3.1")"
check "the summary lists each pull request with its approver" \
  "$(is "$(grep -c '| #1[12] | bob | success |' "$work/summary")" 2)"
run check "$branch" "$r1"
check "an earlier commit of the branch builds too" "$(is "$rc|$(contains "$out" '^version=59.3.1$')" "0|true")"

echo "case: the version follows the minor's tags"
fresh next
git -C "$origin" update-ref refs/tags/legion-envoy-v59.3.1 "$r1"
run check "$branch" "$r2"
check "a tag at an ancestor: one patch above it" "$(is "$rc|$(contains "$out" '^version=59.3.2$')" "0|true")"
git -C "$origin" update-ref refs/tags/legion-envoy-v59.3.2 "$r2"
run check "$branch" "$r2"
check "the highest tag already names the commit: its own version, so a stopped run resumes" \
  "$(is "$rc|$(contains "$out" '^version=59.3.2$')" "0|true")"
git -C "$origin" update-ref refs/tags/legion-envoy-v59.3.10 "$main_after"
run check "$branch" "$r2"
check "the highest tag (10, not 2: numbers, not text) is not an ancestor: refused" \
  "$(refused 'legion-envoy-v59.3.10 .* is not an ancestor of')"
fresh annotated
git -C "$seed" tag -a -m 'annotated' legion-envoy-v59.3.1 "$r1"
git -C "$seed" push -q origin legion-envoy-v59.3.1
run check "$branch" "$r2"
check "an annotated tag counts at the commit it peels to" "$(is "$rc|$(contains "$out" '^version=59.3.2$')" "0|true")"
git -C "$seed" tag -d -q legion-envoy-v59.3.1

echo "case: the branch, the commit and the base tag"
fresh shape
run check release/legion-envoy-v59.3 "$r2"
check "a branch outside release/legion-envoy-<MAJOR>.<MINOR>.x: refused" "$(refused 'the branch must be')"
run check release/legion-envoy-59.03.x "$r2"
check "a minor with a leading zero: refused" "$(refused 'the branch must be')"
run check "$branch" "${r2^^}"
check "an uppercase commit: refused" "$(refused 'the commit must be a full lowercase')"
run check "$branch" "$main_after"
check "a commit the branch does not hold: refused" "$(refused "$branch (at $r2) does not hold $main_after")"
run check "$branch" "$base"
check "the base tag's own commit: refused" "$(refused "$base is legion-envoy-v59.3.0 itself")"
run check release/legion-envoy-59.4.x "$r2"
check "a minor with no .0 tag: refused" "$(refused 'origin has no tag legion-envoy-v59.4.0')"
git -C "$origin" update-ref refs/heads/release/legion-envoy-59.5.x "$r2"
git -C "$origin" update-ref refs/tags/legion-envoy-v59.5.0 "$main_after"
run check release/legion-envoy-59.5.x "$r2"
check "a base tag that is not an ancestor: refused" "$(refused "legion-envoy-v59.5.0 ($main_after) is not an ancestor of $r2")"
git -C "$origin" update-ref -d refs/heads/release/legion-envoy-59.5.x
run check release/legion-envoy-59.6.x "$r2"
check "a branch origin lacks: refused" "$(refused 'origin has no tag legion-envoy-v59.6.0')"

echo "case: each commit is a reviewed squash merge whose ci passed"
fresh nopull
answer "repos/example/project/commits/$r2/pulls?per_page=100" '[[]]'
run check "$branch" "$r2"
check "a commit no pull request merged: refused" "$(refused "$r2 is the squash merge of no single merged pull request")"
fresh otherbase
answer "repos/example/project/commits/$r1/pulls?per_page=100" \
  "[[{\"number\":11,\"merged_at\":\"2026-12-30T00:00:00Z\",\"merge_commit_sha\":\"$r1\",\"base\":{\"ref\":\"main\"}}]]"
run check "$branch" "$r2"
check "a pull request merged into another branch: refused" "$(refused "$r1 is the squash merge of no single merged pull request")"
fresh unmerged
answer "repos/example/project/pulls/12" \
  "{\"merged\":false,\"merge_commit_sha\":\"$r2\",\"base\":{\"ref\":\"$branch\"},\"head\":{\"sha\":\"$h2\"},\"user\":{\"login\":\"alice\"}}"
run check "$branch" "$r2"
check "a pull request GitHub says is not merged: refused" "$(refused "pull request #12 is not merged into $branch")"
fresh selfapproved
answer "repos/example/project/pulls/12/reviews?per_page=100" '[[{"id":1,"user":{"login":"alice"},"state":"APPROVED"}]]'
run check "$branch" "$r2"
check "an approval by the author alone: refused" "$(refused 'pull request #12 has no approval from a user other than its author alice')"
fresh withdrawn
answer "repos/example/project/pulls/12/reviews?per_page=100" \
  '[[{"id":1,"user":{"login":"bob"},"state":"APPROVED"},{"id":2,"user":{"login":"bob"},"state":"CHANGES_REQUESTED"},{"id":3,"user":{"login":"bob"},"state":"COMMENTED"}]]'
run check "$branch" "$r2"
check "an approval its reviewer later blocked: refused" "$(refused 'pull request #12 has no approval')"
answer "repos/example/project/pulls/12/reviews?per_page=100" '[[{"id":1,"user":{"login":"bob"},"state":"DISMISSED"}]]'
run check "$branch" "$r2"
check "a dismissed approval: refused" "$(refused 'pull request #12 has no approval')"
answer "repos/example/project/pulls/12/reviews?per_page=100" \
  '[[{"id":1,"user":{"login":"carol"},"state":"CHANGES_REQUESTED"}],[{"id":4,"user":{"login":"carol"},"state":"APPROVED"}]]'
run check "$branch" "$r2"
check "an approval on a later page after a block by the same reviewer: passes" "$(is "$rc" 0)"
fresh cifailed
answer "repos/example/project/commits/$h2/check-runs?check_name=ci&filter=latest&per_page=100" \
  '[{"total_count":2,"check_runs":[{"name":"ci","app":{"id":15368},"status":"completed","conclusion":"success"},{"name":"ci","app":{"id":15368},"status":"completed","conclusion":"failure"}]}]'
run check "$branch" "$r2"
check "a failed ci beside a passing one: refused" "$(refused "pull request #12's last head $h2 has no successful ci check run (found: failure,success)")"
answer "repos/example/project/commits/$h2/check-runs?check_name=ci&filter=latest&per_page=100" \
  '[{"total_count":1,"check_runs":[{"name":"ci","app":{"id":99},"status":"completed","conclusion":"success"}]}]'
run check "$branch" "$r2"
check "a ci check run another app posted: refused" "$(refused "pull request #12's last head $h2 has no successful ci check run (found: none)")"
answer "repos/example/project/commits/$h2/check-runs?check_name=ci&filter=latest&per_page=100" \
  '[{"total_count":1,"check_runs":[{"name":"ci","app":{"id":15368},"status":"in_progress","conclusion":null}]}]'
run check "$branch" "$r2"
check "a ci still running: refused" "$(refused "pull request #12's last head $h2 has no successful ci check run (found: in_progress)")"
fresh tree
answer "repos/example/project/git/commits/$h1" "{\"sha\":\"$h1\",\"tree\":{\"sha\":\"$(tree "$r2")\"}}"
run check "$branch" "$r2"
check "a head whose tree is not the merge's tree: refused" "$(refused "pull request #11's last head $h1 has tree $(tree "$r2"), but its merge $r1 has tree $(tree "$r1")")"
fresh unreadable
answer "repos/example/project/pulls/11" 'fail gh: Server Error (HTTP 500)'
run check "$branch" "$r2"
check "an API error: refused with GitHub's answer" "$(refused 'GitHub answered gh api repos/example/project/pulls/11 with: gh: Server Error (HTTP 500)')"

echo "case: a merge commit on the branch"
fresh merged
git -C "$seed" checkout -q -b side "$r2"
side=$(commit side-1)
git -C "$seed" checkout -q "$branch"
git -C "$seed" merge -q --no-ff -m merge side
merged=$(git -C "$seed" rev-parse HEAD)
git -C "$seed" push -q origin "$branch"
run check "$branch" "$merged"
check "refused: a release branch takes squash merges alone" "$(refused "$merged has parents $r2 $side")"
git -C "$seed" reset -q --hard "$r2"
git -C "$seed" push -q -f origin "$branch"

echo "case: source, the signer's guard"
fresh source
run source "$branch" "$r2" 59.3.1
check "the next free patch: current=true" "$(is "$rc|$out" "0|current=true")"
check "the guard reads no pull request" "$(is "$(cat "$GH_CALLS" 2> /dev/null)" '')"
git -C "$origin" update-ref refs/tags/legion-envoy-v59.3.1 "$r2"
run source "$branch" "$r2" 59.3.1
check "its tag already names the commit: current=true" "$(is "$rc|$out" "0|current=true")"
run source "$branch" "$r1" 59.3.1
check "its tag names another commit: refused" "$(refused "legion-envoy-v59.3.1 names $r2, not $r1")"
run source "$branch" "$r2" 59.3.3
check "a patch past the next free one: refused" "$(refused 'legion-envoy-v59.3.3 is not the next free patch')"
run source "$branch" "$r2" 59.3.0
check "patch 0: refused" "$(refused 'the version must be 59.3.<PATCH>')"
run source "$branch" "$r2" 59.4.1
check "another minor's version: refused" "$(refused 'the version must be 59.3.<PATCH>')"
git -C "$origin" update-ref refs/tags/legion-envoy-v59.3.2 "$r2"
run source "$branch" "$r1" 59.3.1
check "a higher patch exists: current=false, and the summary says why" \
  "$(is "$rc|${out##*$'\n'}|$(contains "$(cat "$work/summary")" 'legion-envoy-v59.3.1 is not published: legion-envoy-v59.3.2')" "0|current=false|true")"
fresh source-gap
git -C "$origin" update-ref refs/tags/legion-envoy-v59.3.1 "$main_after"
run source "$branch" "$r2" 59.3.2
check "the next patch above a tag that is not an ancestor: refused" "$(refused 'legion-envoy-v59.3.2 is not the next free patch')"
run source "$branch" "$main_after" 59.3.1
check "a commit the branch does not hold: refused" "$(refused "$branch (at $r2) does not hold $main_after")"

summary release-branch.sh
