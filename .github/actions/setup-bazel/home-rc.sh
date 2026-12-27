#!/usr/bin/env bash
# Write the Bazel startup configuration shared by the head checkout and the comparison worktree.
#
# Usage: HOME=<home> RUNNER_TEMP=<absolute directory> bash .github/actions/setup-bazel/home-rc.sh
set -euo pipefail

config="${RUNNER_TEMP:?RUNNER_TEMP must name the temporary directory of the job}/bazel-downloader.cfg"
# A relative downloader config would resolve separately in each worktree.
case "$config" in
  /*) ;;
  *)
    echo "home-rc: RUNNER_TEMP must be an absolute path, not $RUNNER_TEMP" >&2
    exit 1
    ;;
esac

cp -- "$(dirname -- "${BASH_SOURCE[0]}")/downloader.cfg" "$config"

# Use the same repository cache and downloader configuration in both worktrees.
{
  # Historical base worktrees define only build:ci and test:ci. Bazel-diff runs queries there.
  echo "common:ci --color=no"
  if [[ ${TESTED_SHA:-} =~ ^[0-9a-f]{40}$ ]]; then
    # A workspace's 1 GiB development cap cannot hold the full CI graph. The home rc loads
    # after the workspace rc, so the head and the historical base get the hosted heap budget.
    # A build of the whole repository holds 4.3 GB of heap. More than 5 GiB leaves a 16 GB runner no
    # room for the largest compiles, up to 7.2 GB. The budget for local steps does not help there:
    # Bazel admits any step that runs alone, whatever its own server takes.
    echo "startup --host_jvm_args=-Xmx5g"
    # The historical base must use the same Go module source policy as the head.
    echo 'common:ci --repo_env=GOPROXY=https://proxy.golang.org|direct'
    printf 'common --build_metadata=COMMIT_SHA=%s\n' "$TESTED_SHA"
    echo "common --build_metadata=REPO_URL=https://github.com/cybermonklabs/legion"
  fi
  echo "common --repository_cache=/tmp/legion-bazel/repository-cache"
  echo "common --repo_contents_cache=/tmp/legion-bazel/repository-cache/contents"
  echo "common --downloader_config=$config"
  echo "common --jobs=64"
} > "$HOME/.bazelrc"
echo "$config"
