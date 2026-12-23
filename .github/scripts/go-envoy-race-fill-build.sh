#!/usr/bin/env bash
# ci-caches.yaml's envoy-race fill, step "Build the race test binaries", run from packages/envoy:
# what the host go of ci.yaml's test-arm64 legs builds under -race. Its readers are
# forced_order_test and forced_order_v2_10_29_test, which run forced-order.sh on hooktest,
# hooktest/skiponly and consumernames. forced-order.sh builds them under -tags odatrace,testhooks
# against a hooked copy of nats-server, so their odatrace files and every package that imports
# nats-server compile in each run. hooktest's and skiponly's tests are odatrace files alone, so they
# have no test binary here, and consumernames' race test binary, built with testhooks, the tag
# every go test of the module passes, compiles what the readers share with the checkout
# (.github/ci-notes/ci-caches.md#the-go-envoy-race-family).
set -e

go test -count=1 -race -tags testhooks -run '^$' ./consumernames/
