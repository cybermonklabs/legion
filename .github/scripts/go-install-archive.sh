#!/usr/bin/env bash
set -euo pipefail

echo "GOTOOLCHAIN=local" >>"${GITHUB_ENV:?GITHUB_ENV must name the env file of the runner}"
gomod=${1:?usage: go-install-archive.sh <go.mod>}
version=$(sed -n 's/^toolchain go\([0-9][0-9.a-z]*\)$/\1/p' "$gomod")
[ -n "$version" ] || version=$(sed -n 's/^go \([0-9][0-9.a-z]*\)$/\1/p' "$gomod")
if [ -z "$version" ]; then
  echo "::error file=$gomod::names no Go version in a toolchain or go line" >&2
  exit 1
fi
case $(uname -m) in
  x86_64) arch=amd64 ;;
  aarch64 | arm64) arch=arm64 ;;
  *) echo "::error::no Go archive for machine $(uname -m)" >&2; exit 1 ;;
esac
file=go$version.linux-$arch.tar.gz
temp=${RUNNER_TEMP:?RUNNER_TEMP must name the temporary directory of the runner}
dest=$temp/go$version
fetch() { curl -fsSL --retry 3 --connect-timeout 10 --max-time "$3" --retry-max-time "$4" -o "$2" "$1"; }

fetch "https://go.dev/dl/?mode=json&include=all" "$temp/go-releases.json" 15 30
want=$(jq -r --arg f "$file" 'first(.[].files[] | select(.filename == $f) | .sha256) // ""' "$temp/go-releases.json")
if ! [[ $want =~ ^[0-9a-f]{64}$ ]]; then
  echo "::error::go.dev lists no sha256 for $file" >&2
  exit 1
fi
fetch "https://go.dev/dl/$file" "$temp/$file" 45 60
got=$(sha256sum "$temp/$file" | cut -d' ' -f1)
if [ "$got" != "$want" ]; then
  echo "::error::$file downloaded with sha256 $got, and go.dev lists $want" >&2
  exit 1
fi
rm -rf "$dest"
mkdir -p "$dest"
tar -xzf "$temp/$file" -C "$dest"
rm -f "$temp/$file" "$temp/go-releases.json"
"$dest/go/bin/go" version
echo "$dest/go/bin" >>"${GITHUB_PATH:?GITHUB_PATH must name the path file of the runner}"
