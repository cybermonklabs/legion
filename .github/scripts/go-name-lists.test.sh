#!/usr/bin/env bash
# Tests for go_name_lists.py over a scratch Go package and a stand-in Bazel that answers its one
# query of every rule (//...) from a fixture graph, in streamed_jsonproto format. Public shell, service and timed-service
# wrappers hold an inner Go test. Service wrappers also name a manual runner, directly or through
# a manual service test. The check reads each inner under the public target's label.
#
# The fixture: daemon_test, the deadline wrapper of the race build, skips the tests its parts run;
# daemon_group1_test (race) and daemon_plugin_pack_test (the plugin-pack part, whose label the
# check names) run theirs by -test.run; daemon_norace_test, a plain go_test, runs the one test of
# a `//go:build !race` file; daemon_smoke_test is a tagged wrapper (bazel/go/wrapper.sh --tagged),
# which runs only its tag's tests. The cases: the fixture passes; rule 2 fails naming a test of
# agentmodels_omp_test.go the plugin-pack wrapper's -test.run lacks; rule 4 fails naming a test
# daemon_test's -test.skip takes that no part runs, and one that the only part running it also
# skips, which passes while that part does not skip it; rule 1 fails naming a name a wrapper's
# -test.run holds that no test file declares, under the wrapper's public label; rule 3 fails
# naming the !race file's test once its only plain part is a race build, the tagged wrapper
# covering none of it; a wrapper whose args name its inner in no $(rootpath) fails by name; a
# with_tools_test (daemon_tools_test) names its inner in its env and passes it every arg, so rule 1
# reads its -test.run, and one whose env names no inner it holds fails by name; rule 1 fails naming
# TestGhost, which a file writes at column 0 only in a block comment and in a raw string; a test
# after a string that ends in an escaped backslash and a rune of an escaped quote is declared, so
# the list that names it passes; a rig_binaries collector's test, a test outside //packages and
# //tools and a rule whose class is no Go test class are no targets, and the rig's test is one
# without its collector; two collectors at once, main's as the real query printed it (QUERY below,
# at main fc1cb8e5), each keep theirs out, and without them their tests fail by name; a value in a
# field the rule graph does not read, in a collector's binaries or a test's args, stops the check
# with one line naming the rule, the attribute and the field (where the args case once passed
# quietly, its args read as none); with --rules naming a file of the graph, the check reads it and
# asks Bazel nothing; and a failed query fails the check. go_build_tags.py lists the package's
# test files with the go on PATH, as it does in CI.
#
# QUERY, whose answer the fixtures copy the shapes of: `bazel query //... --output=streamed_jsonproto
# --noproto:locations --proto:rule_inputs_and_outputs --proto:flatten_selects
# --proto:output_rule_attrs=` and bazel/bazel_patterns.py's RuleGraph.ATTRIBUTES, with Bazel 8.9.0
# (.bazelversion).
#
# Run from anywhere: .github/scripts/go-name-lists.test.sh
set -euo pipefail
shopt -s inherit_errexit

script_dir=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
# shellcheck source=.github/scripts/test-lib.sh
source "$script_dir/test-lib.sh"

work=$(mktemp -d)
# One removal, of this harness's own root by its exact path.
trap 'rm -rf "$work"' EXIT

root="$work/root"
dir=packages/daemon/internal/daemon
pkg="//$dir"
mkdir -p "$root/.github/scripts" "$root/bazel" "$root/$dir"
cp "$script_dir/go_name_lists.py" "$script_dir/go_build_tags.py" "$root/.github/scripts/"
cp "$script_dir/../../bazel/bazel_patterns.py" "$root/bazel/"
printf 'module example.com/daemon\n\ngo 1.21\n' > "$root/packages/daemon/go.mod"
printf 'package daemon\n\nimport "testing"\n\nfunc TestA(t *testing.T) {}\n\nfunc TestB(t *testing.T) {}\n' \
  > "$root/$dir/daemon_test.go"
printf 'package daemon\n\nimport "testing"\n\nfunc TestPackOne(t *testing.T) {}\n\nfunc TestPackTwo(t *testing.T) {}\n' \
  > "$root/$dir/agentmodels_omp_test.go"
printf '//go:build !race\n\npackage daemon\n\nimport "testing"\n\nfunc TestPlainOnly(t *testing.T) {}\n' \
  > "$root/$dir/plain_norace_test.go"
