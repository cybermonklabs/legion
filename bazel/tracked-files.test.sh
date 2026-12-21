#!/usr/bin/env bash
# Harness for bazel/tracked-files.sh over scratch repositories: the listing of a file, an
# executable, a file whose name holds a space, a tab and a newline, a symbolic link to a file and
# one to a directory (with the path each names), a file a .gitignore ignores that the index tracks,
# in the index's order with no untracked file and no object id; an unmerged path listed once; the
# index path printed; a linked worktree's own index; pathspecs, a :(glob) one among them, listing
# the paths they match alone, whatever GIT_LITERAL_PATHSPECS says; and a submodule (its index path
# still printed), a directory that is no checkout, an empty index, pathspecs that match no path and
# bad arguments refused.
#
# Run from anywhere: bash bazel/tracked-files.test.sh
set -euo pipefail

script_dir=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
repo_root=$(cd "$script_dir/.." && pwd)
# shellcheck source=.github/scripts/test-lib.sh
source "$repo_root/.github/scripts/test-lib.sh"
tool=$script_dir/tracked-files.sh

work=$(mktemp -d)
trap 'rm -rf -- "$work"' EXIT
unset "${!GIT_@}"
export GIT_CONFIG_GLOBAL=/dev/null GIT_CONFIG_NOSYSTEM=1
export GIT_AUTHOR_NAME=fixture GIT_AUTHOR_EMAIL=fixture@example.invalid
export GIT_COMMITTER_NAME=fixture GIT_COMMITTER_EMAIL=fixture@example.invalid

# run <argument>...: the tool, its status in $status, its stdout in $out and its stderr in $err.
run() {
  status=0
  bash "$tool" "$@" > "$work/stdout" 2> "$work/stderr" || status=$?
  out=$(cat "$work/stdout")
  err=$(cat "$work/stderr")
}

# fields <listing>: the listing's fields, one a line, each NUL shown as a line end, so a field
# that holds a newline reads as two lines.
fields() { tr '\0' '\n' < "$1"; }

repo=$work/repo
mkdir -p "$repo/dir" "$repo/logs"
printf 'top\n' > "$repo/top.txt"
printf '#!/bin/sh\n' > "$repo/run.sh"
chmod +x "$repo/run.sh"
printf 'odd\n' > "$repo/dir/a b"$'\t'"c"$'\n'"d"
printf 'inside\n' > "$repo/dir/inside.txt"
ln -s top.txt "$repo/link"
ln -s dir "$repo/dirlink"
printf '*.log\n' > "$repo/.gitignore"
printf 'kept\n' > "$repo/logs/kept.log"
git -C "$repo" init -q
git -C "$repo" add -A
git -C "$repo" add -f logs/kept.log
git -C "$repo" commit -q -m first
printf 'untracked\n' > "$repo/untracked.txt"

echo "Case 1: each kind of entry, in the index's order"
run "$repo" "$work/listing"
check "exits 0" "$(is "$status" 0)"
check "prints the index's absolute path first" "$(is "$(readlink -f "$(printf '%s\n' "$out" | head -1)")" "$(cd "$repo" && pwd -P)/.git/index")"
expected=$(printf '%s\0%s\0%s\0' \
  100644 .gitignore '' \
  100644 'dir/a b'$'\t''c'$'\n''d' '' \
  100644 dir/inside.txt '' \
  120000 dirlink dir \
  120000 link top.txt \
  100644 logs/kept.log '' \
  100755 run.sh '' \
  100644 top.txt '' | tr '\0' '\n')
check "lists each tracked path once with its mode and link target, in the index's order" "$(is "$(fields "$work/listing")" "$expected")"
check "holds no object id" "$(is "$(grep -c "$(git -C "$repo" rev-parse HEAD:top.txt)" "$work/listing" || true)" 0)"
check "leaves the untracked file out" "$(is "$(grep -c untracked "$work/listing" || true)" 0)"
check "prints the directory of each listed path" "$(is "$(printf '%s\n' "$out" | tail -n +2)" "$(printf '%s\n' "$repo" "$repo/dir" "$repo/logs")")"

