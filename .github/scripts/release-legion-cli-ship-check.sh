#!/usr/bin/env bash
set -euo pipefail

fail() { printf 'release-legion-cli-ship-check.sh: %s\n' "$*" >&2; exit 1; }
[[ $# -eq 2 && -n $2 ]] || fail 'usage: release-legion-cli-ship-check.sh <assets dir> <version>'
assets=$1
version=$2
list=.github/legion-cli.json

case $(uname -s) in
  Linux) os=linux ;;
  Darwin) os=darwin ;;
  *) fail "unsupported operating system: $(uname -s)" ;;
esac
case $(uname -m) in
  x86_64) arch=amd64; cpu=x64 ;;
  aarch64|arm64) arch=arm64; cpu=arm64 ;;
  *) fail "unsupported CPU: $(uname -m)" ;;
esac
target=$os/$arch
jq -e --arg target "$target" '.targets | has($target)' "$list" >/dev/null || fail "$list does not list target $target"
names=$(jq -er '.binaries | keys | join("\n")' "$list")
[[ -n $names ]] || fail "$list lists no binaries"

github_archive=legion-cli-$os-$arch.tar.gz
npm_archive=sjawhar-legion-cli-$os-$cpu-$version.tgz
for name in "$github_archive" "$npm_archive" SHA256SUMS; do
  [[ -f $assets/$name ]] || fail "missing $assets/$name"
done

work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT
checksum=(sha256sum)
if ! command -v sha256sum >/dev/null; then
  checksum=(shasum -a 256)
fi
(
  cd "$assets"
  shopt -s dotglob nullglob
  files=()
  for name in *; do
    [[ $name != SHA256SUMS ]] || continue
    [[ -f $name ]] || fail "expected an asset file, found $name"
    files+=("$name")
  done
  "${checksum[@]}" -- "${files[@]}" | LC_ALL=C sort > "$work/actual-sums"
  LC_ALL=C sort SHA256SUMS > "$work/expected-sums"
  cmp -s "$work/actual-sums" "$work/expected-sums" || fail "$assets/SHA256SUMS does not match the asset files"
)
echo "Verified SHA256SUMS in $assets"

mkdir "$work/github" "$work/npm"
tar -xpzf "$assets/$github_archive" -C "$work/github"
tar -xpzf "$assets/$npm_archive" -C "$work/npm"
jq -e --arg name "@sjawhar/legion-cli-$os-$cpu" --arg version "$version" --arg os "$os" --arg cpu "$cpu" '
  .name == $name and .version == $version and .os == [$os] and .cpu == [$cpu]
' "$work/npm/package/package.json" >/dev/null || fail "unexpected package.json in $npm_archive for $target $version"

while IFS= read -r name; do
  github_binary="$work/github/legion-cli/bin/$name"
  npm_binary="$work/npm/package/bin/$name"
  for binary in "$github_binary" "$npm_binary"; do
    [[ -f $binary && ! -L $binary && -x $binary ]] || fail "expected an executable file at ${binary#"$work/"}"
  done
  cmp -s "$github_binary" "$npm_binary" || fail "$name copies differ for $target"
  printf '%s %s\n' "$name" "$version" > "$work/expected-version"
  for binary in "$github_binary" "$npm_binary"; do
    label=${binary#"$work/"}
    "$binary" --version > "$work/actual-version" || fail "$label --version failed"
    cmp -s "$work/actual-version" "$work/expected-version" || fail "$label version output should be '$name $version'"
    "$binary" --help >/dev/null || fail "$label --help failed"
  done
  echo "Verified $name $version in both $target archives"
done <<< "$names"
