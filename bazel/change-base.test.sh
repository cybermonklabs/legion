#!/usr/bin/env bash
# Harness for bazel/change-base.sh over scratch repositories: the bytes of a file, a nested file,
# an executable file and a file of NUL, CR and non-UTF-8 bytes, each as the commit holds it, and
# nothing for a path the commit lacks; a directory's path, which writes each file below it as the
# commit holds them; a file's path the commit holds as a directory, a symbolic link or a submodule
# refused by name, and a directory's path it holds as a file or with a symbolic link or a
# submodule below it; --name's listing, named: each file of the whole commit whose own name
# matches a pattern, nested ones and one whose name holds a newline among them, NUL-terminated and
# in byte order, empty where none matches, absent without --name, and a symbolic link or a
# submodule of a matching name refused; the blobs a partial clone lacks below a directory's path,
# fetched in one request; a commit a clone one commit deep lacks, fetched from its
# origin with no ref, shallow list or object of the clone's written and no scratch left, also
# where the origin is a path relative to the clone, its named listing read from the fetch; and a
# commit no one holds, a checkout with no origin, a directory that is no checkout, and bad
# arguments refused.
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
check "without --name it writes no named" "$(is "$(test -e "$out/named" && echo true || echo false)" false)"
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

# named_is <out> <path>...: true where <out>/named holds exactly the paths, in that order, each
# followed by a NUL byte, and is empty where no path is given.
named_is() {
  local out=$1
  shift
  if [ "$#" -eq 0 ]; then
    [ -f "$out/named" ] && [ ! -s "$out/named" ] && echo true || echo false
    return
  fi
  cmp -s "$out/named" <(printf '%s\0' "$@") && echo true || echo false
}
# has <text> <string>: true where the text holds the string as it is, with no pattern read.
has() { [[ $1 == *"$2"* ]] && echo true || echo false; }

echo "case: --name lists each file of the whole commit whose own name matches a pattern"
# A commit of migration-named files at the root and in nested directories, one whose name holds a
# newline, a rollback script and another file; then a symbolic link of a matching name, then (the
# link gone) a submodule of one.
named_origin=$work/named-origin
newline_name=$'a/0004_new\nline.up.sql'
mkdir -p "$named_origin/a/migrations" "$named_origin/a/b/c"
printf 'root\n' > "$named_origin/0003_root.up.sql"
printf 'x\n' > "$named_origin/a/migrations/0001_x.up.sql"
printf 'x down\n' > "$named_origin/a/migrations/0001_x.down.sql"
printf 'y\n' > "$named_origin/a/b/c/0002_y.up.sql"
printf 'newline\n' > "$named_origin/$newline_name"
printf 'notes\n' > "$named_origin/notes.txt"
git -C "$named_origin" init -q
git -C "$named_origin" add -A
plain=$(commit "$named_origin" plain)
ln -s ../0003_root.up.sql "$named_origin/a/link.up.sql"
git -C "$named_origin" add -A
linked=$(commit "$named_origin" linked)
git -C "$named_origin" rm -q a/link.up.sql
git -C "$named_origin" update-index --add --cacheinfo "160000,$plain,sub/0005_module.up.sql"
moduled=$(commit "$named_origin" moduled)

out=$work/named-up
run "$out" --name '*.up.sql' "$named_origin" "$plain" "$out" notes.txt
check "it exits 0" "$(is "$status" 0)"
check "it lists each matching file, nested and newline-named ones among them, NUL-terminated in byte order" \
  "$(named_is "$out" 0003_root.up.sql "$newline_name" a/b/c/0002_y.up.sql a/migrations/0001_x.up.sql)"
check "it still writes the paths it reads" \
  "$(cmp -s "$out/files/notes.txt" <(git -C "$named_origin" cat-file blob "$plain:notes.txt") && echo true || echo false)"
