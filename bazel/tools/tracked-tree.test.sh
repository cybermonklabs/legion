#!/usr/bin/env bash
# Harness for the source_tree_tracked tool: bazel/tools/tracked-tree.sh over a copy of a scratch
# checkout made as with-tools.sh makes one (links followed), with the listing bazel/tracked-files.sh
# writes of that checkout. The copy's index holds the checkout's paths with their modes, its links
# are links again, a file a .gitignore ignores that the checkout tracks is tracked, a declared file
# the checkout does not track is untracked, and one commit by the fixed author and date holds the
# index. A file the copy lacks, an empty listing (with the repository's reason) and a listing cut
# short are refused. Then the real with-tools.sh, from a runfiles tree of this harness's own, runs
# a stand-in test in the tracked tree, and fails before the test where the tree lacks a file.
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
trap 'rm -rf -- "$work"' EXIT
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
bash "$reader" "$checkout" "$work/tracked" > /dev/null
printf '' > "$work/reason"

# copy <dir>: the checkout's files as with-tools.sh copies a target's declared files (links
# followed, no .git), with the executable's mode lost, as a copy can lose it.
copy() {
  mkdir -p "$1"
  (cd "$checkout" && tar --exclude=./.git -cf - .) | (cd "$1" && tar -xf -)
  rm -rf "$1/plugin/one" "$1/link"
  cp -RL "$checkout/plugin/one" "$1/plugin/one"
  cp -L "$checkout/link" "$1/link"
  chmod -x "$1/run.sh"
}

# run <argument>...: the tool, its status in $status and its stderr in $err.
run() {
  status=0
  bash "$tool" "$@" > "$work/stdout" 2> "$work/stderr" || status=$?
  err=$(cat "$work/stderr")
}

# entries <dir>: mode and path of each index entry.
entries() { git -C "$1" ls-files --stage | sed 's/ [0-9a-f]* [0-9]\t/ /'; }

echo "Case 1: the copy's index is the checkout's"
copy "$work/tree"
check "the copy holds the linked directory as a directory" "$(is "$(test -d "$work/tree/plugin/one" && test ! -L "$work/tree/plugin/one" && echo dir)" dir)"
run "$work/tracked" "$work/tree"
check "exits 0" "$(is "$status" 0)"
check "the index holds the checkout's paths and modes" "$(is "$(entries "$work/tree")" "$(entries "$checkout")")"
check "the linked directory is a link again" "$(is "$(readlink "$work/tree/plugin/one")" ../skills/one)"
check "the linked file is a link again" "$(is "$(readlink "$work/tree/link")" top.txt)"
check "the executable is executable again" "$(is "$(test -x "$work/tree/run.sh" && echo x)" x)"
check "the ignored file the checkout tracks is tracked" "$(is "$(git -C "$work/tree" ls-files logs/kept.log)" logs/kept.log)"
check "the files git lists are the checkout's" "$(is "$(git -C "$work/tree" ls-files --cached --others --exclude-standard)" "$(git -C "$checkout" ls-files --cached --others --exclude-standard)")"
check "the untracked file is untracked" "$(is "$(git -C "$work/tree" ls-files --others --exclude-standard)" new.txt)"
check "the ignored untracked file is ignored" "$(is "$(git -C "$work/tree" status --porcelain)" '?? new.txt')"
check "one commit" "$(is "$(git -C "$work/tree" rev-list --count HEAD)" 1)"
check "by the fixed author and date" "$(is "$(git -C "$work/tree" log -1 --format='%an <%ae> %at | %cn <%ce> %ct')" 'source-tree <source-tree@example.invalid> 946684800 | source-tree <source-tree@example.invalid> 946684800')"
check "git grep reads the tracked ignored file" "$(is "$(git -C "$work/tree" grep -l kept)" logs/kept.log)"

echo "Case 2: a file git tracks that the tree lacks"
copy "$work/lacks"
rm "$work/lacks/logs/kept.log"
run "$work/tracked" "$work/lacks"
check "exits 1" "$(is "$status" 1)"
check "names the file" "$(contains "$err" '^  logs/kept.log$')"
check "says the check would pass over it" "$(contains "$err" "would pass over them unread")"

echo "Case 3: an empty listing, with the repository's reason"
mkdir -p "$work/empty"
: > "$work/empty/tracked"
printf 'tracked_files: bazel/tracked-files.sh exited 1: tracked-files.sh: /x is not a git checkout\n' > "$work/empty/reason"
copy "$work/tree3"
run "$work/empty/tracked" "$work/tree3"
check "exits 2" "$(is "$status" 2)"
check "gives the reason" "$(contains "$err" "is empty, so the tracked files are unknown: tracked_files: .*is not a git checkout")"
check "makes no repository" "$(is "$(test -e "$work/tree3/.git" && echo yes || echo no)" no)"

echo "Case 4: a listing cut short"
head -c -3 "$work/tracked" > "$work/cut"
copy "$work/tree4"
run "$work/cut" "$work/tree4"
check "exits 2" "$(is "$status" 2)"
check "says it is cut short" "$(contains "$err" "cut short")"
run "$work/tracked"
check "one argument exits 2" "$(is "$status" 2)"

echo "Case 5: with-tools.sh runs a test in the tracked tree"
runfiles=$work/runfiles
mkdir -p "$runfiles/_main/bazel/tools" "$runfiles/tracked_files"
copy "$runfiles/_main"
cp "$script_dir/with-tools.sh" "$script_dir/tracked-tree.sh" "$runfiles/_main/bazel/tools/"
cp "$work/tracked" "$work/reason" "$runfiles/tracked_files/"
printf '#!/usr/bin/env bash\ncd "$LEGION_TEST_CHECKOUT" && git ls-files --cached --others --exclude-standard\n' > "$runfiles/_main/stand-in"
chmod +x "$runfiles/_main/stand-in"
# with_tools <test tmpdir>: with-tools.sh as a target that names source_tree_tracked runs it.
with_tools() {
  mkdir -p "$1"
  status=0
  out=$(env TEST_SRCDIR="$runfiles" TEST_TMPDIR="$1" LEGION_WRAPPED_TEST=_main/stand-in \
    LEGION_SOURCE_TREE=tracked LEGION_TOOL_FILES="LEGION_TRACKED_FILES LEGION_TRACKED_TREE_TOOL" \
    LEGION_TRACKED_FILES=tracked_files/tracked LEGION_TRACKED_TREE_TOOL=_main/bazel/tools/tracked-tree.sh \
    bash "$runfiles/_main/bazel/tools/with-tools.sh" 2>&1) || status=$?
}
with_tools "$work/t5"
check "exits 0" "$(is "$status" 0)"
expected=$(git -C "$checkout" ls-files --cached --others --exclude-standard; printf 'bazel/tools/tracked-tree.sh\nbazel/tools/with-tools.sh\nstand-in\n')
check "the test lists the checkout's files and the runfiles it was given, untracked" "$(is "$(printf '%s\n' "$out" | LC_ALL=C sort)" "$(printf '%s\n' "$expected" | LC_ALL=C sort)")"
rm "$runfiles/_main/top.txt"
with_tools "$work/t6"
check "a tree that lacks a tracked file fails" "$(is "$status" 1)"
check "before the test runs, naming the file" "$(contains "$out" '^  top.txt$')"

summary "the source_tree_tracked tool"
