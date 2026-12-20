#!/usr/bin/env bash
# Puts official Bun 1.4.5 (BUN-REL) for this host into <dir>, checked, and prints the path of its binary; or prints
# the pin of BUN-REL's zip for this host.
#
#   bun-rel.sh <dir>
#   bun-rel.sh --pin    print "<zip name> <URL> <SHA-256>"
#
# The zip is checked against the SHA-256 that the release's SHASUMS256.txt gives (pinned here) before it is unpacked,
# and `Bun.revision` against the release's commit after. A zip already in <dir> with the pinned SHA-256 is reused.
set -euo pipefail

readonly version=1.4.5
readonly commit=a7733435cf40429e3b35c36072769df2052b80f1

die() {
  echo "bun-rel.sh: $*" >&2
  exit 1
}

sha256() {
  if command -v sha256sum >/dev/null; then sha256sum "$1"; else shasum -a 256 "$1"; fi | cut -d' ' -f1
}

[ $# -eq 1 ] || die "usage: bun-rel.sh <dir> | --pin"
dir=$1

case "$(uname -s)-$(uname -m)" in
  Linux-x86_64)
    triplet="bun-linux-x64"
    pinned=94559b3b528995a49452f9f2404cec74f2efd7d06e0a000a8cd214b02c3666eb
    ;;
  Darwin-arm64)
    triplet="bun-darwin-aarch64"
    pinned=b5d6bc2e13caf14e57c89661e89efd073ff16165b41bfe43882616410609cd10
    ;;
  *) die "BUN-REL has no zip pinned here for $(uname -s) $(uname -m)" ;;
esac
url="https://github.com/oven-sh/bun/releases/download/bun-v$version/$triplet.zip"
if [ "$dir" = --pin ]; then
  echo "$triplet.zip $url $pinned"
  exit 0
fi

zip="$dir/$triplet.zip"
mkdir -p "$dir"
if [ ! -f "$zip" ] || [ "$(sha256 "$zip")" != "$pinned" ]; then
  curl -fsSL --retry 5 --retry-all-errors -o "$zip" "$url"
fi
actual=$(sha256 "$zip")
[ "$actual" = "$pinned" ] || die "$zip has sha256 $actual, BUN-REL's is $pinned"

rm -rf "${dir:?}/$triplet"
unzip -q -o "$zip" -d "$dir"
bun="$dir/$triplet/bun"
chmod +x "$bun"
revision=$("$bun" --print Bun.revision)
[ "$revision" = "$commit" ] || die "$bun reports revision $revision, BUN-REL's is $commit"
echo "bun-rel.sh: $bun is $("$bun" --revision), $triplet.zip sha256 $actual" >&2
echo "$bun"
