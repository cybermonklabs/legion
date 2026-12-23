#!/usr/bin/env bash
# Runs each named web test file on its own, under the shared lock, and prints its counts.
cd /legion/scratch/tmp/seedfix-ws.Shi4/ws/packages/dispatch || exit 1
out=/legion/scratch/tmp/grefresh.PMEI/logs
mkdir -p "$out"
for file in "$@"; do
  path="web/src/$file"
  if grep -q '^<<<<<<< conflict' "$path"; then
    echo "SKIP (conflict markers) $file"
    continue
  fi
  log="$out/$(echo "$file" | tr / _).log"
  flock -o /legion/scratch/tmp/np-run.lock bun test --preload ./web/src/__tests__/register-dom.ts \
    --preload ./web/src/__tests__/setup.ts --preload @legion/test-fixtures/row-deadline "$path" \
    >"$log" 2>&1
  status=$?
  pass=$(grep -Eo '^ *[0-9]+ pass' "$log" | tr -d ' ')
  fail=$(grep -Eo '^ *[0-9]+ fail' "$log" | tr -d ' ')
  echo "exit=$status $pass $fail $file"
done
