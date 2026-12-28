#!/usr/bin/env bash
set -euo pipefail
root=/work/.tmp/tester-13417.6eBC1NYI
export GOTOOLCHAIN=local GOWORK=off GOTMPDIR="$root/gotmp" TMPDIR="$root"
results="$root/targeted"
mkdir "$results"
cd "$root/src"
export PYTHONDONTWRITEBYTECODE=1 PYTHONPATH="$root/src/bazel"
export BUN_TIMEOUT_TYPESCRIPT=/work/.tmp/cap-stack.X6LKC1GY/ts/node_modules/typescript/lib/typescript.js
python3 "$root/size.py" | tee "$results/size.log"
python3 -m unittest size_ratchet_test deadline_timeouts_test casecap.graph_test casecap.seed_test casecap.bun_timeouts_test 2>&1 | tee "$results/python.log"
cd "$root/exact"
go test -json -count=1 ./go/tools/bzltestutil > "$results/converter.jsonl"
cd "$root/src/bazel/casecap"
env GO111MODULE=off go test -json -count=1 . > "$results/checker.jsonl"
for component in converter checker; do
    printf '%s:\n' "$component"
    jq -es '
        {top_level: ([.[] | select(.Action == "pass" and (.Test? // "" | length > 0 and (index("/") | not)))] | length),
         including_subtests: ([.[] | select(.Action == "pass" and has("Test"))] | length),
         packages: ([.[] | select(.Action == "pass" and (has("Test") | not))] | length),
         failures: ([.[] | select(.Action == "fail")] | length)}
        | if .top_level > 0 and .packages == 1 and .failures == 0 then . else error("UNKNOWN/failure: wrong test enumeration") end' "$results/$component.jsonl"
done
