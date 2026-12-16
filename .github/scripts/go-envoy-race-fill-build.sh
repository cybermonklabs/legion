#!/usr/bin/env bash
# ci-caches.yaml's envoy-race fill, step "Build the race test binaries and the sizing program", run
# from packages/envoy: what the host go of ci.yaml's test-arm64 legs builds. The race test binaries
# of the packages the envoy module's forced-order targets name to forced-order.sh (which builds
# them under -tags odatrace against a hooked copy of nats-server, so their odatrace files and every
# package that imports nats-server compile in each run; hooktest's tests are odatrace files alone,
# so it has no test binary here), and of internal/session, which
# session_stale_bound_ten_runs_then_package_test runs under -race; then the connection sizing
# program pg-connection-ceiling.sh runs.
set -e

go test -count=1 -race -run '^$' ./internal/bus/ ./consumernames/ ./cmd/listener/ ./internal/dispatch/legion/ ./internal/topology/ ./internal/session/
go run ./internal/dispatch/store/cmd/connections
