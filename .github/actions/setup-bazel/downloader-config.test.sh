#!/usr/bin/env bash
# Exercise setup-bazel's downloader config with the repository's pinned Bazel: home-rc.sh writes a
# fixture home's ~/.bazelrc and config, and Bazel fetches a fixture registry's modules through a
# stand-in proxy for mirror.bazel.build and github.com, in a fixture repository's checkout and in a
# detached worktree of its older commit, each case with a repository cache of its own: the mirror
# serving the rules_jvm_external 6.3 archive, its fallback to the GitHub URL, neither serving it,
# other bytes under its name, and other URLs fetched from their own source alone.
# The Bazel target supplies the pinned bazelisk, Bazel and Go and a pinned local registry. bazelisk
# runs as `bazel`, as setup-bazel installs it, and finds the pinned Bazel in a cache laid out as
# setup-bazel lays it out, so it chooses each workspace's Bazel from .bazelversion and downloads
# nothing.
# The file-only test imports the standard library alone, so it builds outside every module
# (GOWORK=off). Its go test bound is under the target's deadline (deadline = 900 in this
# directory's BUILD.bazel), so a stalled case is named by go's timeout rather than lost with it.
set -euo pipefail

# The fixture repository's git commands act on the repository in their own directory alone: every
# git variable the environment sets goes first, since an inherited GIT_DIR names another repository
# whatever the directory, and git reads no configuration file of the machine or of the user.
while read -r name; do
  unset "$name"
done < <(compgen -e GIT_)
export GIT_CONFIG_GLOBAL=/dev/null GIT_CONFIG_NOSYSTEM=1

script_dir=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
# shellcheck source=.github/actions/setup-bazel/go-test-report.sh disable=SC1091
source "$script_dir/go-test-report.sh"
version_file="$script_dir/../../../.bazelversion"
bazel_real="${TEST_SRCDIR:?}/${DOWNLOADER_BAZEL:?}"

# bazelisk's cache as setup-bazel's install step writes it (action.yml): the metadata entry of the
# pinned release holds its sha256, and downloads/sha256/<sha256>/bin/bazel is the binary.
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
  go_test_report "${TEST_SRCDIR:?}/${DOWNLOADER_GO:?}" -count=1 -timeout 10m "$script_dir/testdata/downloader-config_test.go"
