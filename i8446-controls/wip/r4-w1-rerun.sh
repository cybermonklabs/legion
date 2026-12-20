#!/usr/bin/env bash
# W1's table at the working copy under -race, then each of the three plants rebuilt on it.
set -u
T=/legion/scratch/tmp/i8446
E=/legion/workspaces/cybermonklabs/legion/infra-8446/packages/envoy
P=$T/r4/plants/w1
O=$T/r4/w1-rerun
mkdir -p "$O"
S=$O/summary.txt
: > "$S"
TABLE=TestEverySendRefusesAMessagePastTheMaxPayloadBeforeItWaitsOrReadsItsContext
export CGO_ENABLED=1 GOGC=20 GOMAXPROCS=2
run() { # <label> <overlay or ->
	local label=$1 ov=$2 bin=$O/$1.test s
	s=$(date +%s)
	if [ "$ov" = - ]; then
		(cd "$E" && flock "$T/compile.lock" go test -race -p=1 -c -o "$bin" ./internal/bus/) > "$O/$label.compile.log" 2>&1
	else
		(cd "$E" && flock "$T/compile.lock" go test -race -p=1 -c -overlay="$ov" -o "$bin" ./internal/bus/) > "$O/$label.compile.log" 2>&1
	fi
	echo "$(date -u +%FT%TZ) compile-$label exit=$? $(( $(date +%s) - s ))s" >> "$S"
	s=$(date +%s)
	(cd "$E/internal/bus" && flock "$T/compile.lock" "$bin" -test.run "^$TABLE\$" -test.count=1 -test.timeout=20m -test.v) > "$O/$label.log" 2>&1
	local code=$?
	echo "$(date -u +%FT%TZ) $label exit=$code $(( $(date +%s) - s ))s races=$(grep -c 'WARNING: DATA RACE' "$O/$label.log") pass=$(grep -c -- '--- PASS' "$O/$label.log") fail=$(grep -c -- '--- FAIL' "$O/$label.log")" >> "$S"
	grep -E -- '--- FAIL|_test\.go:[0-9]+: ' "$O/$label.log" | head -12 >> "$S"
	rm -f "$bin"
}
run head -
for p in plant-sizefirst plant-aftersub plant-hdr; do
	run "$p" "$P/$p/overlay.json"
done
echo done >> "$S"
