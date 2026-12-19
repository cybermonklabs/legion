#!/usr/bin/env bash
# Harness for bazel/change-base.sh over scratch repositories: the bytes of a file, a nested file,
# an executable file and a file of NUL, CR and non-UTF-8 bytes, each as the commit holds it, and
# nothing for a path the commit lacks; a directory's path, which writes each file below it as the
# commit holds them; a file's path the commit holds as a directory, a symbolic link or a submodule
# refused by name, and a directory's path it holds as a file or with a symbolic link or a
# submodule below it; a commit a clone one commit deep lacks, fetched from its origin with no ref,
# shallow list or object of the clone's written and no scratch left, also where the origin is a
# path relative to the clone; a commit no one holds, a checkout with no origin, a directory that is
# no checkout, and bad arguments refused. --tree writes the commit's whole listing, or with --scope
# that of the scope's directories, and fails where it lists nothing; --archive writes the files of
# its paths as git archive lays them out, a link kept as a link and an executable file's mode kept,
# and nothing for a path the commit lacks, and fails for a commit it cannot read.
#
# Run from anywhere: bash bazel/change-base.test.sh
set -euo pipefail

script_dir=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
repo_root=$(cd "$script_dir/.." && pwd)
# shellcheck source=.github/scripts/test-lib.sh
source "$repo_root/.github/scripts/test-lib.sh"
tool=$script_dir/change-base.sh

work=$(mktemp -d)
trap 'rm -rf -- "$work"' EXIT
unset "${!GIT_@}"
export GIT_CONFIG_GLOBAL=/dev/null GIT_CONFIG_NOSYSTEM=1
# commit <repository> <message>: commits the repository's index as it stands, and prints the id.
commit() {
  git -C "$1" -c user.name=fixture -c user.email=fixture@example.invalid commit -q -m "$2"
  git -C "$1" rev-parse HEAD
}

# run <out> <argument>...: the tool with those arguments, its status in $status and its stderr
# in $err.
run() {
  local out=$1
  shift
  status=0
  bash "$tool" "$@" > "$work/stdout" 2> "$work/stderr" || status=$?
  err=$(cat "$work/stderr")
  [ -d "$out" ] || mkdir -p "$out"
}

# The origin: a first commit holding a file of each kind, a directory with a nested directory, a
# symbolic link and a directory holding one, and a second that changes the baseline, removes one
# file of the directory and adds another, and adds a submodule and a directory holding one.
origin=$work/origin
mkdir -p "$origin/web/scripts" "$origin/dir/nested" "$origin/linked"
printf '{"version": 1, "fingerprints": {}}\n' > "$origin/web/scripts/baseline.json"
printf 'top\n' > "$origin/top.txt"
printf '#!/bin/sh\n' > "$origin/run.sh"
chmod +x "$origin/run.sh"
printf 'a\0b\r\n\377\376\n' > "$origin/bytes.bin"
printf 'inside\n' > "$origin/dir/inside.txt"
printf 'deep\n' > "$origin/dir/nested/deep.txt"
ln -s top.txt "$origin/link"
printf 'beside\n' > "$origin/linked/beside.txt"
ln -s beside.txt "$origin/linked/link"
git -C "$origin" init -q
git -C "$origin" add -A
first=$(commit "$origin" first)
printf '{"version": 1, "fingerprints": {"abc": 1}}\n' > "$origin/web/scripts/baseline.json"
rm -r "$origin/dir/nested"
printf 'added\n' > "$origin/dir/added.txt"
git -C "$origin" add -A
git -C "$origin" update-index --add --cacheinfo "160000,$first,module"
git -C "$origin" update-index --add --cacheinfo "160000,$first,sub/module"
second=$(commit "$origin" second)
git -C "$origin" config uploadpack.allowFilter true
git -C "$origin" config uploadpack.allowAnySHA1InWant true

