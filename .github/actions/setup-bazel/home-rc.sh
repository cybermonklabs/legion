#!/usr/bin/env bash
# Writes the ~/.bazelrc of setup-bazel's job, which every Bazel command of the job reads, and the
# downloader config it names, then prints that config's path. The action runs it once Bazel is
# installed; downloader-config.test.sh runs it into a fixture home and drives the pinned Bazel with
# what it wrote.
#
# Usage: HOME=<home> RUNNER_TEMP=<absolute directory> bash home-rc.sh
set -euo pipefail

if [ "$#" -ne 0 ]; then
  echo "home-rc: expected no arguments; set HOME and RUNNER_TEMP" >&2
  exit 1
fi

config="${RUNNER_TEMP:?RUNNER_TEMP must name the temporary directory of the job}/bazel-downloader.cfg"
# Bazel resolves a relative --downloader_config against each command's workspace, and
# .github/scripts/ci-targets/impacted.sh hashes the base commit in a worktree of its own.
case "$config" in
  /*) ;;
  *)
    echo "home-rc: RUNNER_TEMP must be an absolute path, not $RUNNER_TEMP" >&2
    exit 1
    ;;
esac

# Bazel tries mirror.bazel.build before the original URL for rules_jvm_external 6.3 and Zig
# 0.15.2. Each dependency pins the bytes from either URL. A replacement names no scheme, so Bazel
# gives it the original URL's scheme (UrlRewriter.prefixWithProtocol, Bazel 8.9.0): HTTPS in CI
# and HTTP for the proxy in downloader-config.test.sh.
# why: .github/ci-notes/ci-caches.md#the-downloader-config
cat > "$config" << 'CFG'
rewrite (github\.com/bazelbuild/rules_jvm_external/releases/download/6\.3/rules_jvm_external-6\.3\.tar\.gz) mirror.bazel.build/$1
rewrite (github\.com/bazelbuild/rules_jvm_external/releases/download/6\.3/rules_jvm_external-6\.3\.tar\.gz) $1
rewrite (ziglang\.org/download/0\.15\.2/zig-[^/]+-0\.15\.2\.tar\.xz) mirror.bazel.build/$1
rewrite (ziglang\.org/download/0\.15\.2/zig-[^/]+-0\.15\.2\.tar\.xz) $1
CFG

# `common` applies an option to each command that takes it (Bazel 8), so a query uses both as a
# build does, with or without --config=ci. The repository cache is under /tmp, not $RUNNER_TEMP:
# the runner gives a container job's steps $RUNNER_TEMP as /__w/_temp, and the action's restore
# hashes the cache's path into the entry's version, so a path under it would miss in a container
# every entry a bare fill saved (.github/ci-notes/ci-caches.md#why-the-caches-are-at-tmplegion-bazel).
# Cache lookups can wait in parallel; keep the default local CPU and RAM scheduling budgets.
# why: .github/ci-notes/ci-caches.md#how-many-actions-bazel-runs-at-once
{
  echo "common --repository_cache=/tmp/legion-bazel/repository-cache"
  echo "common --downloader_config=$config"
  echo "common --jobs=64"
} > "$HOME/.bazelrc"
echo "$config"
