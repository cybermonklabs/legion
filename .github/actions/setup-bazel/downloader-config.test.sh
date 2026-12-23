#!/usr/bin/env bash
set -euo pipefail

while read -r name; do
  unset "$name"
done < <(compgen -e GIT_)
export GIT_CONFIG_GLOBAL=/dev/null GIT_CONFIG_NOSYSTEM=1

script_dir=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
version_file="$script_dir/../../../.bazelversion"
bazel_real="${TEST_SRCDIR:?}/${DOWNLOADER_BAZEL:?}"

read -r version < "$version_file"
read -r digest _ < <(sha256sum "$bazel_real")
[[ $digest =~ ^[0-9a-f]{64}$ ]] || { echo "downloader-config.test.sh: no sha256 of $bazel_real" >&2; exit 1; }
case $(uname -m) in
  x86_64) machine=x86_64 ;;
  aarch64 | arm64) machine=arm64 ;;
  *) echo "downloader-config.test.sh: no Bazel release for $(uname -m)" >&2; exit 1 ;;
esac
bazelisk_home="${TEST_TMPDIR:?}/bazelisk"
mkdir -p "$bazelisk_home/downloads/sha256/$digest/bin" "$bazelisk_home/downloads/metadata/bazelbuild"
ln -s "$bazel_real" "$bazelisk_home/downloads/sha256/$digest/bin/bazel"
printf '%s' "$digest" > "$bazelisk_home/downloads/metadata/bazelbuild/bazel-$version-linux-$machine"

HOME_RC_SCRIPT="$script_dir/home-rc.sh" BAZEL_VERSION_FILE="$version_file" \
  BAZEL_BIN="${TEST_SRCDIR:?}/${DOWNLOADER_BAZELISK:?}" \
  BAZELISK_HOME="$bazelisk_home" BAZELISK_VERIFY_SHA256="$digest" \
  DOWNLOADER_REGISTRY_ROOT="${TEST_SRCDIR:?}/${DOWNLOADER_REGISTRY_ANCHOR%/*}" \
  GOWORK=off GOENV=off GOTOOLCHAIN=local GOPROXY=off GOSUMDB=off CGO_ENABLED=0 \
  GOROOT= GOOS= GOARCH= GOEXPERIMENT= \
  GOMODCACHE="${TEST_TMPDIR:?}/go-mod" GOCACHE="${TEST_TMPDIR:?}/go-cache" \
  GOPATH="${TEST_TMPDIR:?}/go-path" GOFLAGS=-p=1 \
  "${TEST_SRCDIR:?}/${DOWNLOADER_GO:?}" test -count=1 -v -timeout 10m "$script_dir/testdata/downloader-config_test.go"