echo "Case 1b: a removal the index does not hold"
rm "$repo/run.sh"
run "$repo" "$work/removed-listing"
check "exits 0" "$(is "$status" 0)"
check "leaves the removed path out" "$(is "$(fields "$work/removed-listing" | grep -cx run.sh || true)" 0)"
check "still prints the directory that held it" "$(is "$(printf '%s\n' "$out" | tail -n +2)" "$(printf '%s\n' "$repo" "$repo/dir" "$repo/logs")")"
git -C "$repo" checkout -q -- run.sh

echo "Case 2: an unmerged path is listed once"
conflict=$work/conflict
git init -q "$conflict"
printf 'base\n' > "$conflict/f"
git -C "$conflict" add f
git -C "$conflict" commit -q -m base
git -C "$conflict" checkout -q -b other
printf 'other\n' > "$conflict/f"
git -C "$conflict" commit -q -am other
git -C "$conflict" checkout -q -
printf 'main\n' > "$conflict/f"
git -C "$conflict" commit -q -am main
git -C "$conflict" merge -q other > /dev/null 2>&1 || true
check "the fixture holds an unmerged path" "$(is "$(git -C "$conflict" ls-files --stage | wc -l | tr -d ' ')" 3)"
run "$conflict" "$work/conflict-listing"
check "exits 0" "$(is "$status" 0)"
check "lists f once" "$(is "$(fields "$work/conflict-listing")" "$(printf '100644\nf\n\n')")"

echo "Case 3: a linked worktree reads its own index"
git -C "$repo" worktree add -q "$work/linked" HEAD
git -C "$work/linked" rm -q run.sh
run "$work/linked" "$work/linked-listing"
check "exits 0" "$(is "$status" 0)"
check "prints the worktree's own index" "$(is "$(readlink -f "$(printf '%s\n' "$out" | head -1)")" "$(cd "$repo" && pwd -P)/.git/worktrees/linked/index")"
check "leaves out the path its index removed" "$(is "$(fields "$work/linked-listing" | grep -cx run.sh || true)" 0)"
check "the main checkout's listing still holds it" "$(is "$(fields "$work/listing" | grep -cx run.sh)" 1)"

echo "Case 4: pathspecs list the paths they match alone"
expected=$(printf '%s\0%s\0%s\0' \
  100644 'dir/a b'$'\t''c'$'\n''d' '' \
  100644 dir/inside.txt '' \
  120000 link top.txt | tr '\0' '\n')
run "$repo" "$work/spec-listing" ':(glob)dir/**' link
check "exits 0" "$(is "$status" 0)"
check "lists the paths below dir and link, each once, in the index's order" "$(is "$(fields "$work/spec-listing")" "$expected")"
GIT_LITERAL_PATHSPECS=1 run "$repo" "$work/literal-listing" ':(glob)dir/**' link
check "reads :(glob) as magic when GIT_LITERAL_PATHSPECS is set" "$(is "$(fields "$work/literal-listing")" "$expected")"
run "$repo" "$work/none-listing" ':(glob)nothing/**'
check "pathspecs that match no path exit 1" "$(is "$status" 1)"
check "says they match no path, naming them" "$(contains "$err" "tracks no path that the pathspecs :(glob)nothing/\*\* match")"
check "writes no listing" "$(is "$(test -e "$work/none-listing" && echo yes || echo no)" no)"

echo "Case 5: refusals"
sub=$work/sub
git init -q "$sub"
git -C "$sub" commit -q --allow-empty -m sub
super=$work/super
git init -q "$super"
git -C "$super" -c protocol.file.allow=always submodule add -q "$sub" module 2> /dev/null
run "$super" "$work/super-listing"
check "a submodule exits 1" "$(is "$status" 1)"
check "names the submodule" "$(contains "$err" "module is a submodule")"
check "still prints the index's path, which the repository rule watches" "$(is "$(readlink -f "$out")" "$(cd "$super" && pwd -P)/.git/index")"
check "writes no listing" "$(is "$(test -e "$work/super-listing" && echo yes || echo no)" no)"
mkdir -p "$work/plain"
run "$work/plain" "$work/plain-listing"
check "a directory that is no checkout exits 1" "$(is "$status" 1)"
check "says it is no git checkout" "$(contains "$err" "is not a git checkout")"
git init -q "$work/empty"
run "$work/empty" "$work/empty-listing"
check "an empty index exits 1" "$(is "$status" 1)"
check "says it tracks no path" "$(contains "$err" "tracks no path")"
run "$repo"
check "one argument exits 2" "$(is "$status" 2)"

summary "tracked-files.sh"
