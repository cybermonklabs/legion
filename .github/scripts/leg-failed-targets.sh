#!/usr/bin/env bash
set -euo pipefail
shopt -s inherit_errexit

usage='usage: leg-failed-targets.sh <job> <leg> <frozen rc>'
[ "$#" -eq 3 ] || { echo "$usage" >&2; exit 2; }
job=$1 leg=$2 rc=$3
temp="${RUNNER_TEMP:?RUNNER_TEMP must name the runner temporary directory}"
out=$temp/leg-failed
work=$temp/leg-failed-work
verdict=$temp/leg/ordinary/verdict.json
executed=$temp/ci-targets/ci-executed.json
script_dir=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)

fail() {
  echo "::error::leg-failed-targets.sh: $job leg $leg: $*" >&2
  exit 1
}

rc_query() {
  local file="$work/query.txt"
  printf '%s\n' "$2" > "$file"
  bazel --bazelrc="$rc" query --query_file="$file" --output=label || fail "the query of $1 failed"
}

keep_log() {
  local label=$1 path log shard size limit=$((8 * 1024 * 1024))
  local stem="$work/outputs/$2"
  path=${label#@@}
  path=${path#@}
  [[ $path == //*:* ]] || return 0
  path=${path#//}
  path=${path/:/\/}
  log="$testlogs/${path#/}/test.log"
  [ -f "$log" ] || return 0
  for shard in "${log%/*}"/shard_*_of_*; do
    [ ! -d "$shard" ] || return 0
  done
  size=$(stat -Lc %s -- "$log")
  head -c "$limit" -- "$log" > "$stem.log"
  printf '%s\n' "$label" > "$stem.label"
  if (( size > limit )); then
    : > "$stem.cut"
  fi
}

rm -rf "$out" "$work"
mkdir -p "$out" "$work/inputs" "$work/outputs"
[ -f "$verdict" ] || fail "no verdict names this leg's failed targets: $verdict is missing"
[ -f "$executed" ] || fail "no list of what ci.yaml executes: $executed is missing"
n=0 labels='' testlogs=''
while IFS= read -r label; do
  if (( n == 0 )); then
    testlogs=$(bazel --bazelrc="$rc" info --config=ci bazel-testlogs) ||
      fail "Bazel did not report its test log directory"
  fi
  n=$((n + 1))
  labels="$labels \"$label\""
  {
    printf '%s\n' "$label"
    rc_query "the inputs of $label" "let t = \"$label\" in kind(\"source file\", deps(\$t)) + buildfiles(deps(\$t))"
  } > "$work/inputs/$n.txt"
  keep_log "$label" "$n"
done < <(jq -r '.targets[] | select(.outcome != "PASS" or .complete != true) | .label' "$verdict")
tools=$(jq -r '[.Tools[]? | "\"" + . + "\""] | join(" ")' "$executed")
if [ -n "$tools" ]; then
  rc_query "the inputs of the tools ci.yaml executes" \
    "let t = set($tools) in kind(\"source file\", deps(\$t)) + buildfiles(deps(\$t))" > "$work/tools.txt"
fi
: > "$work/rules.jsonl"
: > "$work/tree.txt"
if [ -n "$labels" ]; then
  failed_set="set(${labels# })"
  rc_query "failed targets that depend on workspace sources" \
    "$failed_set intersect rdeps($failed_set, set(//:tree //:gazelle_sources))" > "$work/tree.txt"
  printf '%s\n' "$failed_set" > "$work/rules.query"
  bazel --bazelrc="$rc" query --query_file="$work/rules.query" --output=streamed_jsonproto \
    --noproto:rule_inputs_and_outputs --noproto:locations --proto:output_rule_attrs=tags,local \
    > "$work/rules.jsonl" || fail "the query of the failed targets' rules failed"
fi
bash "$script_dir/base-tool.sh" "$rc" //packages/envoy/cmd/merge-bot-check failed-targets \
  --verdict "$verdict" --inputs "$work/inputs" --tools "$work/tools.txt" \
  --executed "$executed" --rules "$work/rules.jsonl" --oom-kills "$temp/leg/ordinary/oom-kills.json" \
  --outputs "$work/outputs" --tree "$work/tree.txt" \
  --workspace "$PWD" --out "$out/failed-targets.json"
