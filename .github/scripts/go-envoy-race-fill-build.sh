#!/usr/bin/env bash
# ci-caches.yaml's envoy-race fill, step "Build the race test binaries", run from packages/envoy:
# what the host go of ci.yaml's test-arm64 legs builds under -race. Its reader is
# forced_order_v2_10_29_test, which runs forced-order.sh on hooktest and consumernames with the
# host go; forced_order_test runs it on the declared go, with a Go cache of its own. forced-order.sh
# builds them under -tags odatrace against a hooked copy of nats-server, so their odatrace files
# and every package that imports nats-server compile in each run. hooktest's tests are odatrace
# files alone, so it has no test binary here, and consumernames' race test binary compiles what the
# reader shares with the checkout (.github/ci-notes/ci-caches.md#the-go-envoy-race-family). It
# builds with -trimpath, as forced-order.sh does, since the flag is part of every compile's key
# (cmd/go/internal/work/exec.go, buildActionID).
set -e

go test -count=1 -race -trimpath -run '^$' ./consumernames/
