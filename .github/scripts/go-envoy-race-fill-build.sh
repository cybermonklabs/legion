#!/usr/bin/env bash
# ci-caches.yaml's envoy-race fill, step "Build the race test binary and the sizing program", run
# from packages/envoy: what the host go of ci.yaml's test-arm64 legs builds. The race test binary
# of internal/session, which session_stale_bound_ten_runs_then_package_test runs under -race with
# the host go until #9965 (INFRA-6469) makes it a part of session_test's Bazel-built race binary
# and removes this line; then the connection sizing program pg-connection-ceiling.sh runs. The
# forced-order targets read none of it: they run the declared Go SDK, with caches of their own.
set -e

go test -count=1 -race -run '^$' ./internal/session/
go run ./internal/dispatch/store/cmd/connections
