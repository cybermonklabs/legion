#!/usr/bin/env bash
set -uo pipefail
web=$1
top=${TEST_UNDECLARED_OUTPUTS_DIR:?}
new=$top/recordings
old=$PWD/e2e/__recordings__
suite=$PWD/e2e/tools/dispatch-browser-shard-suite.sh
specs=(e2e/status-marks.stub.e2e.ts e2e/unknown-directive.stub.e2e.ts)
mkdir -p "$new"
phase() {
  local name=$1 status; shift
  mkdir -p "$top/$name"
  echo "=== phase $name starts $(date -u +%T)"
  env TEST_UNDECLARED_OUTPUTS_DIR="$top/$name" XML_OUTPUT_FILE="$top/$name/junit.xml" "$@" > "$top/$name/log.txt" 2>&1
  status=$?
  echo "$status" > "$top/$name/exit"
  grep -vE '^e2e/harness-start.ts' "$top/$name/log.txt" | tail -n 60 | cut -c1-600
  echo "=== phase $name exit $status $(date -u +%T)"
}
verdict() { python3 "$PWD/e2e/seed-check.py" "$@" | tee -a "$top/verdicts.txt"; return "${PIPESTATUS[0]}"; }

phase record SEED_RECORD=1 DISPATCH_E2E_STUB_RECORD=1 DISPATCH_E2E_STUB_RECORDINGS="$new" \
  DISPATCH_E2E_CPU_BUDGET=1 "$suite" --target 1 real -- "${specs[@]}"
[ "$(cat "$top/record/exit")" = 0 ] || { echo "SEED VERDICT: recording failed"; exit 1; }
verdict recordings "$new" "$old" || { echo "SEED VERDICT: recordings refused"; exit 1; }

stripped=$top/stripped
verdict strip "$new" "$stripped" || { echo "SEED VERDICT: strip refused"; exit 1; }
replay() {
  local name=$1 target=$2 recordings=$3; shift 3
  phase "$name" "$@" SEED_HOLD_MS=3000 SEED_HOLD_LOG="$top/$name.jsonl" SEED_ALONE_LOG="$top/$name.alone.jsonl" \
    SEED_ANSWER_LOG="$top/$name.answers.jsonl" \
    DISPATCH_E2E_STUB_RECORDINGS="$recordings" DISPATCH_E2E_CPU_BUDGET=3 \
    "$suite" --target "$target" stub --web-dist "$web" -- "${specs[@]}"
}
replay held-new 2 "$new" SEED_ALONE=on
replay held-alone 3 "$stripped" SEED_ALONE=on
replay alone-off 4 "$stripped" SEED_ALONE=off
replay held-old 5 "$old" SEED_ALONE=on
bad=0
verdict held-new "$top/held-new" "$top/held-new.jsonl" "$top/held-new.alone.jsonl" "$new" "$top/held-new.answers.jsonl" || bad=1
verdict held-alone "$top/held-alone" "$top/held-alone.jsonl" "$top/held-alone.alone.jsonl" "$stripped" "$top/held-alone.answers.jsonl" || bad=1
verdict alone-off "$top/alone-off" "$top/alone-off.jsonl" || bad=1
verdict held-old "$top/held-old" "$top/held-old.jsonl" "$old" || bad=1
if [ "$bad" = 0 ]; then echo "SEED VERDICT: complete"; else echo "SEED VERDICT: refused"; fi
exit "$bad"
