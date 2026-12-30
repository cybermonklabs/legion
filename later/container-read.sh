#!/usr/bin/env bash
# container-read.sh <run id>: for each cut, the counts at the kill, on the volume after deletion, and after the replacement
set -euo pipefail
d=/legion/scratch/tmp/infra8612-private-raw.CDPjHu0Y/container-$1/raw/codex-raw/run
jq -r '"\(.boundary) status=\(.status) complete=\(.complete) mutation=\(.mutation) control=\(.control) cleanupErrors=\(.cleanupErrors|length) final=\(.final.status)"' "$d/cut-results.json"
jq -c '
  def n: if type=="array" then length elif type=="object" then "object" else tostring[0:60] end;
  .observations[]
  | {index, kind, words: .mail.words[-20:]}
    + (to_entries | map(select(.value|type=="object") | select(.key!="mail"))
       | map({(.key): (.value|to_entries|map(select(.key|test("shown|completions|owed|dispatchReplies|modelRequests|relay|answers|done|status|failed|rows|removed|rm.*Ms|wasRunning";"i")))|map({(.key): (.value|n)})|add)}) | add)
' "$d/cut-results.json" | cut -c1-1800
for i in "$d"/cut-*; do
  [ -f "$i/replacement-isolation.json" ] || continue
  jq -c --arg i "$(basename "$i")" '{cut:$i,containerIdChanged,oldContainerAbsent,oldWasRunningBeforeRemoval,copiedIssueNewInodes,ephemeral:(.freshBeforeMkdir.ephemeralContents|map_values(length))}' "$i/replacement-isolation.json"
done
