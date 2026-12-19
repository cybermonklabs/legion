#!/usr/bin/env bash
# Harness for .github/scripts/run_values.py over rule graphs written here, as graph-checks.sh hands
# it one (--rules FILE): a clean graph passes; a direct sh_test that inherits GITHUB_SHA, a test
# whose env sets LEGION_BASE_SHA, a reader of the change-range file that is not external, and a
# timed_service_test whose service reads the file each fail by name; and a graph with no test is
# UNKNOWN, never a pass.
#
# Run from anywhere: bash .github/scripts/run_values.test.sh
set -euo pipefail

script_dir=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
# shellcheck source=.github/scripts/test-lib.sh
source "$script_dir/test-lib.sh"

work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT

# rule <label> <class> <attributes JSON array>: one line of the graph, as the query prints a rule.
rule() {
  jq -cn --arg name "$1" --arg class "$2" --argjson attrs "$3" '{type: "RULE", rule: {name: $name, ruleClass: $class, attribute: $attrs}}'
}
tags() { jq -cn --args '{name: "tags", stringListValue: $ARGS.positional}' "$@"; }
inherit() { jq -cn --args '{name: "env_inherit", stringListValue: $ARGS.positional}' "$@"; }

# The clean graph: a cacheable test, an external reader of the file, a manual inner that reads it
# beside its external public test, and a timed service test, external, whose service reads it.
clean() {
  rule //a:plain_test sh_test "[$(tags)]"
  rule //a:reader sh_test "[$(tags no-sandbox external), $(inherit LEGION_CHANGE_RANGE_FILE)]"
  rule //a:reader_inner go_test "[$(tags ci-inner manual), $(inherit LEGION_CHANGE_RANGE_FILE)]"
  rule //a:timed_service service_test "[$(tags manual ci-service-inner), $(inherit LEGION_CHANGE_RANGE_FILE)]"
  rule //a:timed timed_service_test "[$(tags external), {\"name\": \"service\", \"stringValue\": \"//a:timed_service\"}]"
  rule //a:lib go_library "[]"
}

# audit <case> <extra rule lines...>: run_values.py over the clean graph plus the lines.
audit() {
  local name=$1
  shift
  { clean; printf '%s\n' "$@"; } > "$work/$name.jsonl"
  status=0
  out=$(python3 "$script_dir/run_values.py" --rules "$work/$name.jsonl" 2>&1) || status=$?
}

echo "case: a clean graph passes"
audit clean
check "exits 0" "$(is "$status" 0)"
check "counts the tests it read" "$(contains "$out" '^run_values.py: 5 tests: none names a run value')"

echo "case: a direct sh_test that inherits GITHUB_SHA fails by name"
audit plant "$(rule //plant:direct_test sh_test "[$(tags), $(inherit GITHUB_SHA HOME)]")"
check "exits 1" "$(is "$status" 1)"
check "names the test and the variable" "$(contains "$out" '^::error:://plant:direct_test: its environment names GITHUB_SHA, which change on every CI run')"
check "names nothing else" "$(is "$(grep -c '^::error::' <<<"$out")" 1)"

echo "case: a manual test that inherits a run value fails too"
audit manual "$(rule //plant:inner_test sh_test "[$(tags manual), $(inherit REGISTRY_HEAD_SHA)]")"
check "exits 1" "$(is "$status" 1)"
check "names it" "$(contains "$out" '^::error:://plant:inner_test: its environment names REGISTRY_HEAD_SHA')"

echo "case: a test whose env sets LEGION_BASE_SHA fails by name"
audit env "$(rule //plant:env_test service_test "[$(tags block-network), {\"name\": \"env\", \"stringDictValue\": [{\"key\": \"LEGION_BASE_SHA\", \"value\": \"x\"}]}]")"
check "exits 1" "$(is "$status" 1)"
check "names the test and the variable" "$(contains "$out" '^::error:://plant:env_test: its environment names LEGION_BASE_SHA')"

echo "case: a reader of the change-range file that is not external fails by name"
audit cacheable "$(rule //plant:cached_reader sh_test "[$(tags no-sandbox), $(inherit LEGION_CHANGE_RANGE_FILE)]")"
check "exits 1" "$(is "$status" 1)"
check "names it and what it must declare" "$(contains "$out" "^::error:://plant:cached_reader: it reads the change range from the file LEGION_CHANGE_RANGE_FILE names, which no target declares, and is not external: it stays external until it declares as data the base's bytes")"

echo "case: a timed_service_test whose service reads the file, not external, fails by name"
audit timed \
  "$(rule //plant:timed_service service_test "[$(tags manual ci-service-inner), $(inherit LEGION_CHANGE_RANGE_FILE)]")" \
  "$(rule //plant:timed timed_service_test "[$(tags block-network), {\"name\": \"service\", \"stringValue\": \"//plant:timed_service\"}]")"
check "exits 1" "$(is "$status" 1)"
check "names the timed test" "$(contains "$out" '^::error:://plant:timed: it reads the change range')"
check "and not its manual service" "$(is "$(grep -c '^::error:://plant:timed_service:' <<<"$out" || true)" 0)"

echo "case: a graph with no test is UNKNOWN, never a pass"
rule //a:lib go_library "[]" > "$work/empty.jsonl"
status=0
out=$(python3 "$script_dir/run_values.py" --rules "$work/empty.jsonl" 2>&1) || status=$?
check "exits 1" "$(is "$status" 1)"
check "says UNKNOWN" "$(contains "$out" '^::error::run_values.py: UNKNOWN: the graph holds no test rule')"

echo "case: usage"
status=0
out=$(python3 "$script_dir/run_values.py" --bogus 2>&1) || status=$?
check "an unknown argument exits 1 with the usage" "$(is "$status:$(contains "$out" 'usage: run_values.py')" "1:true")"

summary "run_values.py refuses a test that names a run value or caches a reader of the change range, and an empty graph"
