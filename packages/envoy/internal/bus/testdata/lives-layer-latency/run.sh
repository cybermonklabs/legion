#!/usr/bin/env bash
# run.sh [OUT]: builds internal/bus's tests with the measurement harness and the lives-off switch
# given through `go test -overlay` (nothing in the package changes), then runs each variant of
# README.md's matrix and writes the RESULT lines of each to OUT (default: a new mktemp directory).
# Run from anywhere in the checkout; it pins the runs to CPUS (default 0-31).
set -euo pipefail
here=$(cd "$(dirname "$0")" && pwd)
bus=$(cd "$here/../.." && pwd)
envoy=$(cd "$bus/../.." && pwd)
out=${1:-$(mktemp -d "${TMPDIR:-/tmp}/lives-layer-latency.XXXXXX")}
cpus=${CPUS:-0-31}
work=$(mktemp -d "${TMPDIR:-/tmp}/lives-layer-latency-build.XXXXXX")
trap 'rm -rf "$work"' EXIT
cp "$bus/reconnecting.go" "$work/reconnecting.go"
patch -s "$work/reconnecting.go" "$here/reconnecting.go.patch"
cp "$here/measure_reconnect_test.go" "$work/measure_reconnect_test.go"
cat >"$work/overlay.json" <<EOF
{"Replace": {
  "$bus/reconnecting.go": "$work/reconnecting.go",
  "$bus/measure_reconnect_test.go": "$work/measure_reconnect_test.go"
}}
EOF
(cd "$envoy" && go test -c -overlay "$work/overlay.json" -o "$work/bus.measure.test" ./internal/bus/)
mkdir -p "$out"
: >"$out/results.txt"
run() {
  label=$1
  shift
  (cd "$bus" && env "$@" taskset -c "$cpus" "$work/bus.measure.test" -test.run '^TestMeasureReconnectLatency$' -test.v -test.timeout 20m) >"$out/$label.log" 2>&1 || true
  echo "== $label" >>"$out/results.txt"
  awk '/RESULT/ {sub(/^ +measure_reconnect_test.go:[0-9]+: /, ""); print}' "$out/$label.log" >>"$out/results.txt"
}
for outage in 1s 5s; do
  run "on-prod-$outage" MEASURE_TRIALS=5 MEASURE_OUTAGE=$outage
  run "off-prod-$outage" MEASURE_TRIALS=5 MEASURE_OUTAGE=$outage MEASURE_LIVES_OFF=1
  run "off-2s-$outage" MEASURE_TRIALS=5 MEASURE_OUTAGE=$outage MEASURE_LIVES_OFF=1 MEASURE_DEADLINE=2s
  run "off-1s-$outage" MEASURE_TRIALS=5 MEASURE_OUTAGE=$outage MEASURE_LIVES_OFF=1 MEASURE_DEADLINE=1s
done
for d in 1s 250ms 100ms; do
  run "calm-$d" MEASURE_TRIALS=3 MEASURE_OUTAGE=0 MEASURE_RUN=10s MEASURE_DEADLINE=$d
done
run "calm-prod" MEASURE_TRIALS=3 MEASURE_OUTAGE=0 MEASURE_RUN=10s
echo "results: $out/results.txt"
