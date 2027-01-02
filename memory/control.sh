#!/usr/bin/env bash
# run.sh <dir>: main's own open-docs-judge over the recorded run and its changed copies.
set -uo pipefail
here=$1; mkdir -p /work/out; cd packages/envoy || exit 2
echo "COMMIT $(git rev-parse HEAD)"
go build -o /work/out/loadgen ./loadtest || exit 2
bad=0
for c in "1-as-recorded 0" "2-production-limit 0" "3-one-reading-above 1" "4-one-reading-just-below 0" "5-above-but-rig-limit 0"; do
  set -- $c; /work/out/loadgen open-docs-judge -series "$here/$1.json" -out "/work/out/$1" >"/work/out/$1.txt" 2>"/work/out/$1.err"; rc=$?
  echo "CASE $1 exit=$rc want=$2"; grep -E '^(memory|documents|verdict)' "/work/out/$1.txt"; grep -c -- '— FAIL$' "/work/out/$1.txt" | sed 's/^/clauses that fail: /'; tail -1 "/work/out/$1.err"
  [[ $(( rc != 0 )) == "$2" ]] || bad=1
done
echo "the verdict on the recorded run beside the one kept on 3 December:"; diff "$here/recorded-judge.txt" /work/out/1-as-recorded.txt && echo "SAME TEXT" || bad=1
rm -f /work/out/loadgen; exit $bad
