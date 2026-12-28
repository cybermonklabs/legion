#!/usr/bin/env bash
# Tests for the lint of every package in `ci-build-and-test.sh`: what it returns after a build and test
# that passed or failed, what it says of a lint that was cut off, lost its server or never started, and
# which of the commands the failed-target record and bep.json describe.
#
# Each case runs the real functions in a shell of their own, with a stand-in for Bazel that writes the
# build event file that a pass of that kind leaves.
#
# Run from anywhere: .github/scripts/ci-build-and-test.test.sh
# CI runs it as the Bazel test //:ci_build_and_test_test.
set -euo pipefail
shopt -s inherit_errexit

script_dir=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT

# shellcheck source=bazel/sh/test-lib.sh
source "$script_dir/../../bazel/sh/test-lib.sh"

mkdir -p "$work/bin"
cat > "$work/bin/bazel" <<'PY'
#!/usr/bin/env python3
import json, os, signal, sys, time

args, passed = sys.argv[1:], dict(a.split("=", 1) for a in sys.argv[2:] if "=" in a)
kind = "lint" if "--output_groups=_validation" in args else "vet" if "--test_tag_filters=lint-findings" in args else args[0]
mode = os.environ.get(kind.upper(), "pass")
with open(os.environ["CALLS"], "a") as calls:
    calls.write(" ".join(args) + "\n")
if kind == "query":
    if mode == "slow":
        time.sleep(60)
    print("//a:a\n//a:b\n//a:arm" if mode == "pass" else "")
    sys.exit({"pass": 0, "empty": 0}.get(mode, 7))
out = open(passed["--build_event_json_file"], "w")


def event(name, key, **held):
    out.write(json.dumps({"id": {name: key}, **held}) + "\n")
    out.flush()


def finish(code, name, ran):
    event("buildFinished", {}, finished={"exitCode": {"name": name, "code": code}})
    event("buildMetrics", {}, lastMessage=True, buildMetrics={"actionSummary": {"actionData": [
        {"mnemonic": "RunNogo", "actionsExecuted": "9"}, {"mnemonic": "ValidateNogo", "actionsExecuted": str(ran)}]}})
    sys.exit(code)


event("started", {}, started={"command": args[0], "uuid": kind})
if mode == "loading":
    sys.exit(37)
labels = ["//a:a", "//a:b", "//a:arm"]
if "--target_pattern_file" in passed:
    labels = open(passed["--target_pattern_file"]).read().split()
event("pattern", {"pattern": ["//..."]}, children=[{"targetConfigured": {"label": label}} for label in labels])
if mode == "partial":
    finish(0, "SUCCESS", 0)
event("targetCompleted", {"label": "//a:arm"}, aborted={"reason": "SKIPPED"})
event("targetCompleted", {"label": "//a:a"}, completed={"success": True})
if mode == "slow":
    if args[0] == "test":
        # Bazel names a test that it did not start, and leaves its status out: it is the default.
        event("testSummary", {"label": "//a:b"}, testSummary={"totalRunCount": 0})
    signal.signal(signal.SIGTERM, lambda *_: finish(8, "INTERRUPTED", 1))
    time.sleep(60)
if mode == "crash":
    out.write('{"id":{"targetComp')
    out.flush()
    sys.exit(37)
if mode == "finding":
    event("actionCompleted", {"label": "//a:b"}, action={"type": "ValidateNogo", "exitCode": 1})
if mode == "compile":
    event("actionCompleted", {"label": "//a:b"}, action={"type": "GoCompilePkg", "exitCode": 1})
if mode == "unanalyzed":
    event("targetCompleted", {"label": "//a:b"}, aborted={"reason": "ANALYSIS_FAILURE"})
else:
    event("targetCompleted", {"label": "//a:b"}, completed={"success": mode not in ("finding", "compile")})
if mode == "silent":
    finish(0, "SUCCESS", 0)
if mode == "none":
    finish(4, "NO_TESTS_FOUND", 0)
if args[0] == "test":
    event("testSummary", {"label": "//a:b"}, testSummary={"overallStatus": "FAILED" if mode == "failed" else "PASSED"})
if mode == "pass":
    finish(0, "SUCCESS", 2)
finish(*(3, "TESTS_FAILED") if mode == "failed" else (1, "BUILD_FAILURE"), 2)
PY
chmod +x "$work/bin/bazel"

