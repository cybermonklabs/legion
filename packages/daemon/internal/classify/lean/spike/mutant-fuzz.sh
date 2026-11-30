#!/usr/bin/env bash
# Spike INFRA-6532 (B): fuzz one mutant's comparison for CI's wall budget, 120 s at 4 workers,
# from a fresh copy of the committed seeds and a private fuzz cache, with the fuzz binary
# mutant-seed.sh kept. Prints
#   <mutant> <fuzz: caught|missed|timeout> <execs> <seconds to the failure, or ->
set -uo pipefail

dir="$1"
SECS="${2:-120}"
MODEL="$(git rev-parse --show-toplevel)"/packages/daemon/internal/classify/lean/.lake/build/bin/classify-model
CLS="$(git rev-parse --show-toplevel)"/packages/daemon/internal/classify
name="$(basename "$dir")"
f="$dir/fuzzrun"
rm -rf "$f"
mkdir -p "$f"
cp -r "$CLS/testdata" "$f/testdata"
start=$(date +%s)
(cd "$f" && CLASSIFY_MODEL="$MODEL" timeout $((SECS + 600)) "$dir/fuzz.bin" -test.run='^FuzzClassifyModel$' \
	-test.fuzz='^FuzzClassifyModel$' -test.fuzztime="${SECS}s" -test.parallel=4 -test.fuzzcachedir="$f/cache" >"$f/log" 2>&1)
status=$?
end=$(date +%s)
execs="$(grep -oE 'execs: [0-9]+' "$f/log" | tail -1 | grep -oE '[0-9]+')"
case $status in
0) echo "$name missed ${execs:-0} -" ;;
124) echo "$name timeout ${execs:-0} -" ;;
*) echo "$name caught ${execs:-0} $((end - start))" ;;
esac
