#!/usr/bin/env bash
# Harness for bazel/newest_release/dispatch-newest-release.sh over scratch repositories: the newest
# release in the history of the merge base of a branch's HEAD and main, not a newer one main took
# after the branch left it, from a whole clone, a clone one commit deep with and without origin/main
# and a clone without files, each with no ref, object, shallow list or setting of the checkout's
# written; main read as the checkout's origin/main, so a pull request's merge commit and a group's
# staging commit at one change base give one release also once origin's main took the group and
# released it; the release TWO_BUILDS_PREVIOUS names, and one it names that main does not hold
# refused by its name; and a checkout with no origin, one with no origin/main whose origin cannot be
# read, and a scratch that is not empty refused, with no release printed.
#
# Run from anywhere: bash bazel/newest_release/dispatch-newest-release.test.sh
set -euo pipefail

script_dir=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
repo_root=$(cd "$script_dir/../.." && pwd)
# shellcheck source=.github/scripts/test-lib.sh
source "$repo_root/.github/scripts/test-lib.sh"
tool=$script_dir/dispatch-newest-release.sh

work=$(mktemp -d)
trap 'rm -rf -- "$work"' EXIT
unset "${!GIT_@}" TWO_BUILDS_PREVIOUS LEGION_BASE_SHA
export GIT_CONFIG_GLOBAL=/dev/null GIT_CONFIG_NOSYSTEM=1 TMPDIR=$work

# commit <repository> <message>: commits a change to the repository's one file, and prints the id.
commit() {
  printf '%s\n' "$2" >> "$1/history.txt"
  git -C "$1" add history.txt
  git -C "$1" -c user.name=fixture -c user.email=fixture@example.invalid commit -q -m "$2"
  git -C "$1" rev-parse HEAD
}

# tag <repository> <name> <commit>: an annotated release tag.
tag() {
  git -C "$1" -c user.name=fixture -c user.email=fixture@example.invalid tag -a -m "$2" "$2" "$3"
}

# run <checkout> <scratch>: the tool, its status in $status, its stdout in $out and its stderr in
# $err.
run() {
  status=0
  bash "$tool" "$1" "$2" > "$work/stdout" 2> "$work/stderr" || status=$?
  out=$(cat "$work/stdout")
  err=$(cat "$work/stderr")
}

# snapshot <checkout>: what the tool must not write, its refs, shallow list, settings and objects.
snapshot() {
  local common
  common=$(git -C "$1" rev-parse --path-format=absolute --git-common-dir)
  git -C "$1" for-each-ref --format='%(objectname) %(refname)'
  git -C "$1" rev-parse HEAD
  cat "$common/shallow" 2> /dev/null || echo "no shallow list"
  git -C "$1" config --local --list | sort
  (cd "$common/objects" && find . -type f | sort)
}

# The origin: main holds the floor release, a release, a commit a branch leaves from, a newer
# release and a later commit; the branch holds two commits of its own.
origin=$work/origin
mkdir -p "$origin"
git -C "$origin" init -q -b main
floor=$(commit "$origin" floor)
tag "$origin" legion-envoy-v30.11.0 "$floor"
release=$(commit "$origin" release)
tag "$origin" legion-envoy-v31.0.0 "$release"
branched=$(commit "$origin" branched)
newer=$(commit "$origin" newer)
tag "$origin" legion-envoy-v32.0.0 "$newer"
later=$(commit "$origin" later)
git -C "$origin" checkout -q -b feature "$branched"
own=$(commit "$origin" own)
commit "$origin" head > /dev/null
git -C "$origin" checkout -q main
git -C "$origin" config uploadpack.allowFilter true

# The shallow clone takes the branch alone, so it holds no origin/main and reads origin's main;
# each other clone holds origin/main, the shallow one below a cut that hides the merge base.
for shape in whole shallow shallow-with-main partial; do
  echo "case: a $shape clone of the branch"
  checkout=$work/$shape
  case $shape in
  whole) git clone -q --branch feature "$origin" "$checkout" ;;
  shallow) git clone -q --depth 1 --branch feature "file://$origin" "$checkout" ;;
  shallow-with-main) git clone -q --depth 1 --no-single-branch --branch feature "file://$origin" "$checkout" ;;
  partial) git clone -q --filter=blob:none --branch feature "file://$origin" "$checkout" ;;
  esac
  before=$(snapshot "$checkout")
  run "$checkout" "$work/scratch-$shape"
  check "it exits 0" "$(is "$status" 0)"
  check "it prints the newest release in the history of the branch's merge base with main" "$(is "$out" "$release")"
  check "it writes nothing of the checkout's" "$(is "$(snapshot "$checkout")" "$before")"
