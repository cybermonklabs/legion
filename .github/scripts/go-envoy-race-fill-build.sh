#!/usr/bin/env bash
# ci-caches.yaml's envoy-race fill, step "Build the sizing program", run from packages/envoy: what
# the host go of ci.yaml's test-arm64 legs builds, the connection sizing program
# pg-connection-ceiling.sh runs. The family's race builds had two readers, the forced-order targets
# and session_stale_bound_ten_runs_then_package_test: the first run the declared Go SDK with caches
# of their own, and the second is a part of session_test's Bazel-built race binary.
set -e
go run ./internal/dispatch/store/cmd/connections
