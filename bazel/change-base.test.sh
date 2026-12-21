#!/usr/bin/env bash
# Harness for bazel/change-base.sh over scratch repositories: the bytes of a file, a nested file,
# an executable file and a file of NUL, CR and non-UTF-8 bytes, each as the commit holds it, and
# nothing for a path the commit lacks; a directory's path, which writes each file below it as the
# commit holds them; many files in one read, an empty one, one with no last newline and one larger
# than a pipe's buffer among them, each with its own bytes; a file's path the commit holds as a
# directory, a symbolic link or a submodule refused by name, and a directory's path it holds as a
# file or with a symbolic link or a submodule below it; listed directories (--list), whose files'
# modes, blob ids and paths it writes, sorted, and none of their bytes, refused as a directory's
# path is; a commit a clone one commit deep lacks, fetched from its origin with no ref, shallow list
# or object of the clone's written and no scratch left, also where the origin is a path relative to
# the clone; and a commit no one holds, a checkout with no origin, a directory that is no checkout,
# and bad arguments refused.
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
mkdir -p "$origin/prefixes/deep/entry_nested"
printf 'entry\n' > "$origin/prefixes/deep/entry_valid.go"
printf 'test\n' > "$origin/prefixes/deep/entry_valid_test.go"
printf 'nested\n' > "$origin/prefixes/deep/entry_nested/inside.go"
ln -s entry_valid.go "$origin/prefixes/deep/bad_link"
printf '{"version": 1, "fingerprints": {}}\n' > "$origin/web/scripts/baseline.json"
printf 'top\n' > "$origin/top.txt"
printf '#!/bin/sh\n' > "$origin/run.sh"
chmod +x "$origin/run.sh"
printf 'a\0b\r\n\377\376\n' > "$origin/bytes.bin"
printf 'inside\n' > "$origin/dir/inside.txt"
printf 'deep\n' > "$origin/dir/nested/deep.txt"
mkdir -p "$origin/batch"
: > "$origin/batch/empty"
printf 'no last newline' > "$origin/batch/nonl"
head -c 200000 /dev/urandom > "$origin/batch/large.bin"
printf 'after\n' > "$origin/batch/zz-after.txt"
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
check "with no listed directory it writes no listing" "$([ ! -e "$out/listing" ] && echo true || echo false)"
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

echo "case: a file prefix selects only matching files directly in its directory"
out=$work/prefix
run "$out" --exclude-prefix-suffix _test.go "$origin" "$first" "$out" 'prefixes/deep/entry_*'
check "it exits 0" "$(is "$status" 0)"
check "it writes only the entry, not its test, nested directory or neighbors" \
  "$(is "$(find "$out" -type f -printf '%P\n')" "files/prefixes/deep/entry_valid.go")"

echo "case: a file prefix matches a symbolic link"
out=$work/prefix-link
run "$out" "$origin" "$first" "$out" 'prefixes/deep/bad_*'
check "it exits 1" "$(is "$status" 1)"
check "it names the link as no file" "$(contains "$err" "holds prefixes/deep/bad_link as a blob of mode 120000, not as a file")"

echo "case: a file prefix cannot be empty at any depth"
out=$work/prefix-empty
for path in '*' 'prefixes/*' 'prefixes/deep/*' 'prefixes/*/entry_*'; do
  run "$out" "$origin" "$first" "$out" "$path"
  check "$path: it exits 2" "$(is "$status" 2)"
  check "$path: it names the invalid prefix" "$(contains "$err" 'is not a file prefix')"
done

echo "case: many files in one read"
out=$work/batch
run "$out" "$origin" "$first" "$out" batch/ top.txt
check "it exits 0" "$(is "$status" 0)"
for path in batch/empty batch/nonl batch/large.bin batch/zz-after.txt top.txt; do
  check "it writes $path as the commit holds it" \
    "$(cmp -s "$out/files/$path" <(git -C "$origin" cat-file blob "$first:$path") && echo true || echo false)"
