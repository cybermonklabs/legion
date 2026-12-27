#!/usr/bin/env bash
# Tests for the lint of every package in `ci-build-and-test.sh`: what it returns after a build and test
# that passed or failed, what it says of a pass that was cut off, lost its server or never started, and
# which of the commands the failed-target record describes.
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
kind = "lint" if "--output_groups=_validation" in args else args[0]
mode = os.environ.get(kind.upper(), "pass")
with open(os.environ["CALLS"], "a") as calls:
    calls.write(" ".join(args) + "\n")
out = open(passed["--build_event_json_file"], "w")


def event(name, key, **held):
    out.write(json.dumps({"id": {name: key}, **held}) + "\n")
    out.flush()


def finish(code, name, ran):
    event("buildFinished", {}, finished={"exitCode": {"name": name, "code": code}})
    event("buildMetrics", {}, lastMessage=True, buildMetrics={"actionSummary": {"actionData": [
        {"mnemonic": "RunNogo", "actionsExecuted": "9"}, {"mnemonic": "ValidateNogo", "actionsExecuted": str(ran)}]}})
    sys.exit(code)


event("started", {}, started={"command": args[0]})
if mode == "loading":
    sys.exit(37)
labels = ["//a:a", "//a:b", "//a:arm"]
event("pattern", {"pattern": ["//..."]}, children=[{"targetConfigured": {"label": label}} for label in labels])
if mode == "partial":
    finish(0, "SUCCESS", 0)
event("targetCompleted", {"label": "//a:arm"}, aborted={"reason": "SKIPPED"})
event("targetCompleted", {"label": "//a:a"}, completed={"success": True})
if mode == "slow":
    signal.signal(signal.SIGTERM, lambda *_: finish(8, "INTERRUPTED", 1))
    time.sleep(60)
if mode == "crash":
    out.write('{"id":{"targetComp')
    out.flush()
    sys.exit(37)
if mode == "finding":
    event("actionCompleted", {"label": "//a:b"}, action={"type": "ValidateNogo", "exitCode": 1})
event("targetCompleted", {"label": "//a:b"}, completed={"success": mode != "finding"})
if args[0] == "test":
    event("testSummary", {"label": "//a:b"}, testSummary={"overallStatus": "FAILED" if mode == "failed" else "PASSED"})
if mode == "pass":
    finish(0, "SUCCESS", 2)
finish(*(3, "TESTS_FAILED") if mode == "failed" else (1, "BUILD_FAILURE"), 2)
PY
chmod +x "$work/bin/bazel"

