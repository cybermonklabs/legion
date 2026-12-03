#!/usr/bin/env bash
# Tests for `kind-image-join.sh`: five parts and their sum join into the archive they were split
# from, and a missing part, a sixth part, a file whose name holds two parts' names, a changed byte,
# a missing sum, a sum file that holds no sum and one that names another file each fail, naming
# the part or the file, with no archive left behind; an append that fails, under a file-size limit,
# leaves the parts it did not append and no archive. The parts are cut from a fixture archive by the
# same `split` the image job runs (.github/actions/kind/image), so what is joined is what a leg
# downloads. The archive is the numbers 1 to 30000, one a line, so the changed byte is known to
# change.
#
# Run from anywhere: .github/scripts/kind-image-join.test.sh
# CI runs it in ci.yaml's test job.
set -euo pipefail

script_dir=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
join="$script_dir/kind-image-join.sh"
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT

# shellcheck source=.github/scripts/test-lib.sh
source "$script_dir/test-lib.sh"

# stage <dir>: a directory holding the five parts of a fixture archive and its sum, as a leg's
# download leaves them; the archive itself is kept as <dir>.want.
stage() {
  local dir="$1"
  mkdir -p "$dir"
  seq 1 30000 >"$dir.want"
  cp "$dir.want" "$dir/worker-image.tar"
  (
    cd "$dir"
    sha256sum worker-image.tar >worker-image.tar.sha256
    split --number=5 --numeric-suffixes --suffix-length=1 worker-image.tar worker-image.tar.part-
    rm worker-image.tar
  )
}

# joined <dir> [<blocks>]: runs the script under test in <dir>, under a file-size limit of <blocks>
# 1024-byte blocks where one is given, leaving its stderr in `err` and its exit code in `rc`.
joined() {
  set +e
  (
    [ -z "${2:-}" ] || ulimit -f "$2"
    cd "$1" && "$join"
  ) >/dev/null 2>"$work/stderr"
  rc=$?
  set -e
  err=$(cat "$work/stderr")
}

echo "case: five parts and their sum"
stage "$work/whole"
joined "$work/whole"
check "exits 0" "$(is "$rc" 0)"
check "joins the archive the parts were cut from" "$(cmp -s "$work/whole/worker-image.tar" "$work/whole.want" && echo true || echo false)"
check "leaves no part" "$(is "$(find "$work/whole" -name 'worker-image.tar.part-*' | wc -l)" 0)"

echo
echo "case: part 2 missing"
stage "$work/missing"
rm "$work/missing/worker-image.tar.part-2"
joined "$work/missing"
check "exits non-zero" "$(is "$rc" 1)"
check "names the part" "$(contains "$err" 'worker-image.tar.part-2 is missing')"
check "leaves no archive" "$(is "$([ -e "$work/missing/worker-image.tar" ] && echo yes || echo no)" no)"
check "joins nothing" "$(is "$(find "$work/missing" -name 'worker-image.tar.part-*' | wc -l)" 4)"

echo
echo "case: a sixth part"
stage "$work/sixth"
cp "$work/sixth/worker-image.tar.part-4" "$work/sixth/worker-image.tar.part-5"
joined "$work/sixth"
check "exits non-zero" "$(is "$rc" 1)"
check "names the part" "$(contains "$err" 'worker-image.tar.part-5 is no part of the five')"
check "leaves no archive" "$(is "$([ -e "$work/sixth/worker-image.tar" ] && echo yes || echo no)" no)"

echo
echo "case: a file whose name holds two parts' names"
stage "$work/spaced"
: >"$work/spaced/worker-image.tar.part-0 worker-image.tar.part-1"
joined "$work/spaced"
check "exits non-zero" "$(is "$rc" 1)"
check "names the file" "$(contains "$err" 'worker-image.tar.part-0 worker-image.tar.part-1 is no part of the five')"
check "leaves no archive" "$(is "$([ -e "$work/spaced/worker-image.tar" ] && echo yes || echo no)" no)"

echo
echo "case: a part with a changed byte"
stage "$work/changed"
printf 'X' | dd of="$work/changed/worker-image.tar.part-3" bs=1 seek=7 conv=notrunc status=none
joined "$work/changed"
check "exits non-zero" "$(is "$rc" 1)"
check "names the sum" "$(contains "$err" 'does not match worker-image.tar.sha256')"
check "deletes the archive it joined" "$(is "$([ -e "$work/changed/worker-image.tar" ] && echo yes || echo no)" no)"

echo
echo "case: no sum"
stage "$work/nosum"
rm "$work/nosum/worker-image.tar.sha256"
joined "$work/nosum"
check "exits non-zero" "$(is "$rc" 1)"
check "names the file" "$(contains "$err" 'worker-image.tar.sha256 is missing')"
check "leaves no archive" "$(is "$([ -e "$work/nosum/worker-image.tar" ] && echo yes || echo no)" no)"

echo
echo "case: a sum file that names another file, whose own sum is right, with two parts swapped"
# sha256sum --check would hash the file the sum file names and pass: the archive's own sum is
# what the join must compare.
stage "$work/decoy"
(
  cd "$work/decoy"
  printf 'decoy\n' >decoy
  sha256sum decoy >worker-image.tar.sha256
  mv worker-image.tar.part-1 swap && mv worker-image.tar.part-2 worker-image.tar.part-1 && mv swap worker-image.tar.part-2
)
joined "$work/decoy"
check "exits non-zero" "$(is "$rc" 1)"
check "names the sum" "$(contains "$err" 'does not match worker-image.tar.sha256')"
check "deletes the archive it joined" "$(is "$([ -e "$work/decoy/worker-image.tar" ] && echo yes || echo no)" no)"

echo
echo "case: a sum file that holds no sum"
stage "$work/nodigest"
echo "not a sum" >"$work/nodigest/worker-image.tar.sha256"
joined "$work/nodigest"
check "exits non-zero" "$(is "$rc" 1)"
check "names the file" "$(contains "$err" 'worker-image.tar.sha256 holds no sha256')"
check "joins nothing" "$(is "$(find "$work/nodigest" -name 'worker-image.tar.part-*' | wc -l)" 5)"

echo
echo "case: an append that fails, under a file-size limit that holds part 0 and not part 1"
# The archive is about 169 KB, so each part is about 34 KB, and 60 blocks of 1024 bytes are about
# 61 KB. A write past the limit takes SIGXFSZ, so the join may end with a status other than 1.
stage "$work/full"
joined "$work/full" 60
check "exits non-zero" "$([ "$rc" -ne 0 ] && echo true || echo false)"
check "leaves no archive" "$(is "$([ -e "$work/full/worker-image.tar" ] && echo yes || echo no)" no)"
check "leaves the four parts it did not append" "$(is "$(cd "$work/full" && echo worker-image.tar.part-*)" 'worker-image.tar.part-1 worker-image.tar.part-2 worker-image.tar.part-3 worker-image.tar.part-4')"

summary "kind-image-join.sh"
