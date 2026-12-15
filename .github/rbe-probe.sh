#!/usr/bin/env bash
# Scratch only (INFRA-6469). rbe-probe.sh <out>: what the probe's current mode asks, its output in <out>.
set -uo pipefail
out=${1:?out}
mkdir -p "$out"
mode=$(tr -d '[:space:]' < .github/rbe-probe.mode)
echo "rbe-probe: mode $mode at $(git rev-parse HEAD), $(date -u +%FT%TZ), $(nproc) CPUs, $(uname -m)"
echo "rbe-probe: runner tools: node $(node --version 2>&1), go $(go version 2>&1), jq $(jq --version 2>&1), psql $(psql --version 2>&1 | head -1)"
grep -v -i -e key ~/.bazelrc | sed 's/^/rbe-probe: ~\/.bazelrc: /'

# BuildBuddy's cache statistics of one invocation (the build-event file's started.uuid), read with
# the job's key from the file the credential helper reads, from both API routes; prints the
# answers' cache fields, never the key.
usage() { # <label> <bep>
  local key="$RUNNER_TEMP/buildbuddy/key" id
  [ -r "$key" ] || { echo "rbe-probe: usage $1: no key file"; return; }
  id=$(jq -r 'select(.started) | .started.uuid' "$2" | head -n 1)
  echo "rbe-probe: usage $1: invocation $id"
  curl -sS -o "$out/invocation-$1-api.json" -w '%{http_code}' -H @<(printf 'x-buildbuddy-api-key: %s' "$(cat "$key")") \
    -H 'Content-Type: application/json' -d "{\"selector\":{\"invocation_id\":\"$id\"}}" \
    https://app.buildbuddy.io/api/v1/GetInvocation > "$out/invocation-$1-api.status"
  echo "rbe-probe: usage $1: api/v1 HTTP $(cat "$out/invocation-$1-api.status") $(jq -c '[.. | objects | select(has("cacheStats") or has("cache_stats")) | (.cacheStats // .cache_stats)] | first' "$out/invocation-$1-api.json" 2>/dev/null || head -c 300 "$out/invocation-$1-api.json")"
  curl -sS -o "$out/invocation-$1-rpc.json" -w '%{http_code}' -H @<(printf 'x-buildbuddy-api-key: %s' "$(cat "$key")") \
    -H 'Content-Type: application/json' -d "{\"lookup\":{\"invocationId\":\"$id\"}}" \
    https://app.buildbuddy.io/rpc/BuildBuddyService/GetInvocation > "$out/invocation-$1-rpc.status"
  echo "rbe-probe: usage $1: rpc HTTP $(cat "$out/invocation-$1-rpc.status") $(jq -c '[.. | objects | select(has("cacheStats") or has("cache_stats")) | (.cacheStats // .cache_stats)] | first' "$out/invocation-$1-rpc.json" 2>/dev/null || head -c 300 "$out/invocation-$1-rpc.json")"
}

tags_of_tests() {
  bazel query --output=streamed_jsonproto 'tests(//...)' 2> "$out/query.stderr" |
    jq -c '{label: .rule.name, class: .rule.ruleClass,
            tags: [.rule.attribute[]? | select(.name == "tags") | .stringListValue[]?]}' > "$out/tests.jsonl"
  echo "rbe-probe: $(wc -l < "$out/tests.jsonl") tests"
  # A target that is external but may run remotely: a tag no macro gave.
  jq -r 'select((.tags | index("external")) and ((.tags | index("no-remote-exec")) | not)) | .label' "$out/tests.jsonl" > "$out/external-remote.txt"
  echo "rbe-probe: $(wc -l < "$out/external-remote.txt") external tests not tagged no-remote-exec"
  head -50 "$out/external-remote.txt"
}

