#!/usr/bin/env bash
# Tests for go_name_lists.py over a scratch Go package and a stand-in Bazel that answers its query
# from a fixture graph, in streamed_jsonproto format. Public shell, service and timed-service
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
# reads its -test.run, and one whose env names no inner it holds fails by name; daemon_counted_test,
# a counted part (its data holds daemon_counted_test_binary, a go_cover_test_binary), runs
# TestCountedA, which the step of the fixture workflow that runs job daemon-go's legs (the job
# .github/go-legs.yaml places the package in) names in its skip_counted and puts in its go test's
# skip: rule 5 fails naming a test the part adds that skip_counted lacks, a name skip_counted keeps
# that the part dropped, a skip that leaves skip_counted out, a skip that holds ${skip_counted} in
# single quotes or after a backslash (which bash leaves as it stands), two skip flags (of which go
# test reads only the last), a skip_counted line inside a quoted string or an if (which sets no
# skip_counted for the step), and a counted part with no -test.run;
# and a failed query fails the check. go_build_tags.py lists the package's test files with the go
# on PATH, as it does in CI.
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
mkdir -p "$root/.github/scripts" "$root/.github/workflows" "$root/bazel" "$root/$dir"
cp "$script_dir/go_name_lists.py" "$script_dir/go_build_tags.py" "$script_dir/go_legs.py" \
  "$script_dir/shell_commands.py" "$root/.github/scripts/"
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
printf 'package daemon\n\nimport "testing"\n\nfunc TestCountedA(t *testing.T) {}\n\nfunc TestCountedB(t *testing.T) {}\n' \
  > "$root/$dir/counted_test.go"
printf 'packages/daemon:\n  daemon-go:\n    1:\n      - internal/daemon\n  unlisted: daemon-go\n' \
  > "$root/.github/go-legs.yaml"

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
# KEY=VALUE.
rule() {
  python3 - "$@" <<'PY'
import json
import os
import sys

label, kind, race, tags, data, *args = sys.argv[1:]
listed = lambda text: [] if text == "-" else text.split(",")
attributes = [{"name": "args", "stringListValue": args}, {"name": "tags", "stringListValue": listed(tags)},
              {"name": "data", "stringListValue": listed(data)}]
if race != "-":
    attributes.append({"name": "race", "stringValue": race})
if os.environ.get("RULE_ENV"):
    key, _, value = os.environ["RULE_ENV"].partition("=")
    attributes.append({"name": "env", "stringDictValue": [{"key": key, "value": value}]})
for name in ("test", "service"):
    if os.environ.get("RULE_" + name.upper()):
        attributes.append({"name": name, "stringValue": os.environ["RULE_" + name.upper()]})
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
  counted_run='^(TestCountedA)$$'
  native_counted='TestCountedA'
  native_skip="-skip '^(TestOther|'\"\${skip_counted}\"')\$'"
  native_before=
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
    rule "$pkg:daemon_counted_test" go_test - - "$pkg:all_files,$pkg:daemon_counted_test_binary" \
      ${counted_run:+-test.run} ${counted_run:+"$counted_run"}
    rule "$pkg:daemon_counted_test_binary" go_cover_test_binary - - -
    # An sh_test that holds no inner test is no Go target.
    rule "$pkg:steps_test" sh_test - - "//bazel/sh:harness.sh" steps.test.sh
  } > "$1"
}

# workflow: the fixture workflow, whose one step runs job daemon-go's legs through go_legs.py, sets
# skip_counted to $native_counted (none for -), then holds the lines of $native_before, and gives
# its go test $native_skip.
workflow() {
  local counted=
  [ "$native_counted" = - ] || counted="          skip_counted='$native_counted'"
  cat > "$root/.github/workflows/native.yaml" <<YAML
on: push
jobs:
  legs:
    runs-on: ubuntu-24.04
    steps:
      - run: |
          set -o pipefail
$counted
$native_before
          python3 ../../.github/scripts/go_legs.py packages/daemon daemon-go \${{ matrix.leg }} 1 | xargs -r go test -count=1 $native_skip
YAML
}

# run_check <name>: go_name_lists.py over the fixture graph and workflow the variables give, from
# the root; sets status and out (its stdout and stderr).
run_check() {
  graph "$work/$1.jsonl"
  workflow
  status=0
  out=$(cd "$root" && BAZEL="$work/bazel" STUB_LOG="$work/$1.log" STUB_QUERY="$work/$1.jsonl" \
    PYTHONDONTWRITEBYTECODE=1 python3 .github/scripts/go_name_lists.py 2>&1) || status=$?
}

echo "case: the wrapped targets' lists pass, each wrapper read as its inner under its own label"
defaults
run_check pass
check "exits 0" "$(is "$status" 0)"
check "says nothing" "$(is "$out" "")"
check "asks one query, including service test wrappers" \
  "$(is "$(cat "$work/pass.log")" 'kind("((go|sh|service|timed_service)_test|go_cover_test_binary) rule", //packages/... + //tools/...) except labels(binaries, kind("^rig_binaries rule$", //packages/...))')"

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

