#!/usr/bin/env bash
# Scratch only (INFRA-6469). rbe-probe.sh <out>: what the probe's current mode asks, its output in <out>.
set -uo pipefail
out=${1:?out}
mkdir -p "$out"
mode=$(tr -d '[:space:]' < .github/rbe-probe.mode)
echo "rbe-probe: mode $mode at $(git rev-parse HEAD), $(date -u +%FT%TZ), $(nproc) CPUs, $(uname -m)"

case "$mode" in
  query)
    # Every test target with its rule class and tags, one JSON object a line.
    bazel query --output=streamed_jsonproto 'tests(//...)' > "$out/tests.raw.jsonl" 2> "$out/query.stderr"
    echo "query exit $?"
    jq -c '{label: .rule.name, class: .rule.ruleClass,
            tags: [.rule.attribute[]? | select(.name == "tags") | .stringListValue[]?],
            size: ([.rule.attribute[]? | select(.name == "size") | .stringValue][0])}' \
      "$out/tests.raw.jsonl" > "$out/tests.jsonl"
    rm -f "$out/tests.raw.jsonl"
    wc -l "$out/tests.jsonl"
    # Each configured unit's test targets, from its pattern sets (positive patterns added, negative
    # ones taken away, in order).
    jq -c '.configurations[] | {name, architecture, command, flags, patterns: [.pattern_sets[].patterns[]]}' \
      .github/ci/configurations.json > "$out/configurations.jsonl"
    : > "$out/units.jsonl"
    while IFS= read -r line; do
      name=$(jq -r .name <<< "$line")
      expr=$(jq -r '.patterns | reduce .[] as $p (""; if ($p | startswith("-")) then . + " - " + ($p | ltrimstr("-")) else (if . == "" then $p else . + " + " + $p end) end)' <<< "$line")
      labels=$(bazel query --output=label "tests($expr)" 2> "$out/unit-$name.stderr")
      status=$?
      jq -cn --arg name "$name" --argjson status "$status" --arg labels "$labels" \
        '{name: $name, status: $status, labels: ($labels | split("\n") | map(select(. != "")))}' >> "$out/units.jsonl"
    done < "$out/configurations.jsonl"
    jq -r '"\(.name) \(.status) \(.labels | length)"' "$out/units.jsonl"
    ;;
  *)
    echo "rbe-probe: unknown mode $mode"
    exit 2
    ;;
esac
