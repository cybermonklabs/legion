#!/usr/bin/env bash
# Harness for the source_tree_tracked tool, bazel/tools/tracked-tree.sh, over a scratch checkout
# and the listing bazel/tracked-files.sh writes of it. build, from the checkout as an execution
# root, over its files as Bazel declares them (links followed): the tree's index is the
# checkout's (paths, modes, object ids), a file a .gitignore ignores that the checkout tracks is
# tracked, a declared file the checkout does not track is untracked, nothing is at a link's path or
# below it, git grep reads the tracked files, two builds are byte-identical, and the tree is read
# read-only. A file the declared files lack, an empty listing (with the repository's reason) and a
# listing cut short are refused. check passes the tree and fails one that holds a link or lacks a
# tracked file. build --commit also makes HEAD one commit of that index by the fixed author and
# date, with the checkout's own HEAD tree (links and modes among it), objects stored at zlib level
# 0 that git fsck accepts, and two builds byte-identical. Then the real with-tools.sh, from a
# runfiles tree of this harness's own, runs a stand-in test in the tree, and fails before it where
# the tree holds a link.
#
# Run from anywhere: bash bazel/tools/tracked-tree.test.sh
set -euo pipefail

script_dir=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
repo_root=$(cd "$script_dir/../.." && pwd)
# shellcheck source=.github/scripts/test-lib.sh
source "$repo_root/.github/scripts/test-lib.sh"
tool=$script_dir/tracked-tree.sh
reader=$repo_root/bazel/tracked-files.sh

work=$(mktemp -d)
trap 'chmod -R u+w "$work" 2> /dev/null || true; rm -rf -- "$work"' EXIT
unset "${!GIT_@}"
export GIT_CONFIG_GLOBAL=/dev/null GIT_CONFIG_NOSYSTEM=1
export GIT_AUTHOR_NAME=fixture GIT_AUTHOR_EMAIL=fixture@example.invalid
export GIT_COMMITTER_NAME=fixture GIT_COMMITTER_EMAIL=fixture@example.invalid

# The checkout: a file, an executable, a file a .gitignore ignores that it tracks, a link to a file
# and a link to a directory, an untracked file and an ignored untracked file.
checkout=$work/checkout
mkdir -p "$checkout/skills/one" "$checkout/plugin" "$checkout/logs"
printf 'top\n' > "$checkout/top.txt"
printf '#!/bin/sh\n' > "$checkout/run.sh"
chmod +x "$checkout/run.sh"
printf 'skill\n' > "$checkout/skills/one/SKILL.md"
ln -s ../skills/one "$checkout/plugin/one"
ln -s top.txt "$checkout/link"
printf '*.log\n' > "$checkout/.gitignore"
printf 'kept\n' > "$checkout/logs/kept.log"
git -C "$checkout" init -q
git -C "$checkout" add -A
git -C "$checkout" add -f logs/kept.log
git -C "$checkout" commit -q -m first
printf 'new\n' > "$checkout/new.txt"
printf 'noise\n' > "$checkout/logs/noise.log"
bash "$reader" "$checkout" "$work/listing" > /dev/null
printf '' > "$work/reason"
# The declared files as Bazel lists a glob of them: every file, links followed, no .git.
(cd "$checkout" && find -L . -path ./.git -prune -o -type f -print | sed 's|^\./||' | LC_ALL=C sort) > "$work/files"

# build <out> [<listing>] [<files>]: the tool's build from the checkout, its status in $status and
# its stderr in $err; BUILD_FLAGS, its flags (--commit).
build() {
  status=0
  (cd "$checkout" && bash "$tool" build ${BUILD_FLAGS:+"$BUILD_FLAGS"} "${2:-$work/listing}" "$1" "${3:-$work/files}") > "$work/stdout" 2> "$work/stderr" || status=$?
  err=$(cat "$work/stderr")
}
# check <tree>: the tool's check, as build.
check_tree() {
  status=0
  bash "$tool" check "$1" > "$work/stdout" 2> "$work/stderr" || status=$?
  err=$(cat "$work/stderr")
}
git_in() { git -C "$1" -c safe.directory="$1" "${@:2}"; }

