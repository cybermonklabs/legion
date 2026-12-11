#!/usr/bin/env bash
# Keep Bazel's per-TestResult record and its referenced testlogs.
# This adapter selects no target and changes no execution/cache decision.
# Go results share the same case associations and executed/reused streams for bazel-test and
# direct invocations. RUNNER_TEMP and GITHUB_WORKSPACE identify event storage and the module source.
set -euo pipefail
out=${1:?usage: bazel-target-capture.sh <invocation-directory> [declared Bazel flags...]}
shift
script_dir=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
# Capture only configuration names, never test-environment values from the flags.
PYTHONDONTWRITEBYTECODE=1 PYTHONPATH="$script_dir/../../bazel" python3 -c \
  'import json,sys; from bazel_patterns import configurations; print(json.dumps(configurations(sys.argv[1:])))' \
  "$@" > "$out/configs.json"
[ -f "$out/bep.json" ] || { echo '::error::bazel-target-capture: the invocation left no build-event file' >&2; exit 1; }
jq -c 'select(.id.testResult) |
  {id: .id.testResult, status: .testResult.status,
   execution: (if .testResult.cachedLocally then "reused-local"
               elif .testResult.executionInfo.cachedRemotely then "reused-remote"
               else "executed" end)}' "$out/bep.json" > "$out/test-results.jsonl"
while IFS= read -r uri; do
  case "$uri" in file://*) log=${uri#file://} ;; *) echo '::warning::bazel-target-capture: a test log has no local copy; target reporting will refuse the unreadable source' >&2; continue ;; esac
  dir=$(dirname -- "$log")
  [ -d "$dir" ] || { echo '::warning::bazel-target-capture: a referenced testlogs directory is unavailable; target reporting will refuse the unreadable source' >&2; continue; }
  relative=${dir#*/testlogs/}
  [ "$relative" != "$dir" ] || { echo '::error::bazel-target-capture: the log names no testlogs directory' >&2; exit 1; }
  mkdir -p "$out/testlogs/$relative"
  cp -RL -- "$dir/." "$out/testlogs/$relative/"
done < <(jq -r 'select(.id.testResult) | .testResult.testActionOutput[]? | select(.name == "test.log") | .uri' "$out/bep.json")

# Convert each Go result's own log, keeping configurations, shards and attempts distinct.
# Conversion-time Time is omitted; package Elapsed comes from BEP, as the CPU reader requires.
[ "${COMMAND:-test}" = test ] || exit 0
grep -qF 'go_test rule' "$out/bep.json" || exit 0
events=${RUNNER_TEMP:?}/go-test-events
reused=$RUNNER_TEMP/go-test-reused
evidence=$events/bazel/$(basename "$out")
mkdir -p "$events" "$reused" "$evidence"
touch "$evidence/executed.jsonl"
jq -rs '
  [ .[] | select(.id.targetConfigured and .configured.targetKind == "go_test rule") |
    .id.targetConfigured.label ] as $go |
  .[] | select(.id.testResult) |
  select(.id.testResult.label as $label | $go | index($label)) |
  .id.testResult as $id |
  .testResult as $res |
  (if ($res.cachedLocally // false) or ($res.executionInfo.cachedRemotely // false)
   then "reused" else "executed" end) as $kind |
  ($res.testActionOutput[]? | select(.name == "test.log")) as $log |
  (if $res.testAttemptDurationMillis != null then
     $res.testAttemptDurationMillis | tonumber / 1000
   elif ($res.testAttemptDuration // "" | test("^[0-9]+(\\.[0-9]+)?s$")) then
     $res.testAttemptDuration | rtrimstr("s") | tonumber
   elif $kind == "reused" then null
   else
     "::error::bazel-test: executed result \($id.label) (\($id.run // 1)/\($id.shard // 0)/\($id.attempt // 1)) has no testAttemptDurationMillis or testAttemptDuration\n" | halt_error(1)
   end) as $elapsed |
  [$kind, $id.label, ($id.run // 1), ($id.shard // 0), ($id.attempt // 1), $log.uri, ($id | tojson | @base64), ($elapsed | tojson)] | @tsv
' "$out/bep.json" |
  while IFS=$'\t' read -r kind label run shard attempt uri encoded_id elapsed; do
    target=${label#"${label%%//*}"}
    target=${target#//}
    package=${target%%:*}
    log=${uri#file://}
    if [ ! -f "$log" ]; then
      if [ "$kind" = reused ]; then
        echo "::warning::bazel-test: reused result $label ($run/$shard/$attempt) has no test.log at $log, so the results step gets no run of it"
        continue
      fi
      echo "::error::bazel-test: executed result $label ($run/$shard/$attempt) has no test.log at $log" >&2
      exit 1
    fi
    module=$package
    while [ -n "$module" ] && [ ! -f "${GITHUB_WORKSPACE:?}/$module/go.mod" ]; do
      case "$module" in */*) module=${module%/*} ;; *) module= ;; esac
    done
    [ -n "$module" ] || continue
    path=$(awk '$1 == "module" { print $2; exit }' "$GITHUB_WORKSPACE/$module/go.mod")
    if ! command -v go >/dev/null; then
      echo "::error::bazel-test: converting $label/test.log requires go on PATH. Run actions/setup-go before bazel-test." >&2
      exit 1
    fi
    id=$(base64 -d <<< "$encoded_id")
    # Hash the full invocation/result identity, not a truncated label or configuration checksum.
    # The association below keeps the complete ID; the digest makes every basename bounded.
    digest=$(printf '%s\0%s' "${out##*/}" "$id" | sha256sum)
    file="bazel-${digest%% *}.jsonl"
    into=$events
    [ "$kind" = executed ] || into=$reused
    go tool test2json -t -p "$path${package#"$module"}" < "$log" |
      jq -c --argjson elapsed "$elapsed" '
        del(.Time) |
        if $elapsed != null and (.Test | not) and (.Action == "pass" or .Action == "fail" or .Action == "skip")
        then .Elapsed = $elapsed else . end
      ' > "$into/$file"
    mkdir -p "$out/cases"
    cp "$into/$file" "$out/cases/$file"
    record=$(jq -nc --argjson id "$id" --arg events "$file" '{id: $id, events: $events}')
    printf '%s\n' "$record" >> "$out/go-cases.jsonl"
    if [ "$kind" = executed ]; then
      printf '%s\n' "$record" >> "$evidence/executed.jsonl"
    fi
  done