echo "case: a commit the checkout holds"
out=$work/held
run "$out" "$origin" "$first" "$out" web/scripts/baseline.json top.txt run.sh bytes.bin missing.txt web/missing.json
check "it exits 0" "$(is "$status" 0)"
for path in web/scripts/baseline.json top.txt run.sh bytes.bin; do
  check "it writes $path as the commit holds it" \
    "$(cmp -s "$out/files/$path" <(git -C "$origin" cat-file blob "$first:$path") && echo true || echo false)"
done
check "the file of NUL, CR and non-UTF-8 bytes keeps its 8 bytes" "$(is "$(wc -c < "$out/files/bytes.bin")" 8)"
check "it writes nothing for the paths the commit lacks" \
  "$(is "$(cd "$out/files" && find . -type f | sort | paste -sd ' ')" "./bytes.bin ./run.sh ./top.txt ./web/scripts/baseline.json")"
out=$work/second
run "$out" "$origin" "$second" "$out" web/scripts/baseline.json
check "another commit's bytes are its own" \
  "$(is "$(cat "$out/files/web/scripts/baseline.json")" '{"version": 1, "fingerprints": {"abc": 1}}')"

echo "case: a path held as no file"
for path in dir link module; do
  out=$work/kind-$path
  run "$out" "$origin" "$second" "$out" "$path"
  check "$path: it exits 1" "$(is "$status" 1)"
  check "$path: it names the path as no file" "$(contains "$err" "holds $path as a .* of mode .*, not as a file")"
done

echo "case: a directory's path"
out=$work/tree-first
run "$out" "$origin" "$first" "$out" dir/ web/ missing/
check "it exits 0" "$(is "$status" 0)"
check "it writes each file below each directory the commit holds, and nothing for the one it lacks" \
  "$(is "$(cd "$out/files" && find . -type f | sort | paste -sd ' ')" "./dir/inside.txt ./dir/nested/deep.txt ./web/scripts/baseline.json")"
for path in dir/inside.txt dir/nested/deep.txt web/scripts/baseline.json; do
  check "it writes $path as the commit holds it" \
    "$(cmp -s "$out/files/$path" <(git -C "$origin" cat-file blob "$first:$path") && echo true || echo false)"
done
out=$work/tree-second
run "$out" "$origin" "$second" "$out" dir/
check "another commit's directory holds its own files" \
  "$(is "$(cd "$out/files" && find . -type f | sort | paste -sd ' ')" "./dir/added.txt ./dir/inside.txt")"