echo "Case 1: build makes the checkout's index"
build "$work/tree"
check "exits 0" "$(is "$status" 0)"
chmod -R a-w "$work/tree"
check "the index is the checkout's: paths, modes and object ids" "$(is "$(git_in "$work/tree" ls-files --stage)" "$(git -C "$checkout" ls-files --stage)")"
check "the tree holds no link" "$(is "$(find "$work/tree" -type l | wc -l | tr -d ' ')" 0)"
check "nothing is at the linked directory's path" "$(is "$(test -e "$work/tree/plugin/one" && echo yes || echo no)" no)"
check "the ignored file the checkout tracks is tracked" "$(is "$(git_in "$work/tree" ls-files logs/kept.log)" logs/kept.log)"
check "the files git lists are the checkout's" "$(is "$(git_in "$work/tree" ls-files --cached --others --exclude-standard)" "$(git -C "$checkout" ls-files --cached --others --exclude-standard)")"
check "the declared untracked file is untracked" "$(is "$(git_in "$work/tree" ls-files --others --exclude-standard)" new.txt)"
check "git grep reads the tracked ignored file, read-only" "$(is "$(git_in "$work/tree" grep -l kept)" logs/kept.log)"
check "git grep passes over the links, as in the checkout" "$(is "$(git_in "$work/tree" grep -l skill)" "$(git -C "$checkout" grep -l skill)")"
check "HEAD is unborn and no object is written" "$(is "$(find "$work/tree/.git/objects" -type f ! -name .keep | wc -l | tr -d ' ')" 0)"
build "$work/again"
check "a second build is byte-identical" "$(is "$(diff -r "$work/tree" "$work/again" > /dev/null && echo same || echo differs)" same)"

echo "Case 1b: a linked worktree, whose .git is a file the root package's glob holds"
git -C "$checkout" worktree add -q "$work/wt" HEAD
bash "$reader" "$work/wt" "$work/wt-listing" > /dev/null
(cd "$work/wt" && find -L . -type f -print | sed 's|^\./||' | LC_ALL=C sort) > "$work/wt-files"
check "the declared files hold the worktree's .git file" "$(is "$(grep -cx '.git' "$work/wt-files")" 1)"
status=0
(cd "$work/wt" && bash "$tool" build "$work/wt-listing" "$work/wt-tree" "$work/wt-files") > /dev/null 2> "$work/stderr" || status=$?
check "exits 0" "$(is "$status" 0)"
check "the tree's .git is its own repository, not the copied file" "$(is "$(test -d "$work/wt-tree/.git" && echo dir)" dir)"
check "the index is the worktree's" "$(is "$(git_in "$work/wt-tree" ls-files --stage)" "$(git -C "$work/wt" ls-files --stage)")"

echo "Case 2: check"
check_tree "$work/tree"
check "passes the tree" "$(is "$status" 0)"
# A tree as a cache hit gives it: Bazel keeps no empty directory of a tree artifact.
cp -R "$work/again" "$work/cached"
find "$work/cached" -type d -empty -delete
check_tree "$work/cached"
check "passes the tree with no empty directory, as a cache hit gives it" "$(is "$status" 0)"
cp -R "$work/again" "$work/linked"
ln -s top.txt "$work/linked/extra"
check_tree "$work/linked"
check "fails a tree that holds a link" "$(is "$status" 1)"
check "names the link" "$(contains "$err" "holds the symbolic link .*extra")"
cp -R "$work/again" "$work/lacking"
rm "$work/lacking/run.sh"
check_tree "$work/lacking"
check "fails a tree that lacks a tracked file" "$(is "$status" 1)"
check "names it" "$(contains "$err" "run.sh")"

echo "Case 3: refusals"
grep -v '^logs/kept.log$' "$work/files" > "$work/lacks-files"
build "$work/t3" "$work/listing" "$work/lacks-files"
check "a tracked file the declared files lack exits 1" "$(is "$status" 1)"
check "names the file" "$(contains "$err" '^  logs/kept.log$')"
check "says the check would pass over it" "$(contains "$err" "would pass over them unread")"
mkdir -p "$work/empty"
: > "$work/empty/listing"
printf 'tracked_files: bazel/tracked-files.sh exited 1: tracked-files.sh: /x is not a git checkout\n' > "$work/empty/reason"
build "$work/t4" "$work/empty/listing"
check "an empty listing exits 2" "$(is "$status" 2)"
check "gives the reason" "$(contains "$err" "is empty, so the tracked files are unknown: tracked_files: .*is not a git checkout")"
head -c -3 "$work/listing" > "$work/cut"
build "$work/t5" "$work/cut"
check "a listing cut short exits 2" "$(is "$status" 2)"
check "says it is cut short" "$(contains "$err" "cut short")"
status=0
bash "$tool" build "$work/listing" > /dev/null 2>&1 || status=$?
check "a build without its files exits 2" "$(is "$status" 2)"