# run <name> <seconds> <variable>...: the build, the tests and the lint of one job, which has that many
# seconds, and then its record. `status` is the step's exit, `out` what it printed.
run() {
  local name=$1 seconds=$2
  shift 2
  root=$work/$name
  mkdir -p "$root"
  status=0
  # shellcheck disable=SC2016 # the shell below expands these
  out=$(env PATH="$work/bin:$PATH" RUNNER_TEMP="$root" BEP_DIR="$root/bep" CALLS="$root/calls" \
    TESTED_SHA=aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa "$@" bash -c '
    set -euo pipefail
    source "$1"
    ci_bazel_prepare "$2"
    bazel() { ci_bazel_run "$@"; }
    status=0
    bazel build --jobs=1 "--build_event_json_file=$BEP_DIR/build.json" || status=$?
    if [[ $status == 0 ]]; then bazel test --jobs=1 "--build_event_json_file=$BEP_DIR/bep.json" || status=$?; fi
    ci_lint_every_package "$status" --jobs=1 || status=$?
    exit "$status"' _ "$script_dir/ci-build-and-test.sh" "$seconds" 2>&1) || status=$?
  env RUNNER_TEMP="$root" BEP_DIR="$root/bep" TESTED_SHA=aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa \
    bash "$script_dir/ci-build-and-test.sh" record producer run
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
  "$(contains "$out" "$complete, 0 of them with a finding or a failure below; 2 validations ran, 0 of them with findings; 1 of 1 tests of findings passed (exit 0)")"
check "runs the validations of every package and the tests of findings" \
  "$(contains "$(sed -n 3p "$root/calls")" 'test --jobs=1 //... --build_tag_filters=-manual --test_tag_filters=lint-findings --run_validations --output_groups=_validation')"
check "records the tests before it" "$(is "$(recorded command)|$(recorded tests_judged)|$(recorded failed_targets)" '"test"|1|[]')"

echo "case: a finding where every test passed"
run finding 60 LINT=finding
check "fails with the lint's exit" "$(is "$status" 1)"
check "counts it" "$(contains "$out" "::error::$complete, 1 of them with a finding or a failure below; 2 validations ran, 1 of them with findings; 1 of 1 tests of findings passed (exit 1)")"
check "records the target" "$(is "$(recorded exit_code)|$(recorded event_file)|$(recorded failed_targets)" \
  '1|"complete"|[{"configuration": null, "kind": "build_failure", "label": "//a:b", "status": "FAILED_TO_BUILD"}]')"

echo "case: a finding that only a test reads"
run vet 60 LINT=failed
check "fails with the lint's exit" "$(is "$status" 3)"
check "counts it" "$(contains "$out" "::error::$complete, 0 of them with a finding or a failure below; 2 validations ran, 0 of them with findings; 0 of 1 tests of findings passed (exit 3)")"
check "records the test" "$(is "$(recorded exit_code)|$(recorded failed_targets)" \
  '3|[{"configuration": null, "kind": "test_failure", "label": "//a:b", "status": "FAILED"}]')"

echo "case: tests that failed, with and without a finding"
for lint in pass finding; do
  run "tests-$lint" 60 TEST=failed LINT="$lint"
  check "$lint: fails with the tests' exit" "$(is "$status" 3)"
  check "$lint: the lint ran to its end" "$(contains "$out" "$complete")"
  check "$lint: records the tests" "$(is "$(recorded command)|$(recorded exit_code)" '"test"|3')"
done

echo "case: a build that failed"
run build 60 BUILD=finding
check "fails with the build's exit" "$(is "$status" 1)"
check "the lint ran to its end" "$(contains "$out" "$complete")"
check "runs no test" "$(is "$(wc -l < "$root/calls")" 2)"
check "records the build" "$(is "$(recorded command)|$(recorded exit_code)" '"build"|1')"

echo "case: a lint that is cut off"
run cut 36 LINT=slow
check "fails" "$(is "$status" 124)"
check "says how much ran" \
  "$(contains "$out" "$partial ran out of time: 2 of 3 targets ended, 0 of them with a finding or a failure below; 1 validations ran, 0 of them with findings; 0 of 0 tests of findings passed (exit 124)")"
check "records the time limit" "$(is "$(recorded command)|$(recorded termination)" '"test"|"timed_out"')"

echo "case: a lint with no time left"
run late 30
check "fails" "$(is "$status" 124)"
check "says that it did not start" "$(contains "$out" '::error::The lint of every package did not start: no target of it is known (exit 124)')"
check "records the time limit" "$(is "$(recorded command)|$(recorded termination)" 'null|"timed_out"')"

echo "case: a lint whose server stops"
run crash 60 LINT=crash
check "fails" "$(is "$status" 37)"
check "says how much ran" "$(contains "$out" "$partial lost Bazel's server: 2 of 3 targets ended, 0 of them with a finding or a failure below; an unknown number of validations ran")"
run loading 60 LINT=loading
check "fails before the first target" "$(is "$status" 37)"
check "says that it did not start" "$(contains "$out" '::error::The lint of every package did not start: no target of it is known (exit 37)')"

echo "case: a lint that ends well and leaves targets out"
run partial 60 LINT=partial
check "fails" "$(is "$status" 1)"
check "says how much ran" "$(contains "$out" "$partial left targets out: 0 of 3 targets ended")"

summary "ci-build-and-test.sh"
