#!/usr/bin/env bash
# setup-bazel's install: bazelisk as `bazel` on PATH, with the Bazel that .bazelversion names
# already in bazelisk's cache, so bazelisk downloads nothing; and, with WITH_BAZEL_DIFF=true (the
# action's bazel-diff input), bazel-diff. Each binary is the row of .github/ci-tools.yaml for the
# runner's machine (`bazelisk`, `bazel` and `bazel-diff`, or their `-aarch64` rows on an arm64
# runner), fetched with .github/scripts/ci-tools.sh and held to the row's one digest, from the
# release asset or, where that does not serve the bytes, from the copy in
# ghcr.io/cybermonklabs/legion/ci. Between the two it runs go-env.sh (the export-go-env input),
# and last home-rc.sh, which writes ~/.bazelrc.
#
# Usage (the action's install step): WITH_BAZEL_DIFF=true|false EXPORT_GO_ENV=true|false REPO_CONTENTS=true|name|false bash install.sh
set -euo pipefail
script_dir=$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd)
# shellcheck source=.github/scripts/ci-tools.sh
. "$script_dir/../../scripts/ci-tools.sh"
# The rows by name, one assignment each, so a reader of the manifest finds each row read
# here (.github/scripts/tool-fallback-row-call-sites.sh, which fails a row nothing reads).
machine=$(uname -m)
case "$machine" in
  x86_64)
    bazelisk_row=bazelisk
    bazel_row=bazel
    bazel_diff_row=bazel-diff
    bazel_machine=x86_64
    ;;
  aarch64 | arm64)
    bazelisk_row=bazelisk-aarch64
    bazel_row=bazel-aarch64
    bazel_diff_row=bazel-diff-aarch64
    bazel_machine=arm64
    ;;
  *)
    echo "::error::setup-bazel: .github/ci-tools.yaml holds no bazelisk or bazel row for a $machine runner" >&2
    exit 1
    ;;
esac
# The Bazel this job runs is the one .bazelversion names, read where bazelisk reads it:
# the checkout's root. The row must be that version, or bazelisk would pass the binary
# below over and download the pinned one with no digest held to it
# (.github/scripts/check-ci-tools.sh refuses that tree too).
version=$(ci_tools_field "$bazel_row" version)
pinned=$(tr -d '[:space:]' < "$GITHUB_WORKSPACE/.bazelversion")
if [ "$pinned" != "$version" ]; then
  echo "::error::setup-bazel: .bazelversion pins $pinned and the $bazel_row row of .github/ci-tools.yaml is $version; move the two together" >&2
  exit 1
fi
bin="$RUNNER_TEMP/bazel-bin"
mkdir -p "$bin"
ci_tools_fetch "$bazelisk_row" "$bin/bazel"
chmod +x "$bin/bazel"
# bazelisk's own cache, laid out as bazelisk v1.31.0 reads it (core/core.go,
# downloadBazelIfNecessary): downloads/metadata/bazelbuild/bazel-<version>-linux-<machine>
# holds the sha256 of that release, and downloads/sha256/<sha256>/bin/bazel is the binary.
# bazelisk finds both and runs the binary, so no Bazel byte comes from anywhere but the row.
digest=$(ci_tools_digest "$bazel_row")
home="$RUNNER_TEMP/bazelisk"
mkdir -p "$home/downloads/sha256/$digest/bin" "$home/downloads/metadata/bazelbuild"
ci_tools_fetch "$bazel_row" "$home/downloads/sha256/$digest/bin/bazel"
chmod +x "$home/downloads/sha256/$digest/bin/bazel"
printf '%s' "$digest" > "$home/downloads/metadata/bazelbuild/bazel-$version-linux-$bazel_machine"
# BAZELISK_VERIFY_SHA256 holds a download bazelisk would make after all, for a version
# this cache does not hold, to the row's digest, so that download fails rather than runs.
{
  echo "BAZELISK_HOME=$home"
  echo "BAZELISK_VERIFY_SHA256=$digest"
} >> "$GITHUB_ENV"
bash "$script_dir/go-env.sh"
if [ "$WITH_BAZEL_DIFF" = true ]; then
  ci_tools_fetch "$bazel_diff_row" "$bin/bazel-diff"
  chmod +x "$bin/bazel-diff"
fi
echo "$bin" >> "$GITHUB_PATH"
# ~/.bazelrc: the repository cache and the downloader config every Bazel command of this
# job reads, bazel-diff's in the detached base worktree among them.
# why: .github/ci-notes/ci-caches.md#the-downloader-config
downloader_config=$(bash "$script_dir/home-rc.sh")
echo "setup-bazel: bazelisk $(ci_tools_field "$bazelisk_row" version) as bazel, Bazel $version from its row, repository cache under /tmp/legion-bazel, downloader config $downloader_config"
