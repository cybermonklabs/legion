#!/usr/bin/env bash
# Run bazel/ci_tools.bzl's repository rules in a Bazel of their own: the repository's pinned Bazel
# fetches ci_tools_archive's and pinned_release_archive's repositories in a fixture workspace whose
# .github/ci-tools.yaml names a loopback server, each case with an output base and a repository
# cache of its own but where a case reads the cache an earlier case left: the member a row's digest
# is not of, with that digest already cached and with the archive cached and every source refusing;
# the row's second source never asked for a member; the refusals of a row with no primary_digest and
# of a member the archive lacks; a row that takes its version from a file; and the archive an
# entry's pin names, fetched and refused for a digest of another shape.
# It needs `bazel` on PATH, the release .bazelversion pins (the declared bazel tool of
# //bazel:ci_tools_archive_test), and no network beyond its own loopback: the fixture's registry
# holds a stub of each module the pinned Bazel's built-in modules depend on, so no case reads the
# Bazel Central Registry.
# The file-only test imports the standard library alone, so it builds outside every module
# (GOWORK=off). Its go test bound is under the target's deadline (deadline = 300 in this
# directory's BUILD.bazel), so a stalled case is named by go's timeout rather than lost with it.
set -euo pipefail

script_dir=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
CI_TOOLS_BZL="$script_dir/ci_tools.bzl" BAZEL_VERSION_FILE="$script_dir/../.bazelversion" \
  GOWORK=off GOFLAGS="${GOFLAGS:--p=1}" \
  go test -count=1 -v -timeout 4m "$script_dir/testdata/ci-tools-archive_test.go"
