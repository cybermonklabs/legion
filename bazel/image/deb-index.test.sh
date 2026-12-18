#!/usr/bin/env bash
# Tests deb-index.sh, deb_index's action (bazel/image/dpkg.bzl), over real tars: curl's and libc6's
# of @closure_fixture for amd64, libc6's control for arm64, and the deb row of testdata/row. Each
# case writes the manifest deb_index writes from its two dicts, one line a key, and runs the script
# for amd64. The set and the row index, sorted by name; the script refuses, naming the labels, a
# control keyed to another package's value, a value one dict alone holds, two values of one
# package and a control of arm64. The row's name and version are its control's, so a row whose
# version moved indexes at the new version from the same manifest.
#
# Usage: deb-index.test.sh <bsdtar> <curl data> <curl control> <curl version> <libc6 data>
#          <libc6 control> <libc6 version> <libc6 arm64 control> <row data> <row control>,
#        the closure's files and the tool as rlocation paths, the row's from the harness's root.
set -uo pipefail

bsdtar=$TEST_SRCDIR/$1
curl_data=$TEST_SRCDIR/$2 curl_control=$TEST_SRCDIR/$3 curl_version=$4
libc6_data=$TEST_SRCDIR/$5 libc6_control=$TEST_SRCDIR/$6 libc6_version=$7
libc6_arm64_control=$TEST_SRCDIR/$8
row_data=$PWD/$9 row_control=$PWD/${10}
work=$(mktemp -d "${TEST_TMPDIR:-/tmp}/deb-index.XXXXXX")
trap 'rm -rf "$work"' EXIT
failures=0

curl="curl $curl_version"
libc6="libc6 $libc6_version"
row="row:@fixture_row//:fixture_row"

# index <case> <want exit> <want text> <manifest line>...: runs the script on those lines, each
# `<side>|<value>|<label>|<path>`, and checks its exit and that its output, the index on a pass,
# holds the text.
index() {
  local name=$1 want=$2 text=$3 status=0 out
  shift 3
  printf '%s\n' "$@" | tr '|' '\t' > "$work/manifest"
  rm -f "$work/index.tsv"
  out=$(bash bazel/image/deb-index.sh "$bsdtar" amd64 "$work/manifest" "$work/index.tsv" 2>&1) || status=$?
  [ "$status" != 0 ] || out=$(cat "$work/index.tsv")
  if [ "$status" != "$want" ]; then
    echo "FAIL: $name: exit $status, want $want: $out"
    failures=$((failures + 1))
  elif [[ $out != *"$text"* ]]; then
    echo "FAIL: $name: the output does not hold '$text': $out"
    failures=$((failures + 1))
  else
    echo "ok: $name"
  fi
}

tab=$'\t'
index "the set and the row index by name, each control its value's package" 0 \
  "curl${tab}$curl_version${tab}$curl_data${tab}$curl_control
fixture-row${tab}1.0-1${tab}$row_data${tab}$row_control
libc6${tab}$libc6_version${tab}$libc6_data${tab}$libc6_control" \
  "data|$curl|@curl//:data|$curl_data" "control|$curl|@curl//:control|$curl_control" \
  "data|$libc6|@libc6//:data|$libc6_data" "control|$libc6|@libc6//:control|$libc6_control" \
  "data|$row|@fixture_row//:data|$row_data" "control|$row|@fixture_row//:control|$row_control"

index "a control keyed to another package's value is refused, naming it" 1 \
  "deb_index: @libc6//:control is keyed \"$curl\", and its control says Package libc6, Version $libc6_version" \
  "data|$curl|@curl//:data|$curl_data" "control|$curl|@libc6//:control|$libc6_control"

index "a value the data dict alone holds is refused, naming its label" 1 \
  "deb_index: @curl//:data is a data tar keyed \"$curl\", and no control is" \
  "data|$curl|@curl//:data|$curl_data" \
  "data|$libc6|@libc6//:data|$libc6_data" "control|$libc6|@libc6//:control|$libc6_control"

index "a value the control dict alone holds is refused, naming its label" 1 \
  "deb_index: @curl//:control is a control keyed \"$curl\", and no data tar is" \
  "control|$curl|@curl//:control|$curl_control"

index "two values of one package are refused, naming both" 1 \
  "deb_index: @curl//:control and @curl_row//:control are both the package curl" \
  "data|$curl|@curl//:data|$curl_data" "control|$curl|@curl//:control|$curl_control" \
  "data|row:@curl_row|@curl_row//:data|$curl_data" "control|row:@curl_row|@curl_row//:control|$curl_control"

index "a control of arm64 in an amd64 set is refused, naming it" 1 \
  "deb_index: @libc6_arm64//:control is libc6 $libc6_version for arm64, in a set for amd64" \
  "data|$libc6|@libc6//:data|$libc6_data" "control|$libc6|@libc6_arm64//:control|$libc6_arm64_control"

# The row at another version: its control tar rebuilt with the Version line moved, the manifest
# unchanged but for the tar's path.
mkdir "$work/moved"
"$bsdtar" -xpf "$row_control" -C "$work/moved"
sed -i 's/^Version: 1.0-1$/Version: 1.0-2/' "$work/moved/control"
(cd "$work/moved" && "$bsdtar" -czf "$work/moved.tar.gz" --format=gnutar ./*)
index "the row with its version moved indexes at its control's new version" 0 \
  "fixture-row${tab}1.0-2${tab}$row_data${tab}$work/moved.tar.gz" \
  "data|$row|@fixture_row//:data|$row_data" "control|$row|@fixture_row//:control|$work/moved.tar.gz"

[ "$failures" = 0 ] || { echo "deb-index.test.sh: $failures case(s) failed"; exit 1; }
echo "deb-index.test.sh: every case passed"
