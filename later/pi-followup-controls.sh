#!/usr/bin/env bash
set -euo pipefail
T=/legion/scratch/tmp/tester; L=$T/later; d=$L/pi-followup-r3
for c in $(jq -r 'keys[]' "$d/controls.json"); do
  TESTER_RUNNER_QUALIFIER="$L/remote-qualify.sh" bash "$T/sched.sh" "pi-followup-ctl-$c" "$(jq -r --arg c "$c" '.[$c]' "$d/controls.json")" "$(cat "$d/driver.commit")" "$d/matrix-$c.txt" 2>&1 | grep -vE '^remote: *$' | cut -c1-240
done
