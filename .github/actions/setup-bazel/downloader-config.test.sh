#!/usr/bin/env bash
# Exercise setup-bazel's downloader config with the repository's pinned Bazel: home-rc.sh writes a
# fixture home's ~/.bazelrc and config, and Bazel fetches a fixture registry's modules through a
# stand-in proxy for mirror.bazel.build and github.com, in a fixture repository's checkout and in a
# detached worktree of its older commit, each case with a repository cache of its own: the mirror
# serving the rules_jvm_external 6.3 archive, its fallback to the GitHub URL, neither serving it,
# other bytes under its name, and other URLs fetched from their own source alone.
# It needs `bazel` on PATH (setup-bazel's bazelisk, which reads the fixture's .bazelversion) and the
# Bazel Central Registry over https for the rest of the module graph.
# The file-only test imports the standard library alone, so it builds outside every module
# (GOWORK=off). Under Bazel it keeps a build cache in its own TEST_TMPDIR, since the sandbox mounts
# the job's GOCACHE read-only.
set -euo pipefail
script_dir=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
if [ -n "${TEST_TMPDIR:-}" ]; then
  export GOCACHE="$TEST_TMPDIR/gocache"
fi
HOME_RC_SCRIPT="$script_dir/home-rc.sh" BAZEL_VERSION_FILE="$script_dir/../../../.bazelversion" \
  GOWORK=off GOFLAGS="${GOFLAGS:--p=1}" \
  go test -count=1 -v -timeout 25m "$script_dir/testdata/downloader-config_test.go"
