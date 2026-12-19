#!/usr/bin/env bash
# Tests apt_set, deb_layer and dpkg_db (bazel/image/dpkg.bzl) over the fixture set of
# bazel/image/BUILD.bazel, built for linux/amd64 and for linux/arm64: curl's closure of
# @closure_fixture and the row of testdata/row, over the fixture base status (:fixture_base_status,
# testdata/base-status.in with libc6 at the closure's version), which holds zlib1g at an older one,
# curl removed with its configuration kept, and base-files.
#
# For each CPU: the index is the closure of that CPU and the row, sorted by name. The layer holds
# each path once, though the packages share directories, leaves libc6 to the base, holds the
# upgraded zlib1g, curl and the row, with the row's ./bin/ file under ./usr/bin/ at the mode `modes`
# gives and no ./bin/ entry, and the slim path filters' drops. The status holds every package of the
# index as installed, the base's libc6 and base-files stanzas, one stanza a name, sorted, and the
# row's Status and Conffiles fields; the info files are the row's control members, its list, and a
# Multi-Arch: same package's files under <name>:<cpu>.
#
# The fixture set of one CPU, whose caller passes apt_set a CPU constraint, as a set that holds one
# architecture alone must: the target holds that constraint and apt_set's own Linux, and no other.
#
# Usage: apt-layers.test.sh <bsdtar> <base status> <compatibility>, bsdtar as an rlocation path and
# compatibility the target_compatible_with of that set's target, one label a line; the fixture
# outputs are bazel/image/fixture_<kind>_<cpu>.<extension> under the harness's root.
set -uo pipefail

bsdtar=$TEST_SRCDIR/$1 base_status=$2 compatibility=$3
work=$(mktemp -d "${TEST_TMPDIR:-/tmp}/apt-layers.XXXXXX")
trap 'rm -rf "$work"' EXIT
failures=0
# check <what> <command>...: the command passes.
check() {
  local what=$1
  shift
  if "$@"; then
    echo "ok: ${cpu:+$cpu: }$what"
  else
    echo "FAIL: ${cpu:+$cpu: }$what"
    failures=$((failures + 1))
  fi
}
negate() { ! "$@"; }

# stanza <status file> <package>: that package's stanzas.
stanza() { awk -v p="$2" 'BEGIN { RS = ""; ORS = "\n\n" } { split($0, l, "\n") } l[1] == "Package: " p' "$1"; }
field() { awk -v f="$1: " 'index($0, f) == 1 { print substr($0, length(f) + 1) }'; }
libc6_base=$(stanza "$base_status" libc6 | field Version)
md5_conf=$(printf 'setting = 1\n' | md5sum | cut -d ' ' -f 1)

sorted_unique() { [ "$(cut -f 1 "$1")" = "$(cut -f 1 "$1" | LC_ALL=C sort -u)" ]; }
names() { cut -f 1 "$index" | grep -qx "$1"; }
row_indexed() { grep -q "^fixture-row	1.0-1	" "$index"; }
libc6_of_cpu() { awk -F '\t' -v tag="libc6-$cpu" '$1 == "libc6" && index($3, tag) && index($4, tag) { found = 1 } END { exit !found }' "$index"; }
libc6_at_base() { [ "$(awk -F '\t' '$1 == "libc6" { print $2 }' "$index")" = "$libc6_base" ]; }
has() { grep -qx -- "$1" "$work/names"; }
mode_of() { grep -qE "^$1 .* \\$2\$" "$work/listing"; }
no_legacy_dirs() { ! grep -qE '^\./(bin|sbin|lib|lib32|lib64|libx32)/?$' "$work/names"; }
each_once() { [ -z "$("$bsdtar" -tf "$debs" | LC_ALL=C sort | uniq -d)" ]; }
all_installed() {
  local name version
  while IFS=$'\t' read -r name version _; do
    stanza "$status" "$name" | field Version | grep -qxF -- "$version" &&
      stanza "$status" "$name" | grep -qx 'Status: install ok installed' ||
      { echo "  $name $version is not installed in the status"; return 1; }
  done < "$index"
}
one_stanza_each_sorted() { [ "$(grep '^Package:' "$status")" = "$(grep '^Package:' "$status" | LC_ALL=C sort -u)" ]; }
stanza_count() { [ "$(stanza "$status" "$1" | grep -c '^Package:')" = "$2" ]; }
row_fields() {
  stanza "$status" fixture-row | awk -v md5="$md5_conf" '
    NR == 2 && $0 == "Status: install ok installed" { s = 1 }
    $0 == "Conffiles:" { c = NR }
    $0 == " /etc/fixture-row.conf " md5 { m = NR }
    /^Description:/ { d = NR }
    END { exit !(s && c && m == c + 1 && d == m + 1) }'
}
list_lines() { "$bsdtar" -xOf "$db" ./var/lib/dpkg/info/fixture-row.list > "$work/list" && [ "$(head -1 "$work/list")" = /. ] && grep -qx /bin/fixture-row "$work/list"; }

