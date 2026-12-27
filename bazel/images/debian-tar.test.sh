#!/usr/bin/env bash
set -euo pipefail

tar=$1
normalize=${2:-bazel/images/debian-tar.sh}
work=$(mktemp -d "${TEST_TMPDIR:-${TMPDIR:-/tmp}}/debian-tar.XXXXXXXX")
trap 'rm -rf "$work"' EXIT
mkdir -p "$work/fixture/usr/bin"
printf 'package payload\n' > "$work/fixture/usr/bin/probe"
ln -s probe "$work/fixture/usr/bin/probe-link"

for format in zst xz gz; do
  case "$format" in
    zst) compress=--zstd ;;
    xz) compress=-J ;;
    gz) compress=-z ;;
  esac
  input="$work/data.tar.$format"
  output="$work/$format.tar"
  "$tar" "$compress" -cf "$input" -C "$work/fixture" usr
  bash "$normalize" "$tar" "$input" "$output"
  # A transparent reader would also accept a renamed compressed archive. Check
  # the uncompressed tar header as well, as required by pkg_tar's consumers.
  [[ $(dd if="$output" bs=1 skip=257 count=5 2>/dev/null) == ustar ]] || {
    echo "normalization left $format compressed instead of producing a tar" >&2
    exit 1
  }
  [[ $("$tar" -xOf "$output" usr/bin/probe) == 'package payload' ]]
  mkdir "$work/$format"
  "$tar" -xf "$output" -C "$work/$format"
  [[ $(readlink "$work/$format/usr/bin/probe-link") == probe ]]
  printf 'PASS %s: uncompressed tar, payload and symlink preserved\n' "$format"
done

"$tar" --zstd -cf "$work/empty.tar.zst" -T /dev/null
if bash "$normalize" "$tar" "$work/empty.tar.zst" "$work/empty.tar" > "$work/empty.log" 2>&1; then
  echo 'empty package member was accepted' >&2
  exit 1
fi
[[ ! -e "$work/empty.tar" ]]
printf 'PASS empty input rejected\n'
printf 'not a package archive\n' > "$work/corrupt.tar.zst"
if bash "$normalize" "$tar" "$work/corrupt.tar.zst" "$work/corrupt.tar" > "$work/corrupt.log" 2>&1; then
  echo 'corrupt package member was accepted' >&2
  exit 1
fi
[[ ! -e "$work/corrupt.tar" ]]
printf 'PASS corrupt input rejected\n'