done

echo "case: TWO_BUILDS_PREVIOUS names a release of main"
TWO_BUILDS_PREVIOUS=legion-envoy-v30.11.0 run "$work/whole" "$work/scratch-named"
check "it exits 0" "$(is "$status" 0)"
check "it prints the commit of the release it names" "$(is "$out" "$floor")"

echo "case: TWO_BUILDS_PREVIOUS names a commit that main does not hold"
TWO_BUILDS_PREVIOUS=$own run "$work/whole" "$work/scratch-branch"
check "it exits 1" "$(is "$status" 1)"
check "it refuses the commit by the variable that named it" \
  "$(contains "$err" "TWO_BUILDS_PREVIOUS names $own ($own), which the checkout's origin/main ($later) does not hold")"

echo "case: a checkout with no origin"
lone=$work/lone
mkdir -p "$lone"
git -C "$lone" init -q -b main
commit "$lone" alone > /dev/null
run "$lone" "$work/scratch-lone"
check "it exits 1" "$(is "$status" 1)"
check "it says the checkout names no origin" "$(contains "$err" "the checkout names no origin")"

echo "case: a scratch that is not empty"
mkdir -p "$work/full-scratch"
touch "$work/full-scratch/left"
run "$work/whole" "$work/full-scratch"
check "it exits 1" "$(is "$status" 1)"
check "it refuses the scratch" "$(contains "$err" "is not empty")"

echo "case: a checkout with no origin/main whose origin cannot be read"
git clone -q --single-branch --branch feature "$origin" "$work/unread"
git -C "$work/unread" remote set-url origin "$work/gone"
run "$work/unread" "$work/scratch-unread"
check "it exits 1" "$(is "$status" 1)"
check "it prints no release" "$(is "$out" "")"
check "it names origin's main, which it could not read" \
  "$(contains "$err" "the checkout holds no origin/main, so the newest release is read against origin's main")"

# A pull request's run tests GitHub's merge of the branch into main, and a group's run the merge
# bot's staging commit on automation/merge-bot/; each test leg points origin/main at the run's
# change base. Then origin's main takes the group and a release of it, as it does once a group
# lands, so a read of origin's main would give the group's run the group's own release.
fixture=(-c user.name=fixture -c user.email=fixture@example.invalid)
pr=$(git -C "$origin" "${fixture[@]}" commit-tree -p "$later" -p feature -m "the pull request's merge" "$later^{tree}")
git -C "$origin" update-ref refs/pull/1/merge "$pr"
group=$(git -C "$origin" "${fixture[@]}" commit-tree -p "$later" -m "the group's staging commit" "$later^{tree}")
git -C "$origin" update-ref refs/heads/automation/merge-bot/1/1 "$group"
git -C "$origin" update-ref refs/heads/main "$group"
tag "$origin" legion-envoy-v33.0.0 "$group"
for kind in pull-request group; do
  echo "case: a $kind run with origin/main at the change base, once origin's main took the group"
  checkout=$work/$kind-run
  git clone -q "$origin" "$checkout"
  case $kind in
  pull-request) git -C "$checkout" fetch -q origin refs/pull/1/merge && git -C "$checkout" checkout -q --detach FETCH_HEAD ;;
  group) git -C "$checkout" checkout -q --detach origin/automation/merge-bot/1/1 ;;
  esac
  git -C "$checkout" update-ref refs/remotes/origin/main "$later"
  run "$checkout" "$work/scratch-$kind"
  check "it exits 0" "$(is "$status" 0)"
  check "it prints the newest release in the change base's history, as the other run does" "$(is "$out" "$newer")"
done

summary "dispatch-newest-release.sh"
