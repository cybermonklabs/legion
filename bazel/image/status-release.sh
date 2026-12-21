#!/usr/bin/env bash
# The workspace status of an image release build (bazel build --stamp
# --workspace_status_command=bazel/image/status-release.sh): STABLE_LEGION_COMMIT, the commit the
# checkout holds, which a release links into its binaries and writes as its image's revision label.
# It reads the checkout alone, no variable of the environment, so every release runs it as it is; a
# release with keys of its own runs a status command of its own that runs this one first. A value
# that is not 40 hex digits is refused, so no release stamps a placeholder or another hash's name,
# and Bazel fails the build. bazel/image/status-release.test.sh tests it.
set -euo pipefail

cd "$(dirname "${BASH_SOURCE[0]}")/../.."
# The assignment stands alone so that set -e ends this script when git fails.
commit=$(git rev-parse HEAD)
if [[ ! $commit =~ ^[0-9a-f]{40}$ ]]; then
  echo "status-release.sh: git rev-parse HEAD gave '$commit', and STABLE_LEGION_COMMIT is a commit of 40 hex digits" >&2
  exit 1
fi
printf 'STABLE_LEGION_COMMIT %s\n' "$commit"