summarize() { # <bep>
  jq -c 'select(.id.testResult) | {label: .id.testResult.label, run: .id.testResult.run, shard: .id.testResult.shard, attempt: .id.testResult.attempt,
    status: .testResult.status, strategy: .testResult.executionInfo.strategy, remote_cache: (.testResult.executionInfo.cachedRemotely // false),
    local_cache: (.testResult.cachedLocally // false), seconds: ((.testResult.testAttemptDurationMillis // "0") | tonumber / 1000),
    log: ([.testResult.testActionOutput[]? | select(.name == "test.log") | .uri][0])}' "$1" > "$out/results.jsonl"
  jq -s -r 'group_by(.status + " " + (.strategy // "-") + " cached=" + (.remote_cache | tostring)) | map("\(length) \(.[0].status) \(.[0].strategy // "-") remote_cache=\(.[0].remote_cache)") | .[]' "$out/results.jsonl"
  jq -c 'select(.buildMetrics) | .buildMetrics | {actionSummary: {actionsCreated: .actionSummary.actionsCreated, actionsExecuted: .actionSummary.actionsExecuted, runnerCount: .actionSummary.runnerCount, actionCacheStatistics: (.actionSummary.actionCacheStatistics | {hits, misses})}, network: .networkMetrics, timing: .timingMetrics}' "$1"
  mkdir -p "$out/failed"
  jq -r 'select(.status != "PASSED") | [.label, .log] | @tsv' "$out/results.jsonl" | while IFS=$'\t' read -r label log; do
    f=${log#file://}
    [ -f "$f" ] && cp "$f" "$out/failed/$(echo "$label" | tr '/:' '__').log"
  done
  echo "rbe-probe: failing: $(jq -r 'select(.status != "PASSED") | .label' "$out/results.jsonl" | sort -u | tr '\n' ' ')"
}

# The planted controls (bazel/rbe/control): the failing one must fail, and the executor one pass,
# each run remotely.
controls() { # <results.jsonl>
  jq -r 'select(.label | test("bazel/rbe/control")) | "rbe-probe: control \(.label) \(.status) strategy=\(.strategy) remote_cache=\(.remote_cache)"' "$1"
}

case "$mode" in
  stats)
    # Each invocation id of .github/rbe-probe.invocations: BuildBuddy's cache statistics, read
    # with the key from the credential helper's file once each invocation has ended.
    key="$RUNNER_TEMP/buildbuddy/key"
    while read -r label id; do
      [ -n "$id" ] || continue
      curl -sS -o "$out/stats-$label.json" -H @<(printf 'x-buildbuddy-api-key: %s' "$(cat "$key")") \
        -H 'Content-Type: application/json' -d "{\"lookup\":{\"invocationId\":\"$id\"}}" \
        https://app.buildbuddy.io/rpc/BuildBuddyService/GetInvocation
      echo "rbe-probe: stats $label $id $(jq -c '[.. | objects | select(has("cacheStats")) | .cacheStats] | first' "$out/stats-$label.json")"
    done < .github/rbe-probe.invocations
    ;;
  rbe | rbe-warm)
    tags_of_tests
    filter=-no-remote-exec,-local,-exclusive,-no-remote,-manual,-external
    # An instance name of this run's own: BuildBuddy keys its cache by it, so the first run reads an
    # empty cache and the second reads what the first wrote.
    instance="rbe-probe-$GITHUB_RUN_ID-$(uname -m)"
    started=$(date +%s)
    bazel test --config=ci --keep_going --build_tests_only --test_tag_filters="$filter" \
      --remote_instance_name="$instance" \
      --build_event_json_file="$out/bep.json" //... > "$out/bazel.log" 2>&1
    status=$?
    echo "rbe-probe: bazel test exited $status in $(( $(date +%s) - started )) s"
    tail -40 "$out/bazel.log"
    summarize "$out/bep.json"
    controls "$out/results.jsonl"
    usage cold "$out/bep.json"
    if [ "$mode" = rbe-warm ]; then
      # The same tree again from an empty output base: every passing result must come from the cache.
      bazel clean
      started=$(date +%s)
      bazel test --config=ci --keep_going --build_tests_only --test_tag_filters="$filter" \
        --remote_instance_name="$instance" \
        --build_event_json_file="$out/bep-warm.json" //... > "$out/bazel-warm.log" 2>&1
      echo "rbe-probe: warm bazel test exited $? in $(( $(date +%s) - started )) s"
      tail -20 "$out/bazel-warm.log"
      mv "$out/results.jsonl" "$out/results-cold.jsonl"
      summarize "$out/bep-warm.json"
      controls "$out/results.jsonl"
      usage warm "$out/bep-warm.json"
    fi
    ;;
  *)
    echo "rbe-probe: unknown mode $mode"
    exit 2
    ;;
esac
