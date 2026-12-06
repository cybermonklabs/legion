#!/usr/bin/env bash
# Exercise the reader with owned native fixture processes and a real recorder startup.
set -euo pipefail
script_dir=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
root=$(cd "$script_dir/../../.." && pwd)
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT
if [ -z "${BAZEL_S3PROXY_BIN:-}" ]; then
  GOFLAGS="${GOFLAGS:--p=1}" go -C "$root/tools" build -o "$work/bazel-s3proxy" ./bazelci/cmd/bazel-s3proxy
  export BAZEL_S3PROXY_BIN="$work/bazel-s3proxy"
fi
case "$BAZEL_S3PROXY_BIN" in
  /*) ;;
  *) export BAZEL_S3PROXY_BIN="$root/$BAZEL_S3PROXY_BIN" ;;
esac
REMOTE_CACHE_SCRIPT="$script_dir/remote-cache.sh" GOFLAGS="${GOFLAGS:--p=1}" \
  go test -count=1 -v "$script_dir/testdata/remote-cache_test.go"
