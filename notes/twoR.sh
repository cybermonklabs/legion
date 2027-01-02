#!/usr/bin/env bash
# usage: twoR.sh <commit> <log name> <label> <release>; one two-build target against that release
set -uo pipefail
unset GIT_DIR GIT_INDEX_FILE
D=/legion/scratch/tmp/fd; cd /legion/workspaces/cybermonklabs/legion/infra-10507
"$LEGION_REMOTE_TEST" --ref "$1" --out "$D/$2.log" --two-builds-previous "$4" --bazel "$3" > "$D/$2.out" 2>&1; echo "$2 exit $?" | tee -a "$D/$2.out"
grep -a 'run-record' "$D/$2.out" | tail -1 | cut -c1-240
tr -d '\026' < "$D/$2.log" | grep -aE '^//.*(PASSED|FAILED|TIMEOUT|NO STATUS)|^ *--- FAIL: |cap [0-9]+ s' | sed 's/  */ /g' | cut -c1-200 | sort | uniq -c | head -20