for cpu in amd64 arm64; do
  case $cpu in
    amd64) triplet=x86_64-linux-gnu ;;
    arm64) triplet=aarch64-linux-gnu ;;
  esac
  index=bazel/image/fixture_index_$cpu.tsv
  debs=bazel/image/fixture_debs_$cpu.tar.gz
  db=bazel/image/fixture_dpkg_db_$cpu.tar.gz

  check "the index is sorted by name, one line a package" sorted_unique "$index"
  check "the index holds the closure's curl and libc6 and the row" \
    eval 'names curl && names libc6 && row_indexed'
  check "the index's libc6 is the $cpu package's tars" libc6_of_cpu
  check "the index's libc6 is at the base's version" libc6_at_base

  "$bsdtar" -tvf "$debs" > "$work/listing"
  awk '{ print $NF }' "$work/listing" > "$work/names"
  check "the layer holds each path once, as docker load requires of a layer" each_once
  check "the layer leaves libc6, which the base holds at its version, to the base" negate has "./usr/lib/$triplet/libc.so.6"
  check "the layer holds zlib1g, which the base holds at an older version" has "./usr/lib/$triplet/libz.so.1.3.1"
  check "the layer holds curl, which the base removed" has ./usr/bin/curl
  check "the layer holds the row's ./bin/ file under ./usr/bin/" eval 'has ./usr/bin/fixture-row && ! has ./bin/fixture-row'
  check "the layer holds no top-level ./bin/ ./lib/ or other legacy directory" no_legacy_dirs
  check "the row's file has the mode modes gives, not its package's setuid one" mode_of -rwxr-xr-x ./usr/bin/fixture-row
  check "the path filters keep a copyright and the directory it is in" \
    eval 'has ./usr/share/doc/fixture-row/copyright && has ./usr/share/doc/fixture-row/ && has ./usr/share/doc/curl/copyright'
  check "the path filters drop a changelog and every man page, and the directory nothing stays in" \
    eval '! has ./usr/share/doc/fixture-row/changelog.Debian.gz && ! has ./usr/share/man/man1/fixture-row.1.gz && ! has ./usr/share/man/man1/curl.1.gz && ! has ./usr/share/man/man1/'

  status=$work/status
  "$bsdtar" -xOf "$db" ./var/lib/dpkg/status > "$status"
  "$bsdtar" -tvf "$db" > "$work/listing"
  check "the status holds every package of the index as installed" all_installed
  check "the status keeps the base's base-files stanza and its libc6 at the base's version" \
    eval 'stanza_count base-files 1 && [ "$(stanza "$status" libc6 | field Version)" = "$libc6_base" ]'
  check "the status holds one stanza a package, sorted by name" one_stanza_each_sorted
  check "the upgraded zlib1g and the reinstalled curl have one stanza each" eval 'stanza_count zlib1g 1 && stanza_count curl 1'
  check "the row's stanza has its Status after Package and its Conffiles before Description" row_fields
  check "the row's postinst keeps its mode" mode_of -rwxr-xr-x ./var/lib/dpkg/info/fixture-row.postinst
  check "the row's conffiles, md5sums and list are 0644" \
    eval 'mode_of -rw-r--r-- ./var/lib/dpkg/info/fixture-row.conffiles && mode_of -rw-r--r-- ./var/lib/dpkg/info/fixture-row.md5sums && mode_of -rw-r--r-- ./var/lib/dpkg/info/fixture-row.list'
  check "the row's control is no info file" negate grep -q 'info/fixture-row\.control$' "$work/listing"
  check "the row's list is /. and each path it ships, as it ships it" list_lines
  check "a Multi-Arch: same package's info files are named for $cpu" grep -q " \./var/lib/dpkg/info/zlib1g:$cpu\.list$" "$work/listing"
  check "the base's libc6 has no info file here" negate grep -q 'info/libc6' "$work/listing"
done

cpu=
compatible_with() {
  [ "$(wc -l < "$compatibility")" = 2 ] && grep -q '^@*platforms//cpu:x86_64$' "$compatibility" &&
    grep -q '^@*platforms//os:linux$' "$compatibility"
}
check "a caller's target_compatible_with holds beside apt_set's own Linux" compatible_with

[ "$failures" = 0 ] || { echo "apt-layers.test.sh: $failures case(s) failed"; exit 1; }
echo "apt-layers.test.sh: every case passed"