done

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

echo "case: listed directories"
out=$work/listed
run "$out" --list dir/ --list web/ --list missing/ "$origin" "$first" "$out" top.txt
check "it exits 0" "$(is "$status" 0)"
expected=$work/expected-listing
: > "$expected"
for path in dir/inside.txt dir/nested/deep.txt web/scripts/baseline.json; do
  printf '100644 %s\t%s\0' "$(git -C "$origin" rev-parse "$first:$path")" "$path" >> "$expected"
done
check "it lists each file below each listed directory the commit holds by mode, blob id and path, sorted, and nothing for the one it lacks" \
  "$(cmp -s "$out/listing" "$expected" && echo true || echo false)"
check "it reads no byte of a listed file" "$(is "$(cd "$out/files" && find . -type f | sort | paste -sd ' ')" "./top.txt")"
out=$work/listed-order
run "$out" --list web/ --list dir/ "$origin" "$first" "$out" top.txt
check "the listing is sorted by path whatever the order of the listed directories" \
  "$(cmp -s "$out/listing" "$expected" && echo true || echo false)"
out=$work/listed-second
run "$out" --list dir/ "$origin" "$second" "$out" top.txt
check "another commit's listing holds its own files" \
  "$(is "$(tr '\0' '\n' < "$out/listing" | cut -f 2 | paste -sd ' ')" "dir/added.txt dir/inside.txt")"
for given in "top.txt/|holds top.txt as a blob of mode 100644, not as a directory" \
  "linked/|holds linked/link as a blob of mode 120000, not as a file" \
  "sub/|holds sub/module as a commit of mode 160000, not as a file"; do
  path=${given%%|*}
  out=$work/listed-kind-${path%/}
  run "$out" --list "$path" "$origin" "$second" "$out" top.txt
  check "--list $path: it exits 1" "$(is "$status" 1)"
  check "--list $path: it names what the commit holds" "$(contains "$err" "${given#*|}")"
  check "--list $path: it writes no listing" "$([ ! -e "$out/listing" ] && echo true || echo false)"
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
run "$out" --list dir/ "$clone" "$first" "$out" web/scripts/baseline.json bytes.bin missing.txt dir/
check "it exits 0" "$(is "$status" 0)"
for path in web/scripts/baseline.json bytes.bin dir/inside.txt dir/nested/deep.txt; do
  check "it writes $path as the fetched commit holds it" \
    "$(cmp -s "$out/files/$path" <(git -C "$origin" cat-file blob "$first:$path") && echo true || echo false)"
done
check "it writes nothing for the path the commit lacks" "$(is "$(find "$out/files" -type f | wc -l)" 4)"
: > "$expected"
for path in dir/inside.txt dir/nested/deep.txt; do
  printf '100644 %s\t%s\0' "$(git -C "$origin" rev-parse "$first:$path")" "$path" >> "$expected"
done
check "it lists the listed directory as the fetched commit holds it" \
  "$(cmp -s "$out/listing" "$expected" && echo true || echo false)"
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
run "$out" --list dir "$origin" "$first" "$out" top.txt
check "--list of a path with no last /: it exits 2" "$(is "$status" 2)"
check "it says a listed path is a directory's" "$(contains "$err" "--list dir is no directory's path, which ends in /")"
for path in ../ / dir//; do
  run "$out" --list "$path" "$origin" "$first" "$out" top.txt
  check "--list '$path': it exits 2" "$(is "$status" 2)"
done
run "$out" --list
check "--list with no directory: it exits 2" "$(is "$status" 2)"
check "the bad arguments wrote no file" "$(is "$(find "$out" -path "$out/files/*" -type f | wc -l)" 0)"
check "the bad arguments wrote no listing" "$([ ! -e "$out/listing" ] && echo true || echo false)"

summary "change-base.sh writes the change base's files from the checkout or its origin, and refuses what it cannot read"
