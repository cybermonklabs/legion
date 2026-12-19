#!/usr/bin/env bash
# setup-bazel's start of the remote cache: fetches the bazel-remote row of .github/ci-tools.yaml
# for the runner's machine (`bazel-remote`, or `bazel-remote-aarch64` on an arm64 runner), held to
# the row's digest, starts it with remote-cache.sh start, and writes use=true to $GITHUB_OUTPUT
# once it runs. remote-cache.sh's header says what the cache does and which step receives which
# input.
#
# Usage (the action's start step, which passes remote-cache.sh start its environment):
#   bash start-bazel-remote.sh
set -euo pipefail
script_dir=$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd)
# shellcheck source=.github/scripts/ci-tools.sh
. "$script_dir/../../scripts/ci-tools.sh"
machine=$(uname -m)
case "$machine" in
  x86_64) bazel_remote_row=bazel-remote ;;
  aarch64 | arm64) bazel_remote_row=bazel-remote-aarch64 ;;
  *)
    echo "::error::setup-bazel: .github/ci-tools.yaml holds no bazel-remote row for a $machine runner" >&2
    exit 1
    ;;
esac
# Not under $RUNNER_TEMP/bazel-remote, the directory bazel-remote keeps its entries in.
binary="$RUNNER_TEMP/bazel-remote-bin/bazel-remote"
mkdir -p "${binary%/*}"
ci_tools_fetch "$bazel_remote_row" "$binary"
chmod +x "$binary"
bash "$script_dir/remote-cache.sh" start "$binary" "$(ci_tools_field "$bazel_remote_row" version)"
echo "use=true" >> "$GITHUB_OUTPUT"
