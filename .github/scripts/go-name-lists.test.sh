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
# TestCountedA, which the package's counted.bzl lists: rule 5 fails naming a test the part runs
# that the list lacks, a name the list keeps that no part runs, a counted part with no -test.run, a
# package with a counted part and no counted.bzl, a counted.bzl with no counted part, and a list
# that is not test names; and a failed query fails the check. go_build_tags.py lists the package's
# test files with the go on PATH, as it does in CI.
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
mkdir -p "$root/.github/scripts/ci-targets" "$root/bazel" "$root/$dir"
cp "$script_dir/go_name_lists.py" "$script_dir/go_build_tags.py" "$script_dir/go_legs.py" "$root/.github/scripts/"
cp "$script_dir/ci-targets/targets.py" "$root/.github/scripts/ci-targets/"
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
  counted_list='"TestCountedA"'
  counted_binary=yes
  counted_tags=-
  counted_second_run=
  counted_other=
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
    rule "$pkg:daemon_counted_test" go_test - "$counted_tags" \
      "$pkg:all_files${counted_binary:+,$pkg:daemon_counted_test_binary}" \
      ${counted_run:+-test.run} ${counted_run:+"$counted_run"}
    if [ -n "$counted_second_run" ]; then
      rule "$pkg:daemon_counted_two_test" go_test - - "$pkg:all_files,$pkg:daemon_counted_test_binary" \
        -test.run "$counted_second_run"
    fi
    rule "$pkg:daemon_counted_test_binary" go_cover_test_binary - - -
    if [ -n "$counted_other" ]; then
      rule "//packages/daemon/internal/other:other_counted_test" go_test - - \
        "//packages/daemon/internal/other:all_files,//packages/daemon/internal/other:other_counted_test_binary" \
        -test.run '^(TestCountedA)$$'
      rule "//packages/daemon/internal/other:other_counted_test_binary" go_cover_test_binary - - -
    fi
    # An sh_test that holds no inner test is no Go target.
    rule "$pkg:steps_test" sh_test - - "//bazel/sh:harness.sh" steps.test.sh
  } > "$1"
}

# counted_file: the package's counted.bzl, whose COUNTED holds $counted_list (none for -).
counted_file() {
  rm -f "$root/$dir/counted.bzl"
  [ "$counted_list" = - ] || printf '"""The counted tests."""\n\nCOUNTED = [%s]\n' "$counted_list" > "$root/$dir/counted.bzl"
}

