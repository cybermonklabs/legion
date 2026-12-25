#!/usr/bin/env bash
# run-k22-base.sh: K22's one unrecorded base run at main 3f670058 (natslive, no -race, as the tagged target runs).
set -uo pipefail
T=/legion/scratch/tmp/i8446
W=$T/wt-kbase2
log=$T/kinds-runs/w7-k22v2-base.log
sha=$(sha256sum < "$T/kind-w7-k22v2.patch" | cut -c1-64)
echo "== w7-k22v2 sha256 $sha base $(git -C "$W" rev-parse --short=12 HEAD) start $(date -u +%FT%TZ)"
export TESTNATS_SERVER_2_15_4=$T/bin/nats-server-2.15.4 BROKER_TEST_DATABASE_URL=$LEGION_TEST_PG_DSN DISPATCH_TEST_DATABASE_URL=$LEGION_TEST_PG_DSN TESTCONTAINERS_RYUK_DISABLED=true CGO_ENABLED=1 GOGC=20 GOMAXPROCS=2 GOFLAGS=-p=1
unset ENVOY_TEST_BINARIES ENVOY_TEST_GO_OVERLAY
t0=$(date +%s)
(cd "$W/packages/envoy" && printf 'GOFLAGS=%s\nENVOY_TEST_BINARIES=%s\nENVOY_TEST_GO_OVERLAY=%s\n%s\n' "$GOFLAGS" "${ENVOY_TEST_BINARIES-<unset>}" "${ENVOY_TEST_GO_OVERLAY-<unset>}" "$(go version)" && flock "$T/compile.lock" go test -tags natslive -count=1 -v -timeout 5m -run '^TestAnOpenSocketClosesWhenItsPersonIsHeld$' ./cmd/listener) > "$log" 2>&1
echo "w7-k22v2 exit=$? $(( $(date +%s) - t0 ))s end $(date -u +%FT%TZ)"
grep -E 'FORCED|_test.go:[0-9]+:|--- (PASS|FAIL|SKIP)|^(ok|FAIL)[[:space:]]|panic:' "$log" | cut -c1-300
