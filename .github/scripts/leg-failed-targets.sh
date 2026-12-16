#!/usr/bin/env bash
# leg-failed-targets.sh <job> <leg> <frozen rc>: a test leg's failed-target file, after its verdict
# failed on a merge group (and on the merge bot's staging run), which ci-leg.sh failed-targets runs
# once it has validated the leg's selection. For each label the verdict (leg/ordinary/verdict.json,
# from bazel-cache verdict) did not pass, it asks bazel query for the source and BUILD files of
# deps(<label>), and once for those of the tools ci-executed.json names, under the frozen rc the
# ordinary run's server started with, so each query reuses that server. It hands them with the
# verdict and ci-executed.json to `merge-bot-check failed-targets`, which writes
# $RUNNER_TEMP/leg-failed/failed-targets.json: the file ci-ok (merge-bot-check untouched) and the
# merge bot read to tell whether the group's change reaches a failed target (mergebot.FindCause in
# packages/envoy/internal/dispatch/mergebot/cause.go). A file that cannot show every failed target
# and the files it reads says so (complete false), and the group cannot land on it. A failed query
# or a missing input fails the script, and ci-ok then reads the leg as unexplained.
#
# It runs from the checkout's root. Its test is the failed-targets case of ci-leg.test.sh.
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

fail() {
  echo "::error::leg-failed-targets.sh: $job leg $leg: $*" >&2
  exit 1
}

# rc_query <what> <expression>: bazel query's labels of the expression; a failed query fails.
rc_query() {
  local file="$work/query.txt"
  printf '%s\n' "$2" > "$file"
  bazel --bazelrc="$rc" query --query_file="$file" --output=label || fail "the query of $1 failed"
}

rm -rf "$out" "$work"
mkdir -p "$out" "$work/inputs"
[ -f "$verdict" ] || fail "no verdict names this leg's failed targets: $verdict is missing"
[ -f "$executed" ] || fail "no list of what ci.yaml executes: $executed is missing"
n=0
while IFS= read -r label; do
  n=$((n + 1))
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
bazel --bazelrc="$rc" run --config=ci //packages/envoy/cmd/merge-bot-check -- failed-targets \
  --verdict "$verdict" --inputs "$work/inputs" --tools "$work/tools.txt" \
  --executed "$executed" --workspace "$PWD" --out "$out/failed-targets.json"