# run <name> <seconds> <variable>...: the tests, the build and the lint of one job, which has that many
# seconds left when the lint starts, and then its record. `status` is the step's exit, `out` what it
# printed. The lint keeps 30 of those seconds for its end, so 40 cut it off after 10. BUILT=true says that
# the build was of //....
run() {
  local name=$1 seconds=$2
  shift 2
  root=$work/$name
  mkdir -p "$root"
  echo "test --test_env=LEGION_TEST_SANDBOX=linux-sandbox-0123456789ab" > "$root/.bazelrc"
  status=0
  # shellcheck disable=SC2016 # the shell below expands these
  out=$(env PATH="$work/bin:$PATH" HOME="$root" RUNNER_TEMP="$root" BEP_DIR="$root/bep" CALLS="$root/calls" \
    TESTED_SHA=aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa "$@" bash -c '
    set -euo pipefail
    source "$1"
    ci_bazel_prepare 600
    bazel() { ci_bazel_run "$@"; }
    status=0
    bazel test --jobs=1 "--build_event_json_file=$BEP_DIR/bep.json" || status=$?
    bazel build --jobs=1 "--build_event_json_file=$BEP_DIR/build.json"
    # A slow machine takes longer to get here, and must not take that from the lint of these cases.
    ci_bazel_deadline=$((SECONDS + $2))
    ci_lint_every_package "$status" "${BUILT:-false}" --config=ci --repo_env=BASE=1 --repository_cache=/cache --jobs=1 || status=$?
    exit "$status"' _ "$script_dir/ci-build-and-test.sh" "$seconds" 2>&1) || status=$?
  env RUNNER_TEMP="$root" BEP_DIR="$root/bep" TESTED_SHA=aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa \
    bash "$script_dir/ci-build-and-test.sh" record producer run
}

# events: the command whose events bep.json holds after the record, as the stand-in names it.
events() {
  python3 -c 'import json, sys; print(json.loads(open(sys.argv[1]).readline())["started"]["uuid"])' "$root/bep/bep.json"
}

# recorded <field>: that field of the case's failed-target record.
recorded() {
  python3 -c 'import json, sys; print(json.dumps(json.load(open(sys.argv[1]))[sys.argv[2]]))' "$root/bep/ci-failed-targets.json" "$1"
}

complete='The lint of every package is complete: 3 of 3 targets ended'
partial='::error::The lint of every package is not complete, it'

echo "case: everything passes"
run pass 60
check "passes" "$(is "$status" 0)"
check "says that the lint is whole" \
  "$(contains "$out" "$complete, 0 of them with a finding or a failure below; 2 validations ran, 0 of them with findings; 1 of the 1 tests of findings that ran passed (exits 0 and 0)")"
check "names the targets with the build's settings for loading" \
  "$(is "$(sed -n 3p "$root/calls" | cut -d' ' -f1-7)" 'query --lockfile_mode=error --config=ci --repo_env=BASE=1 --repository_cache=/cache let unlinted')"
check "names each rule beside a manual Go target that it holds" \
  "$(is "$(sed -n 3p "$root/calls" | grep -cF " + same_pkg_direct_rdeps(attr(tags, '\bmanual\b', kind('^_?(go|lean)_', //...)))")" 1)"
check "runs the validations of every package" \
  "$(contains "$(sed -n 4p "$root/calls")" "build --config=ci --repo_env=BASE=1 --repository_cache=/cache --jobs=1 --target_pattern_file=$root/lint-targets.txt"' --build_tag_filters=-manual --config=test-env --test_env=LEGION_TEST_SANDBOX=linux-sandbox-0123456789ab --config=ci-test-env --run_validations --output_groups=_validation')"
check "runs the tests of findings" \
  "$(contains "$(sed -n 5p "$root/calls")" 'test --config=ci --repo_env=BASE=1 --repository_cache=/cache --jobs=1 //... --build_tests_only --test_tag_filters=lint-findings')"
check "records the tests before it" "$(is "$(events)|$(recorded command)|$(recorded tests_judged)|$(recorded failed_targets)" 'test|"test"|1|[]')"

echo "case: a build of //..., which linted every package"
run built 60 BUILT=true
check "passes" "$(is "$status" 0)"
check "counts the build's validations" \
  "$(contains "$out" "$complete, 0 of them with a finding or a failure below; 2 validations ran, 0 of them with findings; 1 of the 1 tests of findings that ran passed (exits 0 and 0)")"
check "runs only the tests of findings" "$(is "$(cut -d' ' -f1 "$root/calls" | tr '\n' ' ')" "test build test ")"
check "records the tests before it" "$(is "$(events)|$(recorded command)|$(recorded tests_judged)" 'test|"test"|1')"
run built-vet 60 BUILT=true VET=failed
check "fails with the tests of findings" "$(is "$status" 3)"
check "records the test" "$(is "$(events)|$(recorded command)|$(recorded exit_code)" 'vet|"test"|3')"
run built-partial 60 BUILT=true BUILD=partial
check "fails where the build left targets out" "$(is "$status" 1)"
check "says how much ran" "$(contains "$out" "$partial left something out: 0 of 3 targets ended")"
check "records the count's exit as the lint's" "$(is "$(events)|$(recorded command)|$(recorded exit_code)" 'vet|"test"|1')"

echo "case: a finding where every test passed"
run finding 60 LINT=finding
check "fails with the lint's exit" "$(is "$status" 1)"
check "counts it" "$(contains "$out" "::error::$complete, 1 of them with a finding or a failure below; 2 validations ran, 1 of them with findings; 1 of the 1 tests of findings that ran passed (exits 1 and 0)")"
check "records the target" "$(is "$(events)|$(recorded exit_code)|$(recorded event_file)|$(recorded failed_targets)" \
  'lint|1|"complete"|[{"configuration": null, "kind": "build_failure", "label": "//a:b", "status": "FAILED_TO_BUILD"}]')"

echo "case: a finding that only a test reads"
run vet 60 VET=failed
check "fails with the lint's exit" "$(is "$status" 3)"
check "counts it" "$(contains "$out" "::error::$complete, 0 of them with a finding or a failure below; 2 validations ran, 0 of them with findings; 0 of the 1 tests of findings that ran passed (exits 0 and 3)")"
check "records the test" "$(is "$(events)|$(recorded exit_code)|$(recorded failed_targets)" \
  'vet|3|[{"configuration": null, "kind": "test_failure", "label": "//a:b", "status": "FAILED"}]')"

echo "case: tests that failed, with and without a finding"
for lint in pass finding; do
  run "tests-$lint" 60 TEST=failed LINT="$lint"
  check "$lint: fails with the tests' exit" "$(is "$status" 3)"
  check "$lint: the lint ran to its end" "$(contains "$out" "$complete")"
  check "$lint: records the tests" "$(is "$(events)|$(recorded command)|$(recorded exit_code)" 'test|"test"|3')"
done

echo "case: a lint that is cut off"
run cut 40 LINT=slow
check "fails" "$(is "$status" 124)"
check "says how much ran" \
  "$(contains "$out" "$partial ran out of time: 2 of 3 targets ended, 0 of them with a finding or a failure below; 1 validations ran, 0 of them with findings; 0 of the 0 tests of findings that ran passed (exits 124 and 124)")"
check "records the time limit" "$(is "$(events)|$(recorded command)|$(recorded termination)" 'lint|"build"|"timed_out"')"

echo "case: tests of findings that are cut off"
run vet-cut 40 VET=slow
check "fails" "$(is "$status" 124)"
check "does not call the lint complete" \
  "$(contains "$out" "$partial ran out of time: 3 of 3 targets ended, 0 of them with a finding or a failure below; 2 validations ran, 0 of them with findings; 0 of the 0 tests of findings that ran passed (exits 0 and 124)")"
check "records the time limit" "$(is "$(events)|$(recorded command)|$(recorded termination)" 'vet|"test"|"timed_out"')"

echo "case: a lint with no time left"
run late 30
check "fails" "$(is "$status" 124)"
check "says that it did not start" "$(contains "$out" '::error::The lint of every package did not start: no target of it is known (exits 124 and 124)')"
check "records that no lint ran" "$(is "$(recorded command)|$(recorded termination)|$(recorded event_file)" 'null|"not_started"|"missing"')"

echo "case: a lint whose server stops"
run crash 60 LINT=crash
check "fails" "$(is "$status" 37)"
check "says how much ran" "$(contains "$out" "$partial lost Bazel's server: 2 of 3 targets ended, 0 of them with a finding or a failure below; an unknown number of validations ran")"
run loading 60 LINT=loading
check "fails before the first target" "$(is "$status" 37)"
check "says that it did not start" "$(contains "$out" '::error::The lint of every package did not start: no target of it is known (exits 37 and 0)')"

echo "case: targets that cannot be named"
run query 60 QUERY=broken
check "fails with the query's exit" "$(is "$status" 7)"
check "lints nothing" "$(is "$(cut -d' ' -f1 "$root/calls" | tr '\n' ' ')" "test build query test ")"
check "says that it did not start" "$(contains "$out" '::error::The lint of every package did not start: no target of it is known (exits 7 and 0)')"
check "records that no lint ran" "$(is "$(recorded command)|$(recorded termination)|$(recorded event_file)" 'null|"not_started"|"missing"')"
run query-cut 40 QUERY=slow
check "a query that is cut off fails" "$(is "$status" 124)"
check "records that no lint ran" "$(is "$(recorded command)|$(recorded termination)" 'null|"not_started"')"
run query-empty 60 QUERY=empty
check "a query that names no target fails" "$(is "$status" 1)"
check "says that it did not start" "$(contains "$out" '::error::The lint of every package did not start: no target of it is known (exits 0 and 0)')"

echo "case: a lint that ends well and leaves targets out"
run partial 60 LINT=partial
check "fails" "$(is "$status" 1)"
check "says how much ran" "$(contains "$out" "$partial left something out: 0 of 3 targets ended")"
check "records the count's exit as the lint's" "$(is "$(recorded command)|$(recorded exit_code)" '"build"|1')"

echo "case: a package that does not compile, and a target that is not analyzed"
run compile 60 LINT=compile
check "fails with Bazel's exit" "$(is "$status" 1)"
check "does not call the lint complete" "$(contains "$out" "$partial left something out: 3 of 3 targets ended, 1 of them with a finding or a failure below; 2 validations ran, 0 of them with findings")"
run unanalyzed 60 LINT=unanalyzed
check "fails with Bazel's exit" "$(is "$status" 1)"
check "does not call the lint complete" "$(contains "$out" "$partial left something out: 2 of 3 targets ended")"

echo "case: no test that reads findings, and none that Bazel names"
run silent 60 VET=silent
check "fails where both commands pass" "$(is "$status" 1)"
check "does not call the lint complete" "$(contains "$out" "$partial left something out: 3 of 3 targets ended, 0 of them with a finding or a failure below; 2 validations ran, 0 of them with findings; 0 of the 0 tests of findings that ran passed (exits 0 and 0)")"
run none 60 VET=none
check "fails with Bazel's exit" "$(is "$status" 4)"
check "says so" "$(contains "$out" "$partial left something out: 3 of 3 targets ended, 0 of them with a finding or a failure below; 2 validations ran, 0 of them with findings; 0 of the 0 tests of findings that ran passed (exits 0 and 4)")"

echo "case: the kinds that the lint of every package leaves out"
# linted <kinds> [directory]: those of the kinds, split by |, that could carry a lint of their own: a kind that
# is none of Bazel's below and that not exactly one of the files here defines, or whose file returns a
# validation or changes a configuration. The aspect that go_srcs puts on its deps counts with it.
linted() {
  local kind files
  for kind in ${1//|/ }; do
    case $kind in filegroup | sh_test | sh_binary | genrule | alias | int_flag) continue ;; esac
    mapfile -t files < <(cd "${2:-$script_dir/../..}" && grep -lE "^$kind = rule\(" "${rule_files[@]}")
    if ((${#files[@]} != 1)); then printf '%s ' "$kind"; continue; fi
    [[ $kind != go_srcs ]] || files+=("$aspect_file")
    if (cd "${2:-$script_dir/../..}" && grep -qE '\b_validation *=|\bcfg = [^"]|\btransition\(' "${files[@]}"); then printf '%s ' "$kind"; fi
  done
}
# fresh_rules: a copy of the files to plant in, as they are.
fresh_rules() {
  local file
  for file in "${rule_files[@]}" "$aspect_file"; do
    mkdir -p "$(dirname "$work/rules/$file")"
    cp -f "$script_dir/../../$file" "$work/rules/$file"
    chmod u+w "$work/rules/$file"
  done
}
rule_files=(bazel/bun/defs.bzl bazel/go/srcs.bzl packages/envoy-client/test-inputs.bzl
  packages/envoy/internal/lint/testsleep/defs.bzl)
aspect_file=bazel/go/inner_archive.bzl
kinds=$(RUNNER_TEMP=$work bash -c 'source "$1"; printf "%s" "$ci_lint_targets"' _ "$script_dir/ci-build-and-test.sh" |
  sed -n "1s/^let unlinted = kind('^(\([a-z_|]*\)) rule\$', .*/\1/p")
check "are read" "$(contains "$kinds" 'filegroup|sh_test|')"
check "carry no lint" "$(is "$(linted "$kinds")" "")"
check "a Go rule would" "$(is "$(linted "$kinds|go_library")" "go_library ")"
fresh_rules
sed -i 's/OutputGroupInfo(go_validation =/OutputGroupInfo(_validation =/' "$work/rules/bazel/go/srcs.bzl"
sed -i 's/cfg = "target"/cfg = _tagged/' "$work/rules/packages/envoy/internal/lint/testsleep/defs.bzl"
check "a rule with a validation or a configuration would" "$(is "$(linted "$kinds" "$work/rules")" "go_srcs _go_sleep_test ")"
fresh_rules
sed -i 's/return \[InnerArchiveInfo(/return [OutputGroupInfo(_validation = depset()), InnerArchiveInfo(/' "$work/rules/$aspect_file"
echo 'bun_build = rule(' >> "$work/rules/packages/envoy-client/test-inputs.bzl"
check "an aspect with a validation and a name defined twice would" "$(is "$(linted "$kinds" "$work/rules")" "go_srcs bun_build ")"

summary "ci-build-and-test.sh"
