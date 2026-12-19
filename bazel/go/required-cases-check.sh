#!/usr/bin/env bash
# bazel/go/required-cases-check.sh
#
# The check (bazel/go/defs.bzl, `check`) a Go test runs after its tests pass to hold the cases a
# declaration requires of it, taken over this run of the one target. A required_cases_check target
# (bazel/go/required_cases.bzl) runs it with its name, its declaration and the variables it refuses.
# The declaration is a JSON object that maps each target's label to its required cases: each must be
# a testcase of the test.xml rules_go wrote for this run (XML_OUTPUT_FILE), spelt as rules_go spells
# it (a subtest's spaces as underscores), with no failure, error or skip in it. So a required case
# that was renamed, removed, skipped or failed fails the target.
# It refuses a run that a test-name filter narrowed (a -test.run or -test.skip among the test's
# arguments, or TESTBRIDGE_TEST_ONLY, which --test_filter sets), and a run with a variable it
# refuses (--refuse-env) set.
#
# Usage (the check target's call):
#   required-cases-check.sh --name <name> --cases <declaration> [--refuse-env <variable>]... \
#     -- <test log> <the arguments the test ran with>...
# <name> begins each line it writes. TEST_TARGET, which Bazel sets, names the target.
#
# test.xml holds a case that passed or skipped only when rules_go's wrapper ran the test with
# -test.v=test2json, which --config=ci asks for (bazel/rc/ci.bazelrc: test:ci --test_env=GO_TEST_WRAP_TESTV=1).
# Without it the proof cannot be judged: in CI (CI set) that fails the target; elsewhere the check
# says so and passes, as the proof was judged in CI alone.
#
# Exit 0: every required case passed. 1: a refused run, or a required case missing, failed or
# skipped. 2: it could not judge (no report, no TEST_TARGET, a target the declaration does not name).
set -euo pipefail

name=required-cases-check
say() { printf '%s: %s\n' "$name" "$*" >&2; }
usage() {
  say "usage: required-cases-check.sh --name <name> --cases <declaration> [--refuse-env <variable>]... -- <test log> <test arguments>..."
  exit 2
}

named='' declared='' refused=()
while [[ $# -gt 0 && $1 != -- ]]; do
  case $1 in
    --name) [[ $# -ge 2 ]] || usage; named=$2 ;;
    --cases) [[ $# -ge 2 ]] || usage; declared=$2 ;;
    --refuse-env) [[ $# -ge 2 && $2 =~ ^[A-Za-z_][A-Za-z0-9_]*$ ]] || usage; refused+=("$2") ;;
    *) usage ;;
  esac
  shift 2
done
[[ -n $named ]] && name=$named
[[ -n $named && -n $declared && $# -ge 2 ]] || usage
shift 2
if [[ ${GO_TEST_WRAP_TESTV:-} != 1 ]]; then
  if [[ -n ${CI:-} ]]; then
    say "GO_TEST_WRAP_TESTV is not 1, so test.xml holds no passed case and the proof cannot be judged; CI runs bazel test with --config=ci, which sets it"
    exit 2
  fi
  say "GO_TEST_WRAP_TESTV is not 1 outside CI, so the proof is not judged; run with --config=ci to judge it"
  exit 0
fi
for argument in "$@"; do
  case $argument in
    -test.run | -test.run=* | --test.run | --test.run=* | -test.skip | -test.skip=* | --test.skip | --test.skip=*)
      say "the test ran with $argument, a test-name filter, instead of the complete assertions"
      exit 1
      ;;
  esac
done
if [[ -n ${TESTBRIDGE_TEST_ONLY:-} ]]; then
  say "the test ran with TESTBRIDGE_TEST_ONLY=$TESTBRIDGE_TEST_ONLY (--test_filter), a test-name filter, instead of the complete assertions"
  exit 1
fi
for variable in "${refused[@]}"; do
  if [[ -n ${!variable:-} ]]; then
    say "the test ran with $variable set, which the proof refuses"
    exit 1
  fi
done
label=${TEST_TARGET:?Bazel sets TEST_TARGET to the label it tests}
label=${label#@@}
label=${label#@}
report=${XML_OUTPUT_FILE:?Bazel sets XML_OUTPUT_FILE to the report rules_go writes}

python3 - "$name" "$declared" "$label" "$report" <<'PY'
import json
import sys
import xml.etree.ElementTree as ET

name, declared, label, report = sys.argv[1:5]
required = json.load(open(declared)).get(label)
if not required:
    print(f"{name}: {declared} names no required case of {label}", file=sys.stderr)
    sys.exit(2)
try:
    root = ET.parse(report).getroot()
except (OSError, ET.ParseError) as error:
    print(f"{name}: cannot read rules_go's test.xml {report}: {error}", file=sys.stderr)
    sys.exit(2)
if root.tag != "testsuites":
    print(f"{name}: {report} is not rules_go's testsuites report", file=sys.stderr)
    sys.exit(2)
cases = {}
for case in root.iter("testcase"):
    case_name = case.get("name")
    if not case_name or case_name in cases:
        print(f"{name}: {report} has an unnamed or repeated testcase {case_name!r}", file=sys.stderr)
        sys.exit(2)
    cases[case_name] = not any(case.find(tag) is not None for tag in ("failure", "error", "skipped"))
failed = sorted(case for case in required if case in cases and not cases[case])
missing = sorted(case for case in required if case not in cases)
if failed:
    print(f"{name}: {label}: required assertions were skipped or failed: " + ", ".join(failed), file=sys.stderr)
if missing:
    print(f"{name}: {label}: missing passing assertions: " + ", ".join(missing), file=sys.stderr)
if failed or missing:
    sys.exit(1)
print(f"{name}: {label}: all {len(required)} required cases passed")
PY