printf '//go:build smoke\n\npackage daemon\n\nimport "testing"\n\nfunc TestSmoke(t *testing.T) {}\n' \
  > "$root/$dir/smoke_test.go"

# The stand-in Bazel: `query --output=streamed_jsonproto --query_file=<file>`, answered from
# $STUB_QUERY; each query's text is logged; STUB_FAIL makes it fail with that ERROR: line.
cat > "$work/bazel" <<'STUB'
#!/usr/bin/env bash
set -euo pipefail
[ "${1:-}" = query ] || { echo "stand-in bazel: $* is no query" >&2; exit 2; }
for arg in "$@"; do
  case $arg in
    --query_file=*) cat "${arg#--query_file=}" >> "$STUB_LOG" ;;
  esac
done
[[ " $* " == *" --output=streamed_jsonproto "* ]] || { echo "stand-in bazel: no streamed_jsonproto" >&2; exit 2; }
if [ -n "${STUB_FAIL:-}" ]; then
  echo "ERROR: $STUB_FAIL" >&2
  exit 7
fi
cat "$STUB_QUERY"
STUB
chmod +x "$work/bazel"

# rule <label> <rule class> <race> <tags> <data> [<arg>...]: one rule as bazel query
# --output=streamed_jsonproto prints it; tags and data are comma-separated, and - is none (and,
# for race, an attribute the rule does not have). RULE_ENV, where set, is its env's one entry,
# KEY=VALUE; RULE_BINARIES, where set, its binaries, comma-separated labels, each mapped to a file
# name. Each attribute has the shape QUERY prints for its kind over every rule of main fc1cb8e5: a
# string or label in stringValue, a list in stringListValue, a string dict in stringDictValue and a
# label-keyed string dict (binaries) in labelKeyedStringDictValue, its labels the keys.
rule() {
  python3 - "$@" <<'PY'
import json
import os
import sys

label, kind, race, tags, data, *args = sys.argv[1:]
listed = lambda text: [] if text == "-" else text.split(",")
def attribute(name, type_, **value):
    return {"name": name, "type": type_, **value, "explicitlySpecified": True, "nodep": False}


attributes = [attribute("args", "STRING_LIST", stringListValue=args), attribute("tags", "STRING_LIST", stringListValue=listed(tags)),
              attribute("data", "LABEL_LIST", stringListValue=listed(data))]
if race != "-":
    attributes.append(attribute("race", "STRING", stringValue=race))
if os.environ.get("RULE_ENV"):
    key, _, value = os.environ["RULE_ENV"].partition("=")
    attributes.append(attribute("env", "STRING_DICT", stringDictValue=[{"key": key, "value": value}]))
for name in ("test", "service"):
    if os.environ.get("RULE_" + name.upper()):
        attributes.append(attribute(name, "LABEL", stringValue=os.environ["RULE_" + name.upper()]))
if os.environ.get("RULE_BINARIES"):
    attributes.append(attribute("binaries", "LABEL_KEYED_STRING_DICT", labelKeyedStringDictValue=[
        {"key": binary, "value": binary.rpartition(":")[2] + ".test"} for binary in os.environ["RULE_BINARIES"].split(",")]))
print(json.dumps({"type": "RULE", "rule": {"name": label, "ruleClass": kind, "attribute": attributes}}))
PY
}

# The lists of the fixture graph, each as the BUILD file writes it (anchored's $$), which a case
# may change before it writes the graph.
defaults() {
  skip='^(TestA|TestPackOne|TestPackTwo)$$'
  group1_run='^(TestA)$$'
  group1_skip=
  pack_run='^(TestPackOne|TestPackTwo)$$'
  pack_inner='$(rootpath :daemon_plugin_pack_test_inner)'
  norace_race=auto
  tools_inner='$(rlocationpath :daemon_tools_test_inner)'
  tools_run='^(TestA)$$'
  service_run='^(TestA)$$'
  timed_run='^(TestA)$$'
  service_runner="$pkg:daemon_service_test_run"
  tagged_inner='$(rootpath :daemon_tagged_service_test_inner)'
}

