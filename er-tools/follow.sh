#!/usr/bin/env bash
# usage: follow.sh <pod> <log> [since] : appends the pod's log until the pod is gone, and goes on where a follow was killed
pod=$1; log=$2; since=${3:-$(date -u +%Y-%m-%dT%H:%M:%SZ)}; missed=0
while [ "$missed" -lt 10 ]; do
  kubectl --context theorem-us-central1 -n builds get pod "$pod" > /dev/null 2>&1 || { missed=$((missed + 1)); sleep 5; continue; }
  missed=0; next=$(date -u +%Y-%m-%dT%H:%M:%SZ)
  timeout 900 kubectl --context theorem-us-central1 -n builds logs -f "$pod" --since-time="$since" >> "$log" 2>> "$log.err"
  since=$next; sleep 1
done
