#!/usr/bin/env bash
# follow-job.sh <job id> <name>: follows a run whose local helper ended; the whole log goes to remote-<name>.full
cd /legion/scratch/tmp; c=theorem-us-central1; p=$(kubectl --context $c -n builds get pods -o name | grep "legion-rt-$1" | tail -1); [ -n "$p" ] || { echo "no pod of $1"; exit 1; }
kubectl --context $c -n builds logs -f "$p" > "remote-$2.full" 2> "follow-$2.err"
tr '\r' '\n' < "remote-$2.full" | grep -aE "^//.*(FAILED|TIMEOUT)|^Executed" | sort -u | cut -c1-170 | head -60
