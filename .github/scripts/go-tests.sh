#!/usr/bin/env bash
# Prints a part's Go tests, one label a line: each go_test among the labels the file lists, and each
# shell or service wrapper among them that directly holds a ci-inner go_test in its data, whose
# test.log holds that inner test's output. leg-evidence.sh converts the executed results of these
# labels to test2json events. ci-leg.sh's prepare writes a leg's leg/go-tests with it, and the merge
# bot's runner its own (packages/envoy/internal/dispatch/mergebot/runner, run.go), so the two read
# one query. The query loads the part's tests and their direct Go inputs; a failed query exits
# non-zero.
#
# Usage: go-tests.sh <labels file, one label a line> <query file to write>
set -euo pipefail

if [ "$#" -ne 2 ]; then
  echo "usage: go-tests.sh <labels file> <query file>" >&2
  exit 2
fi
quoted=()
while IFS= read -r label || [ -n "$label" ]; do
  [ -z "$label" ] || quoted+=("\"$label\"")
done < "$1"
if [ "${#quoted[@]}" -eq 0 ]; then
  exit 0
fi
printf '%s\n' "let p = set(${quoted[*]}) in kind(\"(go|sh|service|timed_service)_test rule\", \$p) + attr(tags, \"\\bci-inner\\b\", kind(\"^go_test rule\$\", labels(data, \$p)))" > "$2"
rules=$(bazel query --query_file="$2" --output=streamed_jsonproto --noproto:rule_inputs_and_outputs \
  --noproto:locations --proto:output_rule_attrs=data,tags)
jq -rn '
  def listed($name): [.attribute[]? | select(.name == $name) | .stringListValue[]?];
  def inner: listed("tags") | any(.[]; . == "ci-inner");
  [inputs | select(.type == "RULE") | .rule] as $rules
  | [$rules[] | select(.ruleClass == "go_test" and inner) | .name] as $inners
  | $rules[] | select(inner | not)
  | select(.ruleClass == "go_test" or any(listed("data")[]; . as $item | any($inners[]; . == $item)))
  | .name' <<<"$rules"
