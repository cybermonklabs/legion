#!/usr/bin/env bash
# usage: ctl.sh <proof commit> <log name> <release>; the proof against one release, with its key lines
set -uo pipefail
unset GIT_DIR GIT_INDEX_FILE
D=/legion/scratch/tmp/fd; cd /legion/workspaces/cybermonklabs/legion/infra-10507
"$LEGION_REMOTE_TEST" --ref "$1" --out "$D/$2.log" --two-builds-previous "$3" --bazel //packages/envoy/cmd/dispatch:zz_floor_drops_test > "$D/$2.out" 2>&1; echo "$2 exit $?" | tee -a "$D/$2.out"
grep -a 'run-record' "$D/$2.out" | tail -1 | cut -c1-240
tr -d '\026' < "$D/$2.log" | grep -aE '^//.*(PASSED|FAILED|TIMEOUT|NO STATUS)|^ *--- (FAIL|PASS): |zz_floor_drops_proof_test.go:[0-9]+|dropped a retired index' | sed 's/  */ /g' | cut -c1-420 | sort | uniq -c | head -40