out=$work/named-two
run "$out" --name '*.up.sql' --name '*.down.sql' "$named_origin" "$plain" "$out" notes.txt
check "two patterns: it exits 0" "$(is "$status" 0)"
check "two patterns: it lists the files that match either, once each, in byte order" \
  "$(named_is "$out" 0003_root.up.sql "$newline_name" a/b/c/0002_y.up.sql a/migrations/0001_x.down.sql a/migrations/0001_x.up.sql)"
for pattern in '*.nothing' migrations; do
  out=$work/named-none-${pattern//[^a-z]/}
  run "$out" --name "$pattern" "$named_origin" "$plain" "$out" notes.txt
  check "'$pattern', which no file's name matches: it exits 0" "$(is "$status" 0)"
  check "'$pattern', which no file's name matches: it writes named empty" "$(named_is "$out")"
done

echo "case: --name refuses a symbolic link or a submodule of a matching name"
for given in "$linked|holds a/link.up.sql, whose name matches *.up.sql, as a blob of mode 120000, not as a file" \
  "$moduled|holds sub/0005_module.up.sql, whose name matches *.up.sql, as a commit of mode 160000, not as a file"; do
  out=$work/named-kind-${given%%|*}
  run "$out" --name '*.up.sql' "$named_origin" "${given%%|*}" "$out" notes.txt
  check "${given#*|}: it exits 1" "$(is "$status" 1)"
  check "${given#*|}: it names the entry" "$(has "$err" "${given#*|}")"
done
out=$work/named-kind-other
run "$out" --name '*.down.sql' "$named_origin" "$linked" "$out" notes.txt
check "a link whose name no pattern matches: it exits 0" "$(is "$status" 0)"
check "a link whose name no pattern matches: it is not listed" "$(named_is "$out" a/migrations/0001_x.down.sql)"

echo "case: a partial clone that lacks the blobs below a directory's path fetches them in one request"
partial=$work/partial
git clone -q --no-checkout --filter=blob:none "file://$origin" "$partial"
promisors() { find "$partial/.git/objects/pack" -name '*.promisor' | wc -l; }
before=$(promisors)
out=$work/partial-dir
run "$out" "$partial" "$first" "$out" dir/
check "a partial clone: it exits 0" "$(is "$status" 0)"
check "a partial clone: it writes each file below dir/" \
  "$(is "$(cd "$out/files" && find . -type f | sort | paste -sd ' ')" "./dir/inside.txt ./dir/nested/deep.txt")"
check "a partial clone: it fetches the two blobs it lacks in one request" "$(is "$(($(promisors) - before))" 1)"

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
out=$work/fetched-named
run "$out" --name '*.txt' "$clone" "$first" "$out" top.txt
check "--name over a fetched commit: it exits 0" "$(is "$status" 0)"
check "--name over a fetched commit: it lists the fetched commit's matching files" \
  "$(named_is "$out" dir/inside.txt dir/nested/deep.txt linked/beside.txt top.txt)"
check "--name over a fetched commit: no scratch repository is left" \
  "$(is "$(find "$out" -maxdepth 1 -name '.fetch.*' | wc -l)" 0)"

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
run "$out" --name '' "$origin" "$first" "$out" top.txt
check "an empty --name: it exits 2" "$(is "$status" 2)"
run "$out" --name a/b "$origin" "$first" "$out" top.txt
check "a --name pattern that holds /: it exits 2" "$(is "$status" 2)"
check "it says what --name takes" "$(contains "$err" "--name takes a pattern of a file's own name, which holds no /")"
run "$out" --name
check "--name with no pattern: it exits 2" "$(is "$status" 2)"
check "the bad arguments wrote no named" "$(is "$(test -e "$out/named" && echo true || echo false)" false)"
check "the bad arguments wrote no file" "$(is "$(find "$out" -path "$out/files/*" -type f | wc -l)" 0)"

summary "change-base.sh writes the change base's files from the checkout or its origin, and refuses what it cannot read"