echo "case: rule 5 fails naming a test a counted part runs that the native leg's skip_counted lacks"
defaults
counted_run='^(TestCountedA|TestCountedB)$$'
run_check counted_added
check "exits 1" "$(is "$status" 1)"
check "names the test, the part and the step" \
  "$(contains "$out" "^.github/workflows/native.yaml: the go_legs.py step of job daemon-go runs the package of $pkg:daemon_counted_test, a counted part that runs TestCountedB, and its skip_counted does not name it")"
check "names no other test" "$(is "$(grep -c . <<<"$out")" 1)"

echo "case: rule 5 fails naming a name skip_counted keeps that the counted part dropped"
defaults
native_counted='TestCountedA|TestCountedB'
run_check counted_dropped
check "exits 1" "$(is "$status" 1)"
check "names the name no counted part runs" \
  "$(contains "$out" "^.github/workflows/native.yaml: the go_legs.py step of job daemon-go names TestCountedB in its skip_counted, which no counted part of a package its legs run runs by its -test.run")"
check "names no other test" "$(is "$(grep -c . <<<"$out")" 1)"

echo "case: rule 5 fails naming a counted test the go test's skip does not take"
defaults
native_skip="-skip '^(TestOther)\$'"
run_check counted_unused
check "exits 1" "$(is "$status" 1)"
check "names the test the skip leaves" \
  "$(contains "$out" "^.github/workflows/native.yaml: the go_legs.py step of job daemon-go: its go test's skip does not take TestCountedA, which its skip_counted names")"

echo "case: rule 5 refuses a skip that holds \${skip_counted} where bash leaves it as it stands"
defaults
native_skip="-skip '^(TestOther|\${skip_counted})\$'"
run_check counted_single_quoted
check "single-quoted: exits 1" "$(is "$status" 1)"
check "single-quoted: names the skip bash gives go test, which is no list of test names" \
  "$(contains "$out" "^.github/workflows/native.yaml: the go_legs.py step of job daemon-go gives its go test the skip '\\^(TestOther|\${skip_counted})\\$', which is not")"
native_skip='-skip "^(TestOther|\${skip_counted})$"'
run_check counted_escaped
check "escaped: exits 1" "$(is "$status" 1)"
check "escaped: names the word it cannot read as bash does" \
  "$(contains "$out" "^.github/workflows/native.yaml: the go_legs.py step of job daemon-go has a word this rule cannot read as bash does")"

echo "case: rule 5 refuses two skip flags, of which go test reads only the last"
defaults
native_skip="-skip '^(TestOther|'\"\${skip_counted}\"')\$' -skip '^(TestOther)\$'"
run_check counted_two_skips
check "exits 1" "$(is "$status" 1)"
check "names the two flags" \
  "$(contains "$out" "^.github/workflows/native.yaml: the go_legs.py step of job daemon-go gives its go test 2 skip flags, not one")"

echo "case: rule 5 reads no skip_counted from a quoted string or an if"
defaults
native_counted=-
native_before=$'          note="\n          skip_counted=\'TestCountedA\'\n          "'
run_check counted_in_string
check "in a string: exits 1" "$(is "$status" 1)"
check "in a string: the step's skip_counted names nothing" \
  "$(contains "$out" "^.github/workflows/native.yaml: the go_legs.py step of job daemon-go runs the package of $pkg:daemon_counted_test, a counted part that runs TestCountedA, and its skip_counted does not name it")"
native_before=$'          if true; then\n          skip_counted=\'TestCountedA\'\n          fi'
run_check counted_in_if
check "in an if: exits 1" "$(is "$status" 1)"
check "in an if: the step's skip_counted names nothing" \
  "$(contains "$out" "^.github/workflows/native.yaml: the go_legs.py step of job daemon-go runs the package of $pkg:daemon_counted_test, a counted part that runs TestCountedA, and its skip_counted does not name it")"

echo "case: rule 5 fails naming a counted part with no -test.run"
defaults
counted_run=
run_check counted_whole
check "exits 1" "$(is "$status" 1)"
check "names the part and its binary" \
  "$(contains "$out" "^$pkg:daemon_counted_test: its data holds the counted test binary $pkg:daemon_counted_test_binary, and its args give no -test.run")"

echo "case: a failed query fails the check"
defaults
graph "$work/failed.jsonl"
status=0
out=$(cd "$root" && BAZEL="$work/bazel" STUB_LOG="$work/failed.log" STUB_QUERY="$work/failed.jsonl" STUB_FAIL="no such package" \
  PYTHONDONTWRITEBYTECODE=1 python3 .github/scripts/go_name_lists.py 2>&1) || status=$?
check "exits 1" "$(is "$status" 1)"
check "names the query and Bazel's error" "$(contains "$out" "^go_name_lists.py: bazel query kind(.* failed: ERROR: no such package")"

summary "go_name_lists.py reads each wrapper as its inner and holds the name lists through it"