# graph <file>: the fixture graph.
graph() {
  {
    rule "$pkg:daemon_test" sh_test - "x86_64,deadline:1800" "$pkg:daemon_test_inner,//:bazel_pins" \
      1800 '$(rootpath :daemon_test_inner)' -test.skip "$skip"
    rule "$pkg:daemon_test_inner" go_test on "ci-inner,manual" "$pkg:all_files,//:bazel_pins" -test.skip "$skip"
    rule "$pkg:daemon_group1_test" sh_test - "deadline:1800" "$pkg:daemon_group1_test_inner" \
      1800 '$(rootpath :daemon_group1_test_inner)' -test.run "$group1_run" \
      ${group1_skip:+-test.skip} ${group1_skip:+"$group1_skip"}
    rule "$pkg:daemon_group1_test_inner" go_test on "ci-inner,manual" "$pkg:all_files" -test.run "$group1_run" \
      ${group1_skip:+-test.skip} ${group1_skip:+"$group1_skip"}
    rule "$pkg:daemon_plugin_pack_test" sh_test - "deadline:900" "$pkg:daemon_plugin_pack_test_inner,//:package.json" \
      900 "$pack_inner" -test.run "$pack_run"
    rule "$pkg:daemon_plugin_pack_test_inner" go_test auto "ci-inner,manual" "$pkg:all_files" -test.run "$pack_run"
    rule "$pkg:daemon_norace_test" go_test "$norace_race" - "$pkg:all_files" -test.run '^(TestPlainOnly)$$'
    rule "$pkg:daemon_smoke_test" sh_test - - "$pkg:daemon_smoke_test_inner,//tools/bazelci/cmd/tagged-tests:tagged-tests" \
      --tagged '$(rootpath //tools/bazelci/cmd/tagged-tests)' smoke "$dir" '$(rootpath :daemon_smoke_test_inner)'
    rule "$pkg:daemon_smoke_test_inner" go_test auto "ci-inner,manual" "$pkg:all_files"
    # A with_tools_test with nothing between it and its inner (bazel/tools/defs.bzl): its env names
    # the inner, and every one of its args goes to it.
    RULE_ENV="LEGION_WRAPPED_TEST=$tools_inner" rule "$pkg:daemon_tools_test" sh_test - - \
      "$pkg:daemon_tools_test_inner,//bazel/tools:go" -test.run "$tools_run"
    rule "$pkg:daemon_tools_test_inner" go_test auto "ci-inner,manual" "$pkg:all_files" -test.run "$tools_run"
    RULE_TEST="$service_runner" rule "$pkg:daemon_service_test" service_test - - "$pkg:daemon_service_test_inner" -test.run "$service_run"
    rule "$pkg:daemon_service_test_run" sh_test - manual "$pkg:daemon_service_test_inner"
    rule "$pkg:daemon_service_test_inner" go_test auto "ci-inner,manual" "$pkg:all_files" -test.run "$service_run"
    RULE_SERVICE="$pkg:daemon_timed_test_service" rule "$pkg:daemon_timed_test" timed_service_test - - "$pkg:daemon_timed_test_service,$pkg:daemon_timed_test_inner" \
      900 '$(rootpath :daemon_timed_test_service)' -test.run "$timed_run"
    RULE_TEST="$pkg:daemon_timed_test_run" rule "$pkg:daemon_timed_test_service" service_test - manual "$pkg:daemon_timed_test_inner" -test.run "$timed_run"
    rule "$pkg:daemon_timed_test_run" sh_test - manual "$pkg:daemon_timed_test_inner"
    rule "$pkg:daemon_timed_test_inner" go_test auto "ci-inner,manual" "$pkg:all_files" -test.run "$timed_run"
    RULE_TEST="$pkg:daemon_tagged_service_test_run" rule "$pkg:daemon_tagged_service_test" service_test - - \
      "$pkg:daemon_tagged_service_test_inner" --tagged '$(rootpath //tools/bazelci/cmd/tagged-tests)' \
      smoke "$dir" "$tagged_inner"
    rule "$pkg:daemon_tagged_service_test_run" sh_test - manual "$pkg:daemon_tagged_service_test_inner"
    rule "$pkg:daemon_tagged_service_test_inner" go_test auto "ci-inner,manual" "$pkg:all_files"
    # An sh_test that holds no inner test is no Go target.
    rule "$pkg:steps_test" sh_test - - "//bazel/sh:harness.sh" steps.test.sh
    # A case's extra rules, as rule() prints them.
    printf '%s' "${extra:-}"
  } > "$1"
}

# run_check <name>: go_name_lists.py over the fixture graph the variables give, from the root;
# sets status and out (its stdout and stderr).
run_check() {
  graph "$work/$1.jsonl"
  status=0
  out=$(cd "$root" && BAZEL="$work/bazel" STUB_LOG="$work/$1.log" STUB_QUERY="$work/$1.jsonl" \
    PYTHONDONTWRITEBYTECODE=1 python3 .github/scripts/go_name_lists.py 2>&1) || status=$?
}

