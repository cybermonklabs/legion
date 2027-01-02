#!/bin/bash
# follow.sh <job> <log>: waits for the end of a Job whose local follow ended, and saves its pod's log. Starts and deletes nothing.
J=$1 O=$2; W="kubectl --context theorem-us-central1 -n builds"
P=$($W get pods -o name | grep "$J" | head -1); [ -n "$P" ] || { echo "no pod of $J"; exit 1; }
for i in $(seq 1 110); do
  $W logs $P -c test --tail=-1 > $O.new 2>/dev/null && [ -s $O.new ] && mv $O.new $O
  s=$(kubectl --context theorem-multikueue -n builds get job $J --no-headers 2>/dev/null | awk '{print $2}')
  case "$s" in Complete|Failed|"") echo "job $J: ${s:-gone} $(date -u +%T)"; break;; esac
  sleep 30
done
grep -aE "^D (test|F store)|^D   (ok|FAIL|panic)" $O | cut -c1-240 | tail -40
