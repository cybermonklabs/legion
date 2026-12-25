#!/usr/bin/env bash
# run-584-base.sh <kit>...: one unrecorded base run per 584 forcing at 00940de7, one at a time.
set -uo pipefail
T=/legion/scratch/tmp/i8446
W=$T/wt-b584
L=$T/k584-runs
mkdir -p "$L"
export CGO_ENABLED=1 GOGC=20 GOMAXPROCS=2 GOFLAGS=-p=1
for kit in "$@"; do
  git -C "$W" checkout -q -- packages/envoy && git -C "$W" clean -fdq packages/envoy
  git -C "$W" apply "$T/f584-$kit.patch" || { echo "$kit: does not apply"; continue; }
  sha=$(sha256sum < "$T/f584-$kit.patch" | cut -c1-64)
  log=$L/$kit-base.log
  t0=$(date +%s)
  echo "== $kit sha256 $sha base $(git -C "$W" rev-parse --short=12 HEAD) start $(date -u +%FT%TZ)"
  (cd "$W/packages/envoy" && flock "$T/compile.lock" go test -race -count=1 -v -timeout 3m \
    -run '^TestARelaySocketWhoseClientReadsNothingClosesWithinTheGrace$' ./cmd/listener) > "$log" 2>&1
  echo "$kit exit=$? $(( $(date +%s) - t0 ))s end $(date -u +%FT%TZ)"
  grep -E 'FORCED 584|relay_socket_test.go:[0-9]+:|--- (PASS|FAIL)|^(ok|FAIL)[[:space:]]|WARNING: DATA RACE|panic:' "$log" | cut -c1-300
done
git -C "$W" checkout -q -- packages/envoy && git -C "$W" clean -fdq packages/envoy
