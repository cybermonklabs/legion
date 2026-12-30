#!/usr/bin/env bash
# kills.sh <evidence dir>: one line for each order of the kill schedules, and each job's verdict
for f in $(find "$1" -name killed-at-the-take.jsonl); do echo "== $(echo $f | cut -d/ -f2)"; jq -r '[.first,.other,(if .isFirstGone then "alone" else "beside" end),"taken=\(.notes.taken)","rows \(.rowsWhenTheRetryEnded)->\(.rowsLater)","cards \(.cards)","first again \(.timesTheFirstCameAgain)","direct \(.isHandedDirectly)"]|join("  ")' $f; done
for f in $(find "$1" -name verdict.json); do echo "$(echo $f | cut -d/ -f2): $(jq -r '"\(.verdict) \(.reason // "" | tostring)"' $f | cut -c1-260 | head -3)"; done
