#!/usr/bin/env bash
# Makes again ordinary/, the recorded Bazel invocation that bazel_test.go reads: the leg
# test-arm64 6 of cybermonklabs/legion's CI run 50543908335 (a merge_group run of
# 3ad7b45f9eb3c90af44b9f9fa86bf99612afcbaa, attempt 1), artifact bazel-bep-test-arm64-6, whose
# invocation "ordinary" ran 74 targets: 69 passed, 1 failed and Bazel aborted 3 after a build
# failure. It keeps, of that invocation, the targets named below and nothing of any other, and
# derives three results no recorded run holds (provenance.txt says which fields change):
#   - bep.json: the started event, each kept target's targetConfigured, testResult and
#     testSummary events (aborted ones too) in the recorded order, and the stream's last message,
#     each recorded line as it was but the derived ones;
#   - test-results.jsonl: the capture's line of each kept result (an aborted one has status
#     null), as it was but the derived ones;
#   - go-cases.jsonl and cases/: the capture's association of each kept Go result it converted
#     (go-test-events/bazel/test-arm64-6/executed.jsonl) and its test2json stream
#     (go-test-events/<file>), as they were;
#   - testlogs/: each kept result's test.log and test.xml, as they were, and the derived flaky
#     target's first attempt;
#   - configs.json: the started event's --config names, as the capture writes them.
# Usage: make-fixture.sh [<extracted artifact directory>]; with none it downloads the artifact
# with gh, which keeps it 90 days from the run (2026-12-19).
set -euo pipefail
run=50543908335
artifact=bazel-bep-test-arm64-6
here=$(cd "$(dirname "$0")" && pwd)
out="$here/ordinary"
scratch=$(mktemp -d)
trap 'rm -rf "$scratch"' EXIT
if [ $# -gt 0 ]; then
  source=$1
else
  gh run download "$run" -R cybermonklabs/legion -n "$artifact" -D "$scratch/artifact"
  source="$scratch/artifact"
fi
src="$source/ordinary"
kept='[
  "//packages/envoy/cmd/cipher-refgen:cipher-refgen_test",
  "//packages/envoy/internal/lint/headcuts:headcuts_test",
  "//bazel/go/testdata/wrapped:pipeline_test",
  "//packages/envoy:go_vet_linux",
  "//bazel/bun:git_index_deadline_test",
  "//packages/envoy-client:bun_test_dispatch_keyed_resend",
  "//packages/envoy/internal/dispatch/xidwindowtest:xidwindowtest_host_test",
  "//bazel/tools:tool_lean_test",
  "//scripts:control_live_conversation_send_order_case3",
  "//bazel/sh:deadline_test"
]'
local_hit=//bazel/tools:tool_lean_test
flaky=//scripts:control_live_conversation_send_order_case3
timeout=//bazel/sh:deadline_test
rm -rf "$out"
mkdir -p "$out/cases" "$out/testlogs"
# derive: the derived line(s) of one recorded event or captured record $e, else the line as it was.
derive='
  def bare: del(.testResult.executionInfo.cachedRemotely);
  def attempt1: .id.testResult.attempt = 1 | .testResult.status = "FAILED"
    | .testResult.testActionOutput |= map(.uri |= sub("/test\\.(?<x>log|xml)$"; "/test_attempts/attempt_1.\(.x)"));
  fromjson as $e
  | if ($e.id.testResult.label // "") == $local and $e.testResult then $e | .testResult.cachedLocally = true | bare | tojson
    elif ($e.id.testResult.label // "") == $timeout and $e.testResult then $e | .testResult.status = "TIMEOUT" | bare | tojson
    elif ($e.id.testSummary.label // "") == $timeout then $e | .testSummary.overallStatus = "TIMEOUT" | tojson
    elif ($e.id.testResult.label // "") == $flaky and $e.testResult then ($e | bare | attempt1 | tojson), ($e | bare | .id.testResult.attempt = 2 | tojson)
    elif ($e.id.testSummary.label // "") == $flaky then $e | .testSummary.overallStatus = "FLAKY" | .testSummary.totalRunCount = 2 | .testSummary.attemptCount = 2 | tojson
    elif ($e.id.label // "") == $local then $e | .execution = "reused-local" | tojson
    elif ($e.id.label // "") == $timeout then $e | .status = "TIMEOUT" | .execution = "executed" | tojson
    elif ($e.id.label // "") == $flaky then ($e | .id.attempt = 1 | .status = "FAILED" | .execution = "executed" | tojson), ($e | .id.attempt = 2 | .execution = "executed" | tojson)
    else . end'
jq -R -r --argjson kept "$kept" --arg local "$local_hit" --arg flaky "$flaky" --arg timeout "$timeout" '
  (fromjson | (.id.targetConfigured // .id.testResult // .id.testSummary // {}).label) as $label
  | (fromjson | (.id.started != null) or (.lastMessage == true)) as $frame
  | select($frame or any($kept[]; . == $label))
  | '"$derive" "$src/bep.json" >"$out/bep.json"
jq -R -r --argjson kept "$kept" --arg local "$local_hit" --arg flaky "$flaky" --arg timeout "$timeout" '
  fromjson.id.label as $label | select(any($kept[]; . == $label)) | '"$derive" "$src/test-results.jsonl" >"$out/test-results.jsonl"
jq -R -r --argjson kept "$kept" 'fromjson.id.label as $label | select(any($kept[]; . == $label))' \
  "$src/go-test-events/bazel/test-arm64-6/executed.jsonl" >"$out/go-cases.jsonl"
jq -r .events "$out/go-cases.jsonl" | while read -r events; do
  cp "$src/go-test-events/$events" "$out/cases/$events"
done
jq -c 'select(.id.started) | [.started.optionsDescription | scan("--config=([^ ]+)") | .[0]]' "$src/bep.json" >"$out/configs.json"
jq -r '.[]' <<<"$kept" | while read -r label; do
  logs="${label#//}"
  logs="${logs/://}"
  [ -f "$src/testlogs/$logs/test.log" ] || continue
  mkdir -p "$out/testlogs/$logs"
  cp "$src/testlogs/$logs/test.log" "$src/testlogs/$logs/test.xml" "$out/testlogs/$logs/"
done
# The flaky target's first attempt: the recorded log, and the recorded XML as Bazel writes it for a
# run that exited 1.
attempts="$out/testlogs/scripts/control_live_conversation_send_order_case3/test_attempts"
mkdir -p "$attempts"
cp "$out/testlogs/scripts/control_live_conversation_send_order_case3/test.log" "$attempts/attempt_1.log"
sed -e 's/failures="0" errors="0"/failures="0" errors="1"/' \
  -e 's#time="105"></testcase>#time="105"><error message="exited with error code 1"></error></testcase>#' \
  "$out/testlogs/scripts/control_live_conversation_send_order_case3/test.xml" >"$attempts/attempt_1.xml"
echo "$(wc -l <"$out/bep.json") build events, $(wc -l <"$out/test-results.jsonl") records, $(wc -l <"$out/go-cases.jsonl") Go associations in $out"