# run_check <name>: go_name_lists.py over the fixture graph and counted.bzl the variables give, from
# the root; sets status and out (its stdout and stderr).
run_check() {
  graph "$work/$1.jsonl"
  counted_file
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

echo "case: rule 5 fails naming a test a counted part runs that its package's counted.bzl lacks"
defaults
counted_run='^(TestCountedA|TestCountedB)$$'
run_check counted_added
check "exits 1" "$(is "$status" 1)"
check "names the part, the test and the list" \
  "$(contains "$out" "^$pkg:daemon_counted_test runs TestCountedB from a counted test binary, and $dir/counted.bzl's COUNTED does not name it")"
check "names no other test" "$(is "$(grep -c . <<<"$out")" 1)"

echo "case: rule 5 fails naming a name counted.bzl keeps that the counted part does not run"
defaults
counted_list='"TestCountedA", "TestCountedB"'
run_check counted_dropped
check "exits 1" "$(is "$status" 1)"
check "names the name and the part" \
  "$(contains "$out" "^$dir/counted.bzl's COUNTED names TestCountedB, which $pkg:daemon_counted_test does not run")"
check "names no other test" "$(is "$(grep -c . <<<"$out")" 1)"

echo "case: rule 5 holds each counted part to the whole list, not their union"
defaults
counted_list='"TestCountedA", "TestCountedB"'
counted_second_run='^(TestCountedB)$$'
run_check counted_split
check "exits 1" "$(is "$status" 1)"
check "names the first part, which does not run TestCountedB" \
  "$(contains "$out" "^$dir/counted.bzl's COUNTED names TestCountedB, which $pkg:daemon_counted_test does not run")"
check "names the second part, which does not run TestCountedA" \
  "$(contains "$out" "^$dir/counted.bzl's COUNTED names TestCountedA, which $pkg:daemon_counted_two_test does not run")"

echo "case: rule 5 fails naming a counted part no route of CI selects"
defaults
counted_tags=native-envoy-go
run_check counted_native
check "exits 1" "$(is "$status" 1)"
check "names the part and its tag" \
  "$(contains "$out" "^$pkg:daemon_counted_test runs counted tests and is tagged native-envoy-go, so no route of CI selects it")"

echo "case: rule 5 fails naming another package of the module that declares a counted name"
defaults
other="$root/packages/daemon/internal/other"
mkdir -p "$other"
printf 'package other\n\nimport "testing"\n\nfunc TestCountedA(t *testing.T) {}\n' > "$other/other_test.go"
run_check counted_shared
check "exits 1" "$(is "$status" 1)"
check "names the package, the name and the list's package" \
  "$(contains "$out" "^//packages/daemon/internal/other declares TestCountedA, which the counted.bzl of $pkg names")"
printf 'package other\n\nimport "testing"\n\n/*\nfunc TestCountedA(t *testing.T) {}\n*/\n\nfunc TestOther(t *testing.T) {}\n' \
  > "$other/other_test.go"
run_check counted_shared_comment
check "a name in a comment: exits 0" "$(is "$status" 0)"
printf '//go:build ignore\n\npackage other\n\nimport "testing"\n\nfunc TestCountedA(t *testing.T) {}\n' > "$other/other_test.go"
printf 'package other\n\nimport "testing"\n\nfunc TestOther(t *testing.T) {}\n' > "$other/kept_test.go"
run_check counted_shared_ignored
check "a name in a file the build leaves out: exits 0" "$(is "$status" 0)"
printf '//go:build arm64\n\npackage other\n\nimport "testing"\n\nfunc TestCountedA(t *testing.T) {}\n' > "$other/other_test.go"
run_check counted_shared_arm64_file
check "a name in a test file only the native legs' linux/arm64 build compiles: exits 1" "$(is "$status" 1)"
check "  and names the package" "$(contains "$out" "^//packages/daemon/internal/other declares TestCountedA")"
rm "$other/kept_test.go"
printf '//go:build arm64\n\npackage other\n' > "$other/other.go"
run_check counted_shared_arm64_package
check "a name in a package only linux/arm64 builds: exits 1" "$(is "$status" 1)"
check "  and names the package" "$(contains "$out" "^//packages/daemon/internal/other declares TestCountedA")"
mkdir -p "$other"
printf '//go:build race\n\npackage other\n\nimport "testing"\n\nfunc TestCountedA(t *testing.T) {}\n' > "$other/other_test.go"
printf 'package other\n\nimport "testing"\n\nfunc TestOther(t *testing.T) {}\n' > "$other/kept_test.go"
run_check counted_shared_race_file
check "a name in a test file only the race build compiles, which the race leg runs: exits 1" "$(is "$status" 1)"
check "  and names the package" "$(contains "$out" "^//packages/daemon/internal/other declares TestCountedA")"
rm -r "$other"
printf '//go:build race\n\npackage daemon_test\n\nimport "testing"\n\nfunc TestCountedA(t *testing.T) {}\n' \
  > "$root/$dir/counted_race_test.go"
run_check counted_own_race
rm "$root/$dir/counted_race_test.go"
check "a second declaration in the list's own package, race-only and external: exits 1" "$(is "$status" 1)"
check "  and names both files" \
  "$(contains "$out" "^$pkg counts TestCountedA, which its plain and race builds on linux/arm64 declare in $dir/counted_race_test.go, $dir/counted_test.go")"

echo "case: rule 5 holds each counting package to a declaration its plain linux/arm64 build compiles"
defaults
for constraint in custom amd64; do
  printf '//go:build %s\n\npackage daemon\n\nimport "testing"\n\nfunc TestCountedA(t *testing.T) {}\n' "$constraint" \
    > "$root/$dir/counted_test.go"
  run_check "counted_own_$constraint"
  check "the one declaration behind $constraint: exits 1" "$(is "$status" 1)"
  check "  and says the plain build declares it nowhere" \
    "$(contains "$out" "^$pkg counts TestCountedA, which its plain and race builds on linux/arm64 declare in none")"
done
printf '//go:build !smoke\n\npackage daemon\n\nimport "testing"\n\nfunc TestCountedA(t *testing.T) {}\n\nfunc TestCountedB(t *testing.T) {}\n' \
  > "$root/$dir/counted_test.go"
printf '//go:build smoke\n\npackage daemon\n\nimport "testing"\n\nfunc TestCountedA(t *testing.T) {}\n' > "$root/$dir/counted_smoke_test.go"
run_check counted_own_smoke
rm "$root/$dir/counted_smoke_test.go"
check "a default declaration with a smoke alternative, of which the native builds compile one: exits 0" \
  "$(is "$status" 0)"
printf 'package daemon\n\nimport "testing"\n\nfunc TestCountedA(t *testing.T) {}\n\nfunc TestCountedB(t *testing.T) {}\n' \
  > "$root/$dir/counted_test.go"

echo "case: rule 5 lets two packages each count a test of the same name"
defaults
counted_other=yes
other="$root/packages/daemon/internal/other"
mkdir -p "$other"
printf 'package other\n\nimport "testing"\n\nfunc TestCountedA(t *testing.T) {}\n' > "$other/other_test.go"
printf '"""The counted tests."""\n\nCOUNTED = ["TestCountedA"]\n' > "$other/counted.bzl"
run_check counted_two_owners
rm -r "$other"
check "exits 0" "$(is "$status" 0)"
check "says nothing" "$(is "$out" "")"

echo "case: rule 5 fails naming a package with a counted part and no counted.bzl"
defaults
counted_list=-
run_check counted_no_list
check "exits 1" "$(is "$status" 1)"
check "names the package and its part" \
  "$(contains "$out" "^$pkg: $pkg:daemon_counted_test run counted test binaries, and the package has no counted.bzl")"

echo "case: rule 5 fails naming a counted.bzl whose package holds no counted test binary"
defaults
counted_binary=
run_check counted_no_part
check "exits 1" "$(is "$status" 1)"
check "names the list" \
  "$(contains "$out" "^$dir/counted.bzl lists counted tests, and no Go test target of $pkg holds a counted test binary")"

echo "case: rule 5 refuses a counted.bzl whose COUNTED is not test names"
defaults
counted_list='"TestCounted.*"'
run_check counted_pattern
check "exits 1" "$(is "$status" 1)"
check "names the list and the name" \
  "$(contains "$out" "^$dir/counted.bzl's COUNTED names \['TestCounted.\*'\], not test names")"
counted_list='"TestCountedA"] + ["TestCountedB"'
run_check counted_expression
check "an expression: exits 1" "$(is "$status" 1)"
check "an expression: names the list" \
  "$(contains "$out" "^$dir/counted.bzl's COUNTED holds something other than quoted test names")"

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
