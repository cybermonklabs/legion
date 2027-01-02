#!/usr/bin/env bash
# stop-job.sh <log>: deletes the cluster Job of that run, if its labels name my session
set -u
J=$(grep -oE 'job builds/legion-rt-[a-z0-9]+' "$1" | head -1 | cut -d/ -f2); R=$(grep -oE 'run 20[0-9TZ]+-[0-9a-f]+-[0-9a-f]+' "$1" | head -1 | cut -d' ' -f2); C=theorem-multikueue
echo "job '$J' run '$R'"; [ -n "$J" ] && [ -n "$R" ] || exit 1
L=$(kubectl --context $C -n builds get job "$J" -o jsonpath='{.metadata.labels.theorem\.dev/omp-session}|{.metadata.labels.legion-remote-test/run}'); echo "$L"
[ "$L" = "01a2d449-073a-732f-86fd-939d2c936588|$R" ] && kubectl --context $C -n builds delete job "$J" --wait=false
sleep 4; for c in theorem-multikueue theorem-us-central1 theorem-us-west-2; do echo "$c: $(kubectl --context $c -n builds get job "$J" -o name 2>&1 | cut -c1-120)"; done
