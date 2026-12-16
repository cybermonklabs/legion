#!/usr/bin/env bash
# Exercise setup-bazel's remote cache (remote-cache.sh) with owned native fixture processes: the
# decision for every run of this repository, a fork, a job that builds nothing and a missing name;
# the sign-in's outcome; the real start of a stand-in that reads its S3 settings and credentials as
# bazel-remote does, and the failures that must leave Bazel unconfigured; the drain's wait for the
# uploads bazel-remote's log shows queued, its bound, its warning and its count of the job's remote
# hits; and the stop of only the process the start owns.
# The file-only test imports the standard library alone, so it builds outside every module
# (GOWORK=off). Under Bazel it keeps a build cache in its own TEST_TMPDIR, which no other test
# writes, rather than the job's GOCACHE.
set -euo pipefail
script_dir=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
if [ -n "${TEST_TMPDIR:-}" ]; then
  export GOCACHE="$TEST_TMPDIR/gocache"
fi
REMOTE_CACHE_SCRIPT="$script_dir/remote-cache.sh" GOWORK=off GOFLAGS="${GOFLAGS:--p=1}" \
  go test -count=1 -v "$script_dir/testdata/remote-cache_test.go"
