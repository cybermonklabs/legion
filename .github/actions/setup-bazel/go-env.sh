#!/usr/bin/env bash
# setup-bazel's export-go-env: with EXPORT_GO_ENV=true (the action's export-go-env input), exports
# GOCACHE, GOMODCACHE and GOROOT from the host `go env` into $GITHUB_ENV, for the Bazel
# no-sandbox tests that invoke the host go command (bazel/rc/ci-test-env.bazelrc passes the three
# to the tests). sandbox.sh makes the two caches writable under linux-sandbox.
#
# Usage (install.sh runs it, before bazel-diff's fetch): EXPORT_GO_ENV=true|false bash go-env.sh
set -euo pipefail
if [ "$EXPORT_GO_ENV" = true ]; then
  {
    echo "GOCACHE=$(go env GOCACHE)"
    echo "GOMODCACHE=$(go env GOMODCACHE)"
    echo "GOROOT=$(go env GOROOT)"
  } >> "$GITHUB_ENV"
fi
