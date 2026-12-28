#!/usr/bin/env bash
set -euo pipefail
base=bcba0cb075ff26b6df2b0906d8777c59999e84fa
candidate=67401c0686e81b3d3ed5f95ee9ed3b4cbc630b3d
proof=/work/restore-ask-provenance
mkdir -p "$proof"
[[ $(git rev-parse HEAD) == "$base" && -z $(git status --porcelain) ]]
sha256sum "$RT_INPUTS/"* | tee "$proof/inputs.txt"
probe=TestFallbackAskUploadsSeparateNewTextFromAnAttributedCopy
control=TestAnUploadedCopyOfASpecOpensNoAskForItsCopiedBlocks
cp "$RT_INPUTS/probe_test.go" packages/envoy/internal/dispatch/api/restore_ask_copy_probe_test.go
run() {
  local source=$1 result=0
  go -C packages/envoy test -p 1 -parallel 2 -count=1 -json -run "^($probe|$control)$" ./internal/dispatch/api \
    2> "$proof/$source.stderr" | tee "$proof/$source.jsonl" || result=1
  for name in "$probe" "$probe/q4" "$probe/q13" "$control"; do
    jq -es --arg name "$name" '[.[] | select(.Test == $name and .Action == "pass")] | length == 1' "$proof/$source.jsonl" || result=1
  done
  return "$result"
}
status=0
run base || status=1
git apply --index "$RT_INPUTS/combined.patch"
[[ $(git write-tree) == "$candidate" ]]
run candidate || status=1
exit "$status"
