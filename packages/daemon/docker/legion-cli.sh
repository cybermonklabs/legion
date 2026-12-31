#!/usr/bin/env bash
set -euo pipefail

[[ $# -eq 2 ]] || { echo 'usage: legion-cli.sh <assets dir> <out dir>' >&2; exit 2; }
assets=$1 out=$2
list=.github/legion-cli.json
fail() { echo "legion-cli: $*" >&2; exit 1; }

mkdir -p "$out"
names=$(jq -r '.binaries | keys[]' "$list")
[[ -n $names ]] || exit 0
cpu=${TARGETARCH:?}
[[ $cpu != amd64 ]] || cpu=x64
package=legion-cli-linux-$cpu
version=${LEGION_CLI_VERSION:-}
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT

if [[ -e $assets/SHA256SUMS ]]; then
  [[ -n $version ]] || fail "$assets holds released assets, so LEGION_CLI_VERSION must name their version"
  tgz=sjawhar-$package-$version.tgz
  expected=$(awk -v file="$tgz" '$2 == file || $2 == "*" file { print $1 }' "$assets/SHA256SUMS")
  [[ $expected =~ ^[0-9a-f]{64}$ ]] || fail "$assets/SHA256SUMS gives no single sha256 for $tgz"
  [[ -f $assets/$tgz ]] || fail "$assets holds no $tgz"
  actual=$(sha256sum < "$assets/$tgz")
  actual=${actual%% *}
  [[ $actual == "$expected" ]] || fail "$tgz has sha256 $actual, and $assets/SHA256SUMS gives $expected"
  tar -xzof "$assets/$tgz" -C "$work"
  source=$work/package
  jq -e --arg name "@sjawhar/$package" --arg version "$version" '.name == $name and .version == $version' \
    "$source/package.json" > /dev/null ||
    fail "$tgz holds $(jq -c '{name, version}' "$source/package.json"), not @sjawhar/$package $version"
else
  [[ -z $version ]] ||
    fail "LEGION_CLI_VERSION is $version, so pass that release's assets as the build context legion-cli-assets: an image builds the Legion CLI from source only unstamped"
  .github/scripts/release-build-legion-cli.sh --version '' --out "$work" --target "linux/$TARGETARCH" --no-notices --no-pack
  source=$work/npm/$package
fi

for name in $names; do
  [[ -f $source/bin/$name && -x $source/bin/$name ]] || fail "$package holds no executable bin/$name"
done
mkdir -p "$out/node_modules/@sjawhar"
cp -a "$source" "$out/node_modules/@sjawhar/$package"
for name in $names; do
  if jq -e --arg name "$name" '.binaries[$name].image == true' "$list" > /dev/null; then
    mkdir -p "$out/bin"
    cp -p "$source/bin/$name" "$out/bin/$name"
  fi
done
