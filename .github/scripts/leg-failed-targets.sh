#!/usr/bin/env bash
# leg-failed-targets.sh <job> <leg> <frozen rc>: a failed test leg's failed-target file,
# $RUNNER_TEMP/leg-failed/failed-targets.json, for ci-leg.sh failed-targets; its test is in
# ci-leg.test.sh, and merge-bot-check's failed_targets_script_test.go runs it on a group whose tree
# does not compile. The queries run under the frozen rc so they reuse the ordinary run's Bazel
# server. A failed query fails the script, so ci-ok reads the leg as unexplained.
#
# merge-bot-check, which writes the file, is built from the change base, not from the tree under
# test, through base-tool.sh beside this file (it says why), and reads the checkout's files
# (--workspace). The one exception is a run outside GitHub Actions with no change base
# (CI_COMPARISON_KIND=none), which builds it from the checkout. A group whose change breaks the build
# of a package merge-bot-check depends on still gets its file. An argument this script adds works
# only once main's merge-bot-check takes it.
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

rm -rf "$out" "$work"
mkdir -p "$out" "$work/inputs"
[ -f "$verdict" ] || fail "no verdict names this leg's failed targets: $verdict is missing"
[ -f "$executed" ] || fail "no list of what ci.yaml executes: $executed is missing"
n=0 labels=
while IFS= read -r label; do
  n=$((n + 1))
  labels="$labels \"$label\""
  {
    printf '%s\n' "$label"
    rc_query "the inputs of $label" "let t = \"$label\" in kind(\"source file\", deps(\$t)) + buildfiles(deps(\$t))"
  } > "$work/inputs/$n.txt"
done < <(jq -r '.targets[] | select(.outcome != "PASS" or .complete != true) | .label' "$verdict")
tools=$(jq -r '[.Tools[]? | "\"" + . + "\""] | join(" ")' "$executed")
if [ -n "$tools" ]; then
  rc_query "the inputs of the tools ci.yaml executes" \
    "let t = set($tools) in kind(\"source file\", deps(\$t)) + buildfiles(deps(\$t))" > "$work/tools.txt"
fi
# The failed targets' own tags and local attribute, which say whether each ran in the sandbox with
# no server the job's tests share (merge-bot-check failed-targets --rules).
: > "$work/rules.jsonl"
if [ -n "$labels" ]; then
  printf 'set(%s)\n' "${labels# }" > "$work/rules.query"
  bazel --bazelrc="$rc" query --query_file="$work/rules.query" --output=streamed_jsonproto \
    --noproto:rule_inputs_and_outputs --noproto:locations --proto:output_rule_attrs=tags,local \
    > "$work/rules.jsonl" || fail "the query of the failed targets' rules failed"
fi
bash "$script_dir/base-tool.sh" "$rc" //packages/envoy/cmd/merge-bot-check failed-targets \
  --verdict "$verdict" --inputs "$work/inputs" --tools "$work/tools.txt" \
  --executed "$executed" --rules "$work/rules.jsonl" --oom-kills "$temp/leg/ordinary/oom-kills.json" \
  --workspace "$PWD" --out "$out/failed-targets.json"