echo "case: the wrapped targets' lists pass, each wrapper read as its inner under its own label"
defaults
extra=
run_check pass
check "exits 0" "$(is "$status" 0)"
check "says nothing" "$(is "$out" "")"
check "asks one query, of every rule" "$(is "$(cat "$work/pass.log")" '//...')"

echo "case: a rig's test, a test outside //packages and //tools and no Go test class are no targets"
defaults
ghost=(go_test auto - "$pkg:all_files" -test.run '^(TestGhostTarget)$$')
extra="$(RULE_BINARIES="$pkg:daemon_rig_test" rule "$pkg:daemon_rig" rig_binaries - - -)
$(rule "$pkg:daemon_rig_test" "${ghost[@]}")
$(rule //docs/research:ghost_test "${ghost[@]}")
$(rule "$pkg:daemon_py_test" py_test - - "$pkg:all_files" -test.run '^(TestGhostTarget)$$')
"
run_check outside
check "exits 0" "$(is "$status" 0)"
check "says nothing" "$(is "$out" "")"
extra="$(rule "$pkg:daemon_rig_test" "${ghost[@]}")
"
run_check rig_alone
check "the rig's test without its collector is a target, which fails naming it" \
  "$(contains "$out" "^$pkg:daemon_rig_test: its -test.run names TestGhostTarget")"
extra=

echo "case: every rig collector keeps its tests out of the targets, main's as the real query printed it"
defaults
# //packages/daemon:rig_test_binaries, the line QUERY printed for it at main fc1cb8e5 (its tags cut
# to the attribute that matters here), and a second collector as #9873's memory_guard_live is,
# whose test's -test.run is '^$' (it runs no test there).
real_collector='{"type":"RULE","rule":{"name":"//packages/daemon:rig_test_binaries","ruleClass":"rig_binaries","attribute":[{"name":"binaries","type":"LABEL_KEYED_STRING_DICT","explicitlySpecified":true,"nodep":false,"labelKeyedStringDictValue":[{"key":"//packages/daemon/internal/api:rig_binary","value":"api.test"},{"key":"//packages/daemon/internal/daemon:rig_binary","value":"daemon.test"},{"key":"//packages/daemon/internal/workflow:rig_binary","value":"workflow.test"}]}]}}'
guard=(go_test auto - "$pkg:all_files" -test.run '^$$')
collectors="$real_collector
$(RULE_BINARIES="$pkg:memory_guard_live" rule //packages/daemon:memory_guard_live rig_binaries - - -)"
held_tests="$(rule "$pkg:rig_binary" "${ghost[@]}")
$(rule "$pkg:memory_guard_live" "${guard[@]}")"
extra="$collectors
$held_tests
"
run_check real_rig
check "exits 0" "$(is "$status" 0)"
check "says nothing of either collector's test" "$(is "$out" "")"
extra="$held_tests
"
run_check real_rig_alone
check "without the collectors, main's collector's test fails naming it" \
  "$(contains "$out" "^$pkg:rig_binary: its -test.run names TestGhostTarget")"
check "and the second collector's test fails as #9873's did" \
  "$(contains "$out" "^$pkg:memory_guard_live: its -test.run names \^\\$")"
extra=

echo "case: a collector whose binaries holds a value field the reader does not know stops the check in one line"
defaults
extra="${real_collector/\"labelKeyedStringDictValue\"/\"futureValue\":[],\"labelKeyedStringDictValue\"}
$held_tests
"
run_check unknown_field
check "exits non-zero" "$(is "$([ "$status" != 0 ] && echo failed || echo passed)" failed)"
check "says so in one line naming the rule, the attribute and the field" \
  "$(is "$out" "go_name_lists.py: //packages/daemon:rig_test_binaries: attribute binaries holds futureValue, a kind of value this reader does not read")"
extra=

echo "case: a test whose args sit in a value field the reader does not know stops the check in one line"
defaults
probe="$(rule "$pkg:probe_test" "${ghost[@]}")"
extra="$probe
"
run_check probe_known
check "with its args in stringListValue, the test fails naming the test it names" \
  "$(contains "$out" "^$pkg:probe_test: its -test.run names TestGhostTarget")"
extra="${probe/\"name\": \"args\", \"type\": \"STRING_LIST\", \"stringListValue\"/\"name\": \"args\", \"type\": \"STRING_LIST\", \"futureValue\"}
"
run_check probe_unknown
check "exits non-zero" "$(is "$([ "$status" != 0 ] && echo failed || echo passed)" failed)"
check "with its args in futureValue, says so in one line, not as no args" \
  "$(is "$out" "go_name_lists.py: $pkg:probe_test: attribute args holds futureValue, a kind of value this reader does not read")"
extra=

echo "case: with --rules naming a file of the graph, the check asks Bazel nothing"
defaults
graph "$work/shared.jsonl"
status=0
out=$(cd "$root" && BAZEL="$work/bazel" STUB_LOG="$work/shared.log" STUB_QUERY="$work/none.jsonl" \
  PYTHONDONTWRITEBYTECODE=1 python3 .github/scripts/go_name_lists.py --rules "$work/shared.jsonl" 2>&1) || status=$?
check "exits 0" "$(is "$status" 0)"
check "asks no query" "$(is "$([ -e "$work/shared.log" ] && echo asked || echo none)" none)"

echo "case: rule 2 fails naming a plugin-pack test the plugin-pack wrapper does not run"
defaults
pack_run='^(TestPackOne)$$'
run_check pack
check "exits 1" "$(is "$status" 1)"
check "names the test and the wrapper's public label" \
  "$(contains "$out" "^$dir/agentmodels_omp_test.go declares TestPackTwo, which $pkg:daemon_plugin_pack_test does not name")"

echo "case: rule 4 fails naming a test the race wrapper skips that no part runs"
defaults
skip='^(TestA|TestB|TestPackOne|TestPackTwo)$$'
run_check skip
check "exits 1" "$(is "$status" 1)"
check "names the skipped test no part runs" \
  "$(contains "$out" "^$pkg:daemon_test: its -test.skip takes TestB, which no other Go test target of $dir runs by its -test.run without skipping it")"
check "names no other test" "$(is "$(grep -c . <<<"$out")" 1)"

echo "case: rule 4 counts a part's run of a name its own -test.skip takes as no run"
defaults
skip='^(TestA|TestB|TestPackOne|TestPackTwo)$$'
group1_run='^(TestA|TestB)$$'
run_check run_skip_control
check "the control: exits 0 while the part runs TestB and does not skip it" "$(is "$status" 0)"
check "the control says nothing" "$(is "$out" "")"
group1_skip='^(TestB)$$'
run_check run_skip
check "exits 1 once the part skips TestB too" "$(is "$status" 1)"
check "names daemon_test's skip of TestB, which the part's run no longer covers" \
  "$(contains "$out" "^$pkg:daemon_test: its -test.skip takes TestB, which no other Go test target of $dir runs by its -test.run without skipping it")"
check "names the part's own skip of TestB, which no other target runs" \
  "$(contains "$out" "^$pkg:daemon_group1_test: its -test.skip takes TestB, which no other Go test target of $dir runs")"
check "names no other test" "$(is "$(grep -c . <<<"$out")" 2)"

echo "case: rule 1 fails naming a name of a wrapper's -test.run no test file declares"
defaults
group1_run='^(TestA|TestRenamed)$$'
run_check run
check "exits 1" "$(is "$status" 1)"
check "names the name under the wrapper's public label" \
  "$(contains "$out" "^$pkg:daemon_group1_test: its -test.run names TestRenamed, which no _test.go file of $dir")"
check "names no inner test" "$(is "$(contains "$out" "_inner")" false)"

echo "case: rule 3 fails naming a !race test once no plain target runs it"
defaults
norace_race=on
run_check norace
check "exits 1" "$(is "$status" 1)"
check "names the test and the race builds of its package; the tagged wrapper covers none of it" \
  "$(contains "$out" "^$pkg: TestPlainOnly runs only in a plain build (\`//go:build !race\`, or its body reads raceEnabled), the race build of $pkg:daemon_group1_test, $pkg:daemon_norace_test, $pkg:daemon_test runs the package, and no plain target runs it")"

echo "case: a wrapper whose args name its inner in no \$(rootpath) fails by name"
defaults
pack_inner=bazel-bin/daemon_plugin_pack_test_inner
run_check unnamed
check "exits 1" "$(is "$status" 1)"
check "names the wrapper and its inner" \
  "$(contains "$out" "^$pkg:daemon_plugin_pack_test: its data holds the inner test $pkg:daemon_plugin_pack_test_inner, and its args name it in no \$(rootpath ...)")"

echo "case: a with_tools_test's args are read as what it passes the inner its env names"
defaults
tools_run='^(TestA|TestGone)$$'
run_check tools_run
check "exits 1" "$(is "$status" 1)"
check "names the name under the wrapper's public label" \
  "$(contains "$out" "^$pkg:daemon_tools_test: its -test.run names TestGone, which no _test.go file of $dir")"

echo "case: a with_tools_test whose env names no inner it holds fails by name"
defaults
tools_inner='$(rlocationpath //bazel/tools:with-tools.sh)'
run_check tools_unnamed
check "exits 1" "$(is "$status" 1)"
check "names the wrapper, its inner and both forms" \
  "$(contains "$out" "^$pkg:daemon_tools_test: its data holds the inner test $pkg:daemon_tools_test_inner, and its args name it in no \$(rootpath ...) and its env in no LEGION_WRAPPED_TEST")"

echo "case: an untimed service wrapper's list is checked under the public label"
defaults
service_run='^(TestGone)$$'
run_check service_run
check "exits 1" "$(is "$status" 1)"
check "names the public service target" \
  "$(contains "$out" "^$pkg:daemon_service_test: its -test.run names TestGone, which no _test.go file of $dir")"
check "does not name its internal run" "$(is "$(contains "$out" "daemon_service_test_run:")" false)"

echo "case: a timed service wrapper's list is checked under the public label"
defaults
timed_run='^(TestGone)$$'
run_check timed_run
check "exits 1" "$(is "$status" 1)"
check "names the public timed target" \
  "$(contains "$out" "^$pkg:daemon_timed_test: its -test.run names TestGone, which no _test.go file of $dir")"
check "does not name its internal service or run" "$(is "$(contains "$out" 'daemon_timed_test_(service|run):')" false)"

echo "case: a service wrapper whose test does not name its runner fails"
defaults
service_runner="$pkg:missing_runner"
run_check service_missing_runner
check "exits 1" "$(is "$status" 1)"
check "names the broken public chain" \
  "$(contains "$out" "^$pkg:daemon_service_test:.*service.*runner")"

echo "case: a tagged service wrapper must name its inner in its arguments"
defaults
tagged_inner='not-a-label'
run_check service_tagged_unnamed
check "exits 1" "$(is "$status" 1)"
check "names the public target" \
  "$(contains "$out" "^$pkg:daemon_tagged_service_test: its service wrapper arguments do not name the inner Go test")"

echo "case: rule 1 reads no test out of a block comment or a raw string"
# ghost_test.go writes `func TestGhost(t *testing.T) {}` at column 0 in a block comment and in a
# raw string, and declares no test.
cat > "$root/$dir/ghost_test.go" <<'GO'
package daemon

/*
func TestGhost(t *testing.T) {}
*/

var ghost = `
func TestGhost(t *testing.T) {}
`
GO
defaults
group1_run='^(TestA|TestGhost)$$'
run_check ghost
check "exits 1" "$(is "$status" 1)"
check "names TestGhost under the wrapper's public label" \
  "$(contains "$out" "^$pkg:daemon_group1_test: its -test.run names TestGhost, which no _test.go file of $dir")"

echo "case: a string's escaped backslash and a rune's escaped quote end where Go ends them"
# escape_test.go declares TestReal after a string that ends in an escaped backslash and a rune of
# an escaped quote; a literal read past its end would take TestReal with it.
cat > "$root/$dir/escape_test.go" <<'GO'
package daemon

import "testing"

var backslash = "ends in a backslash\\"
var quote = '\''

func TestReal(t *testing.T) {}
GO
defaults
group1_run='^(TestA|TestReal)$$'
run_check escape
check "exits 0" "$(is "$status" 0)"
check "says nothing" "$(is "$out" "")"

echo "case: a failed query fails the check"
defaults
graph "$work/failed.jsonl"
status=0
out=$(cd "$root" && BAZEL="$work/bazel" STUB_LOG="$work/failed.log" STUB_QUERY="$work/failed.jsonl" STUB_FAIL="no such package" \
  PYTHONDONTWRITEBYTECODE=1 python3 .github/scripts/go_name_lists.py 2>&1) || status=$?
check "exits 1" "$(is "$status" 1)"
check "names the query and Bazel's error" "$(contains "$out" "^go_name_lists.py: bazel query //... failed: ERROR: no such package")"

summary "go_name_lists.py reads each wrapper as its inner and holds the name lists through it"
