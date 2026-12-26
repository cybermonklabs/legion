#!/usr/bin/env bash
set -euo pipefail

[ "$#" -eq 1 ] || { echo 'usage: build-bazel-remote-evidence.sh <output-directory>' >&2; exit 2; }
repo=$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")/../.." && pwd)
mkdir -p -- "$1"
out=$(cd -- "$1" && pwd)
version=2.6.4-legion.1
upstream=7586516bfab045373eeece55048e441976fc8a27
patch=$repo/.github/patches/bazel-remote-2.6.4-cache-evidence.patch
case "$(uname -s):$(uname -m)" in
  Linux:x86_64) arch=amd64 ;;
  Linux:aarch64) arch=arm64 ;;
  *) echo 'Run on a native Linux amd64 or arm64 release runner.' >&2; exit 2 ;;
esac
[[ $(env GOTOOLCHAIN=local go env GOVERSION) == go1.27.3 ]] || {
  echo 'The Bazel Remote evidence package uses Go 1.27.3.' >&2
  exit 2
}

work=$(mktemp -d -- "$out/.bazel-remote-evidence.XXXXXXXX")
trap 'rm -rf -- "$work"' EXIT
module=github.com/buchgr/bazel-remote/v2@v2.6.4
meta=$(cd "$work" && env GOTOOLCHAIN=local GOWORK=off go mod download -json "$module")
source_dir=$(jq -er --arg module "${module%@*}" '. | select(.Path == $module and .Version == "v2.6.4" and
  .Sum == "h1:i9HVgMEPEyAYvbZuvM8GrAlpq0loFVBJhcURyViES9w=" and
  .GoModSum == "h1:YhO57BWYSD0PxxjV62y25WogroOV5kY3PVhK8jRuG64=") | .Dir' <<<"$meta")
cp -a -- "$source_dir" "$work/src"
chmod -R u+w -- "$work/src"
git -C "$work/src" apply --check "$patch"
git -C "$work/src" apply "$patch"
asset="bazel-remote-$version-linux-$arch"
(
  cd "$work/src"
  env GOTOOLCHAIN=local GOWORK=off GOOS=linux GOARCH="$arch" CGO_ENABLED=0 go build -mod=readonly -trimpath -buildvcs=false \
    -ldflags "-X main.gitCommit=$upstream -X main.gitTags=v$version" -o "$work/$asset" .
  env GOTOOLCHAIN=local GOWORK=off GOOS=linux GOARCH="$arch" CGO_ENABLED=0 "$repo/scripts/go-third-party-notices.sh" "$work/THIRD_PARTY_NOTICES" .
)
cp -- "$work/src/LICENSE" "$work/LICENSE"
if [ -f "$work/src/NOTICE" ]; then cp -- "$work/src/NOTICE" "$work/UPSTREAM_NOTICE"; fi
cp -- "$patch" "$work/bazel-remote-2.6.4-cache-evidence.patch"
printf 'Modified Bazel Remote v2.6.4\nUpstream revision: %s\nRelease: %s\n' "$upstream" "$version" > "$work/NOTICE"
(
  cd "$work"
  sha256sum "$asset" bazel-remote-2.6.4-cache-evidence.patch > SHA256SUMS
  inputs=("$asset" LICENSE NOTICE THIRD_PARTY_NOTICES bazel-remote-2.6.4-cache-evidence.patch SHA256SUMS)
  if [ -f UPSTREAM_NOTICE ]; then inputs+=(UPSTREAM_NOTICE); fi
  tar --sort=name --mtime=@0 --owner=0 --group=0 --numeric-owner -I 'gzip -n' -cf "$asset.tar.gz" "${inputs[@]}"
  sha256sum "$asset.tar.gz" > "$asset.tar.gz.sha256"
  sha256sum "$asset"
)
mv -- "$work/$asset" "$work/$asset.tar.gz" "$work/$asset.tar.gz.sha256" "$out/"
cat -- "$out/$asset.tar.gz.sha256"
