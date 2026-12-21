#!/usr/bin/env bash
# Harness for bazel/change-base-archive.sh: two trees of the same files' paths and bytes, written
# in another order with other modes, times and umask, give byte-identical tars; a tree with one byte
# changed, and one with a file's path changed, give another tar; the tar holds the files alone,
# sorted, each of mode 0644, time 0 and owner 0, with their bytes, and files/ is gone; a tree of no
# files gives a tar of no entries; and bad arguments are refused.
#
# Run from anywhere: bash bazel/change-base-archive.test.sh
set -euo pipefail

script_dir=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
repo_root=$(cd "$script_dir/.." && pwd)
# shellcheck source=.github/scripts/test-lib.sh
source "$repo_root/.github/scripts/test-lib.sh"
tool=$script_dir/change-base-archive.sh

work=$(mktemp -d)
trap 'rm -rf -- "$work"' EXIT

# tree <name> <order: forward or backward> <umask> <mtime>: a repository directory under $work
# whose files/ holds the fixture's files, written in that order under that umask and touched to
# that time, a BUILD file among them; prints its path.
tree() {
  local out=$work/$1 file
  local files=(go.mod pkg/a/BUILD.bazel pkg/a/a.go pkg/a/testdata/x.md pkg/b/b.go run.sh)
  if [ "$2" = backward ]; then files=(run.sh pkg/b/b.go pkg/a/testdata/x.md pkg/a/a.go pkg/a/BUILD.bazel go.mod); fi
  (
    umask "$3"
    for file in "${files[@]}"; do
      mkdir -p "$out/files/$(dirname "$file")"
      printf 'the bytes of %s\n' "$file" > "$out/files/$file"
    done
    chmod +x "$out/files/run.sh"
    find "$out/files" -exec touch -d "$4" {} +
  )
  printf '%s' "$out"
}

same() { cmp -s "$1" "$2" && echo true || echo false; }

echo "case: the same files' paths and bytes"
first=$(tree first forward 022 '2001-02-03 04:05:06')
second=$(tree second backward 077 '2025-06-07 08:09:10')
status=0
bash "$tool" "$first" || status=$?
check "it exits 0" "$(is "$status" 0)"
bash "$tool" "$second"
check "files/ is gone" "$([ ! -e "$first/files" ] && echo true || echo false)"
check "the two tars are byte-identical" "$(same "$first/files.tar" "$second/files.tar")"
listing=$(tar -tvf "$first/files.tar")
check "the tar holds the files alone, sorted by byte" \
  "$(is "$(tar -tf "$first/files.tar" | tr '\n' ' ')" "./go.mod ./pkg/a/BUILD.bazel ./pkg/a/a.go ./pkg/a/testdata/x.md ./pkg/b/b.go ./run.sh ")"
check "each entry is a file of mode 0644, owner 0/0 and time 0" \
  "$(is "$(grep -cE '^-rw-r--r-- 0/0 +[0-9]+ 1970-01-01 00:00 ' <<<"$listing")" 6)"
check "an entry holds its file's bytes" \
  "$(is "$(tar -xOf "$first/files.tar" ./pkg/a/a.go)" "the bytes of pkg/a/a.go")"

echo "case: one byte changed"
changed=$(tree changed forward 022 '2001-02-03 04:05:06')
printf 'the bytes of pkg/a/a.gO\n' > "$changed/files/pkg/a/a.go"
touch -d '2001-02-03 04:05:06' "$changed/files/pkg/a/a.go"
bash "$tool" "$changed"
check "the tar differs" "$(is "$(same "$first/files.tar" "$changed/files.tar")" false)"

echo "case: one path changed"
moved=$(tree moved forward 022 '2001-02-03 04:05:06')
mv "$moved/files/pkg/b/b.go" "$moved/files/pkg/b/c.go"
bash "$tool" "$moved"
check "the tar differs" "$(is "$(same "$first/files.tar" "$moved/files.tar")" false)"

echo "case: a base that holds none of the paths"
mkdir -p "$work/empty"
bash "$tool" "$work/empty"
check "it writes a tar of no entries" "$(is "$(tar -tf "$work/empty/files.tar" | wc -l)" 0)"

echo "case: bad arguments"
status=0
bash "$tool" 2> /dev/null || status=$?
check "no directory: it exits 2" "$(is "$status" 2)"
status=0
bash "$tool" "$work/missing" 2> /dev/null || status=$?
check "a missing directory: it exits 2" "$(is "$status" 2)"

summary "change-base-archive.sh writes one canonical tar of a change base's files"
