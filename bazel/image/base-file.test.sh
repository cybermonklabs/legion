#!/usr/bin/env bash
# Tests base_file (bazel/image/defs.bzl) over the fixture image of bazel/image/BUILD.bazel: the
# status layer three writes again after layer two's whiteout removed layer one's, /etc/keep from
# layer one, and /etc/gone/new from layer two, as the rule extracted them. Then base-file.sh, the
# rule's action, run over the same layout: /etc/gone/file, which layer two's opaque directory
# hides, /etc/removed, which its whiteout removes, and a path no layer holds are each refused,
# naming the path.
#
# Usage: base-file.test.sh <bsdtar> <jq> <layout> <keep> <new> <status>, the tools as rlocation
# paths and the rest from the harness's root.
set -uo pipefail

bsdtar=$TEST_SRCDIR/$1 jq=$TEST_SRCDIR/$2 layout=$3
work=$(mktemp -d "${TEST_TMPDIR:-/tmp}/base-file.XXXXXX")
trap 'rm -rf "$work"' EXIT
failures=0

# holds <file> <text> <what>: the file is that one line.
holds() {
  if [ "$(cat "$1")" = "$2" ]; then
    echo "ok: $3"
  else
    echo "FAIL: $3: it holds '$(cat "$1")', not '$2'"
    failures=$((failures + 1))
  fi
}
holds "$4" "kept from layer one" "a file of layer one that no later layer touches"
holds "$5" "added by layer two" "a file layer two adds under the directory it makes opaque"
holds "$6" "the status layer three writes again" "a file layer three writes after layer two's whiteout"

# refused <path> <reason>: base-file.sh fails on the path, naming it and the reason.
refused() {
  local status=0 out
  out=$(bash bazel/image/base-file.sh "$bsdtar" "$jq" "$layout" "$1" "$work/out" 2>&1) || status=$?
  if [ "$status" != 0 ] && [[ $out == *"$1"*"$2"* ]]; then
    echo "ok: $1 is refused: $out"
  else
    echo "FAIL: $1: exit $status, and the output does not name it and '$2': $out"
    failures=$((failures + 1))
  fi
}
refused /etc/gone/file "no layer of the image leaves it"
refused /etc/removed "no layer of the image leaves it"
refused /etc/absent "no layer of the image leaves it"

[ "$failures" = 0 ] || { echo "base-file.test.sh: $failures case(s) failed"; exit 1; }
echo "base-file.test.sh: every case passed"