echo "case: a directory's path held as no directory, or with no file below it"
for given in "top.txt/|holds top.txt as a blob of mode 100644, not as a directory" \
  "linked/|holds linked/link as a blob of mode 120000, not as a file" \
  "sub/|holds sub/module as a commit of mode 160000, not as a file"; do
  path=${given%%|*}
  out=$work/tree-kind-${path%/}
  run "$out" "$origin" "$second" "$out" "$path"
  check "$path: it exits 1" "$(is "$status" 1)"
  check "$path: it names what the commit holds" "$(contains "$err" "${given#*|}")"
done

echo "case: a commit a clone one commit deep lacks, which its origin holds"
clone=$work/clone
git clone -q --depth=1 "file://$origin" "$clone"
check "the clone lacks the first commit" \
  "$(git -C "$clone" cat-file -e "$first^{commit}" 2> /dev/null && echo false || echo true)"
before_refs=$(git -C "$clone" for-each-ref --format='%(refname) %(objectname)')
before_shallow=$(cat "$clone/.git/shallow")
before_objects=$(find "$clone/.git/objects" -type f | sort)
before_config=$(cat "$clone/.git/config")
out=$work/fetched
run "$out" "$clone" "$first" "$out" web/scripts/baseline.json bytes.bin missing.txt dir/
check "it exits 0" "$(is "$status" 0)"
for path in web/scripts/baseline.json bytes.bin dir/inside.txt dir/nested/deep.txt; do
  check "it writes $path as the fetched commit holds it" \
    "$(cmp -s "$out/files/$path" <(git -C "$origin" cat-file blob "$first:$path") && echo true || echo false)"
done
check "it writes nothing for the path the commit lacks" "$(is "$(find "$out/files" -type f | wc -l)" 4)"
check "the clone's refs are as they were" "$(is "$(git -C "$clone" for-each-ref --format='%(refname) %(objectname)')" "$before_refs")"
check "the clone's shallow list is as it was" "$(is "$(cat "$clone/.git/shallow")" "$before_shallow")"
check "the clone's objects are as they were" "$(is "$(find "$clone/.git/objects" -type f | sort)" "$before_objects")"
check "the clone's configuration is as it was" "$(is "$(cat "$clone/.git/config")" "$before_config")"
check "the clone still lacks the first commit" \
  "$(git -C "$clone" cat-file -e "$first^{commit}" 2> /dev/null && echo false || echo true)"
check "no scratch repository is left" "$(is "$(find "$out" -maxdepth 1 -name '.fetch.*' | wc -l)" 0)"

echo "case: a clone whose origin is a path relative to the clone"
relative=$work/relative
git clone -q --depth=1 "file://$origin" "$relative"
git -C "$relative" remote set-url origin ../origin
out=$work/relative-out
run "$out" "$relative" "$first" "$out" web/scripts/baseline.json
check "it exits 0" "$(is "$status" 0)"
check "it writes the file as the origin the relative path names holds it" \
  "$(cmp -s "$out/files/web/scripts/baseline.json" <(git -C "$origin" cat-file blob "$first:web/scripts/baseline.json") && echo true || echo false)"

echo "case: a commit neither the clone nor its origin holds"
absent=0123456789abcdef0123456789abcdef01234567
out=$work/absent
run "$out" "$clone" "$absent" "$out" web/scripts/baseline.json
check "it exits 1" "$(is "$status" 1)"
check "it names the failed fetch" "$(contains "$err" "the checkout lacks $absent, and the fetch of it from file://$origin failed")"
check "it writes no file" "$(is "$(find "$out" -path "$out/files/*" -type f | wc -l)" 0)"
check "no scratch repository is left" "$(is "$(find "$out" -maxdepth 1 -name '.fetch.*' | wc -l)" 0)"

echo "case: a clone with no origin that lacks the commit"
git -C "$clone" remote remove origin
out=$work/no-origin
run "$out" "$clone" "$first" "$out" web/scripts/baseline.json
check "it exits 1" "$(is "$status" 1)"
check "it says the clone names no origin" "$(contains "$err" "the checkout lacks $first and names no origin to fetch it from")"

echo "case: a directory that is no checkout"
mkdir -p "$work/plain"
out=$work/plain-out
run "$out" "$work/plain" "$first" "$out" top.txt
check "it exits 1" "$(is "$status" 1)"
check "it says the directory is no checkout" "$(contains "$err" "is not a git checkout")"

echo "case: the base's listing, whole and scoped"
out=$work/listing
run "$out" --tree "$origin" "$second" "$out"
check "it exits 0" "$(is "$status" 0)"
check "tree.z is the commit's whole listing" \
  "$(cmp -s "$out/tree.z" <(git -C "$origin" ls-tree -r -z --full-tree "$second") && echo true || echo false)"
check "it writes no file of a path it was not given" "$(is "$(find "$out" -path "$out/files/*" -type f | wc -l)" 0)"
out=$work/listing-scoped
run "$out" --tree --scope=dir --scope=web/ "$origin" "$second" "$out"
check "a scope: it exits 0" "$(is "$status" 0)"
check "the listing holds the entries below the scope's directories alone" \
  "$(is "$(tr '\0' '\n' < "$out/tree.z" | cut -f2 | paste -sd ' ')" "dir/added.txt dir/inside.txt web/scripts/baseline.json")"
check "each entry is in ls-tree's form, as the whole listing's are" \
  "$(cmp -s "$out/tree.z" <(git -C "$origin" ls-tree -r -z --full-tree "$second" -- dir web) && echo true || echo false)"
out=$work/listing-glob
run "$out" --tree "--scope=:(glob)**/*.txt" "$origin" "$second" "$out"
check "a glob pathspec: the listing holds the entries it matches alone" \
  "$(is "$(tr '\0' '\n' < "$out/tree.z" | cut -f2 | paste -sd ' ')" "$(git -C "$origin" ls-tree -r --name-only --full-tree "$second" | grep '\.txt$' | paste -sd ' ')")"
out=$work/listing-empty
run "$out" --tree --scope=missing "$origin" "$second" "$out"
check "a scope the commit holds nothing below: it exits 1, a listing of nothing being no listing" "$(is "$status" 1)"
check "it says the commit lists nothing there" "$(contains "$err" "lists no file matching missing")"

echo "case: the base's files as one archive, and its module files"
out=$work/archive
run "$out" --archive=dir --archive=linked --archive=run.sh --archive=missing --module=dir/inside.txt --module=missing.mod "$origin" "$first" "$out"
check "it exits 0" "$(is "$status" 0)"
unpacked=$work/archive-unpacked
mkdir -p "$unpacked"
tar -x -f "$out/archive.tar" -C "$unpacked"
check "the archive holds each file below the directories, and nothing for the path the commit lacks" \
  "$(is "$(cd "$unpacked" && find . \( -type f -o -type l \) | sort | paste -sd ' ')" "./dir/inside.txt ./dir/nested/deep.txt ./linked/beside.txt ./linked/link ./run.sh")"
check "a file's bytes are the commit's" \
  "$(cmp -s "$unpacked/dir/nested/deep.txt" <(git -C "$origin" cat-file blob "$first:dir/nested/deep.txt") && echo true || echo false)"
check "a link stays a link to what it names" "$(is "$(readlink "$unpacked/linked/link")" beside.txt)"
check "an executable file stays executable" "$([ -x "$unpacked/run.sh" ] && echo true || echo false)"
check "the archive holds no commit id, as git archive of a commit would" \
  "$(is "$(grep -c -a -F "$first" "$out/archive.tar" || true)" 0)"
check "it holds no file below archive/, where a package file would split the repository" "$(is "$([ -e "$out/archive" ] && echo archive)" "")"
check "a module file's bytes are the commit's" \
  "$(cmp -s "$out/modules/dir/inside.txt" <(git -C "$origin" cat-file blob "$first:dir/inside.txt") && echo true || echo false)"
check "a module path the commit lacks writes nothing" "$(is "$([ -e "$out/modules/missing.mod" ] && echo written)" "")"
again=$work/archive-again
run "$again" --archive=dir --archive=linked --archive=run.sh --archive=missing "$origin" "$first" "$again"
check "the same files make the same archive, byte for byte" "$(cmp -s "$out/archive.tar" "$again/archive.tar" && echo true || echo false)"
out=$work/archive-absent
run "$out" --archive=dir "$origin" 0123456789abcdef0123456789abcdef01234567 "$out"
check "a commit neither the checkout nor an origin holds: it exits 1" "$(is "$status" 1)"
check "it writes no archive" "$(is "$([ -e "$out/archive.tar" ] && echo archive)" "")"

echo "case: a Bazel package's file below files/"
packaged=$work/packaged
mkdir -p "$packaged/api"
printf 'go_library()\n' > "$packaged/api/BUILD.bazel"
printf 'package api\n' > "$packaged/api/version.go"
git -C "$packaged" init -q
git -C "$packaged" add -A
git -C "$packaged" -c user.name=fixture -c user.email=fixture@example.invalid commit -q -m packaged
packaged_commit=$(git -C "$packaged" rev-parse HEAD)
out=$work/packaged-out
run "$out" "$packaged" "$packaged_commit" "$out" api/
check "a directory's path that holds a BUILD.bazel: it exits 1" "$(is "$status" 1)"
check "it names the file and says to use archive" "$(contains "$err" "holds api/BUILD.bazel, which below files/ would make its directory a Bazel package")"
out=$work/packaged-archive
run "$out" --archive=api "$packaged" "$packaged_commit" "$out"
check "the same directory as an archive: it exits 0" "$(is "$status" 0)"
check "the archive holds the package's file and the file below it" \
  "$(is "$(tar -t -f "$out/archive.tar" | grep -v '/$' | sort | paste -sd ' ')" "./api/BUILD.bazel ./api/version.go")"

echo "case: the packages a Go package imports, transitively"
gomod=$work/gomod
mkdir -p "$gomod/m/a" "$gomod/m/b" "$gomod/m/c" "$gomod/m/d" "$gomod/m/e" "$gomod/m/f" "$gomod/m/c/embedded"
printf 'module example.com/m\n' > "$gomod/m/go.mod"
printf 'package a\n\nimport (\n\t"fmt"\n\n\tb "example.com/m/b"\n)\n' > "$gomod/m/a/a.go"
printf 'package a\n\nimport "example.com/m/e" // the root test reads it\n' > "$gomod/m/a/a_test.go"
printf 'package b\n\nimport _ "example.com/m/c"\n\n// "example.com/m/f" is named in a comment, not imported.\nvar s = "example.com/m/f"\n' > "$gomod/m/b/b.go"
printf 'package b\n\nimport "example.com/m/d"\n' > "$gomod/m/b/b_test.go"
printf 'package c\n' > "$gomod/m/c/c.go"
printf 'embedded\n' > "$gomod/m/c/embedded/data.txt"
for p in d e f; do printf 'package %s\n' "$p" > "$gomod/m/$p/$p.go"; done
git -C "$gomod" init -q
git -C "$gomod" add -A
git -C "$gomod" -c user.name=fixture -c user.email=fixture@example.invalid commit -q -m gomod
gomod_commit=$(git -C "$gomod" rev-parse HEAD)
out=$work/gomod-out
run "$out" --go-module=example.com/m=m --go-root=m/a --archive=m/go.mod "$gomod" "$gomod_commit" "$out"
check "it exits 0" "$(is "$status" 0)"
check "the archive holds the root, what it and its tests import, transitively, and the module file" \
  "$(is "$(tar -t -f "$out/archive.tar" | grep -v '/$' | sort | paste -sd ' ')" "./m/a/a.go ./m/a/a_test.go ./m/b/b.go ./m/b/b_test.go ./m/c/c.go ./m/c/embedded/data.txt ./m/e/e.go ./m/go.mod")"
check "it says how many packages it took" "$(contains "$err" "the archive holds the 4 package directories m/a import in example.com/m")"
run "$work/gomod-bad" --go-root=m/a "$gomod" "$gomod_commit" "$work/gomod-bad"
check "a root with no module: it exits 2" "$(is "$status" 2)"
run "$work/gomod-bad" --go-module=example.com/m "$gomod" "$gomod_commit" "$work/gomod-bad"
check "a module with no directory: it exits 2" "$(is "$status" 2)"

echo "case: bad arguments"
out=$work/bad
run "$out" "$origin" "$first" "$out"
check "no path: it exits 2" "$(is "$status" 2)"
for path in ../top.txt /top.txt / dir// ../ dir/./inside.txt dir//inside.txt ''; do
  run "$out" "$origin" "$first" "$out" "$path"
  check "the path '$path': it exits 2" "$(is "$status" 2)"
done
run "$out" "$origin" main "$out" top.txt
check "a branch name for a commit id: it exits 1" "$(is "$status" 1)"
check "it says it is no full commit id" "$(contains "$err" "main is not a full commit id")"
check "the bad arguments wrote no file" "$(is "$(find "$out" -path "$out/files/*" -type f | wc -l)" 0)"

summary "change-base.sh writes the change base's files from the checkout or its origin, and refuses what it cannot read"