echo "Case 4: build --commit makes HEAD the index"
BUILD_FLAGS=--commit build "$work/committed"
check "exits 0" "$(is "$status" 0)"
chmod -R a-w "$work/committed"
check "the index is the checkout's" "$(is "$(git_in "$work/committed" ls-files --stage)" "$(git -C "$checkout" ls-files --stage)")"
check "HEAD is one commit by the fixed author and date" "$(is "$(git_in "$work/committed" log --format='%an %at %cn %ct' HEAD)" "tracked-tree 946684800 tracked-tree 946684800")"
check "HEAD's tree is the checkout's, links and modes among it" "$(is "$(git_in "$work/committed" rev-parse 'HEAD^{tree}')" "$(git -C "$checkout" rev-parse 'HEAD^{tree}')")"
check "git ls-tree HEAD gives the link its mode" "$(contains "$(git_in "$work/committed" ls-tree HEAD link)" '^120000 blob ')"
check "git show HEAD: reads a file" "$(is "$(git_in "$work/committed" show HEAD:top.txt)" top)"
check "and a link's target" "$(is "$(git_in "$work/committed" show HEAD:link)" top.txt)"
check "git fsck accepts the repository" "$(is "$(git_in "$work/committed" fsck --strict > /dev/null 2>&1 && echo ok || echo broken)" ok)"
# A stored (level 0) object holds its header and bytes as they are; level 1, git's default for a
# loose object, has a zlib header of the same two bytes but compresses them.
object=$(git_in "$work/committed" rev-parse HEAD:skills/one/SKILL.md)
check "an object is stored at zlib level 0, its bytes as they are" "$(is "$(grep -a -c 'blob 6.skill' "$work/committed/.git/objects/${object:0:2}/${object:2}" || true)" 1)"
check "no reflog is written" "$(is "$(test -e "$work/committed/.git/logs" && echo yes || echo no)" no)"
BUILD_FLAGS=--commit build "$work/committed-again"
check "a second build is byte-identical" "$(is "$(diff -r "$work/committed" "$work/committed-again" > /dev/null && echo same || echo differs)" same)"
check_tree "$work/committed"
check "check passes it" "$(is "$status" 0)"

echo "Case 5: with-tools.sh runs a test in the tree"
runfiles=$work/runfiles
mkdir -p "$runfiles/_main/bazel/tools"
cp "$script_dir/with-tools.sh" "$script_dir/tracked-tree.sh" "$runfiles/_main/bazel/tools/"
ln -s "$work/tree" "$runfiles/_main/tracked_tree"
printf '#!/usr/bin/env bash\nprintf "%%s\\n" "$LEGION_TEST_CHECKOUT"\ncd "$LEGION_TEST_CHECKOUT" && git ls-files --cached --others --exclude-standard\n' > "$runfiles/_main/stand-in"
chmod +x "$runfiles/_main/stand-in"
# with_tools: with-tools.sh as a target that names source_tree_tracked runs it.
with_tools() {
  status=0
  out=$(env TEST_SRCDIR="$runfiles" TEST_TMPDIR="$work/tmp" LEGION_WRAPPED_TEST=_main/stand-in \
    LEGION_SOURCE_TREE=tracked LEGION_TOOL_FILES="LEGION_TRACKED_TREE LEGION_TRACKED_TREE_TOOL" \
    LEGION_TRACKED_TREE=_main/tracked_tree LEGION_TRACKED_TREE_TOOL=_main/bazel/tools/tracked-tree.sh \
    bash "$runfiles/_main/bazel/tools/with-tools.sh" 2>&1) || status=$?
}
mkdir -p "$work/tmp"
with_tools
check "exits 0" "$(is "$status" 0)"
check "the test runs in the tree itself, not a copy" "$(is "$(printf '%s\n' "$out" | head -1)" "$(readlink -f "$work/tree")")"
check "and lists the checkout's files" "$(is "$(printf '%s\n' "$out" | tail -n +2)" "$(git -C "$checkout" ls-files --cached --others --exclude-standard)")"
rm "$runfiles/_main/tracked_tree"
cp -rs "$(readlink -f "$work/tree")" "$runfiles/_main/tracked_tree"
with_tools
check "a tree staged as links to its files runs in the tree they link to" "$(is "$(printf '%s\n' "$out" | head -1)" "$(readlink -f "$work/tree")")"
chmod -R u+w "$runfiles/_main/tracked_tree"
rm -rf "$runfiles/_main/tracked_tree"
ln -s "$work/linked" "$runfiles/_main/tracked_tree"
with_tools
check "a tree that holds a link fails" "$(is "$status" 1)"
check "before the test runs" "$(is "$(contains "$out" "^$(readlink -f "$work/linked")$")" false)"

summary "the source_tree_tracked tool"
