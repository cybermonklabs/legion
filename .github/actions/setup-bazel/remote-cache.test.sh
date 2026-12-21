#!/usr/bin/env bash
# Exercise setup-bazel's remote cache (remote-cache.sh) with owned native fixture processes: the
# decision for every run of this repository, a fork, a job that builds nothing, a missing R2
# setting and settings that name no R2 bucket; the real start of a stand-in that reads its R2
# settings and key as bazel-remote does, and the failures that must leave Bazel unconfigured; the
# drain's wait for the uploads bazel-remote's log shows queued, its bound, its warning and its
# count of the job's remote hits; and the stop of only the process the start owns.
# The file-only test imports the standard library alone, so it builds outside every module
# (GOWORK=off). Under Bazel it keeps a build cache in its own TEST_TMPDIR, since the sandbox mounts
# the job's GOCACHE read-only.
set -euo pipefail
script_dir=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
# shellcheck source=.github/actions/setup-bazel/go-test-report.sh disable=SC1091
source "$script_dir/go-test-report.sh"
if [ -n "${TEST_TMPDIR:-}" ]; then
  export GOCACHE="$TEST_TMPDIR/gocache"
fi
REMOTE_CACHE_SCRIPT="$script_dir/remote-cache.sh" GOWORK=off GOFLAGS="${GOFLAGS:--p=1}" \
  go_test_report go -count=1 "$script_dir/testdata/remote-cache_test.go"
