#!/usr/bin/env bash
# packages/envoy/infra/scripts/component-inputs-check.sh
#
# The check the two component-input targets run after their tests pass (`check` of
# //packages/envoy/infra/gcp:gcp_test and //packages/envoy/infra/provider:provider_test;
# bazel/go/defs.bzl runs it): the complete component-input proof that envoy-infra-build's job
# `unit envoy-infra-build/component-inputs` judged through .github/actions/ci-unit-result
# (.github/workflows/ci-job-envoy-infra-go.yaml), taken here over this run of the one target.
# component-inputs.json beside it holds, for each of the two targets, the cases that hold the
# component's assertions, as the proof's declaration in .github/ci/stable-proofs.json named them:
# each must be a testcase of the test.xml rules_go wrote for this run (XML_OUTPUT_FILE), spelt as
# rules_go spells it (a subtest's spaces as underscores), with no failure, error or skip in it.
# As the proof did, it refuses a run that a test-name filter narrowed (a -test.run or -test.skip
# among the test's arguments, or TESTBRIDGE_TEST_ONLY, which --test_filter sets) and a run with
# PRODUCTION_RENDER_OUT set, under which TestProductionRender writes its document rather than
# comparing it.
#
# Usage (the wrapper's call): component-inputs-check.sh <test log> <the arguments the test ran with>...
# TEST_TARGET, which Bazel sets, names the target.
#
# test.xml holds a case that passed or skipped only when rules_go's wrapper ran the test with
# -test.v=test2json, which --config=ci asks for (.bazelrc: test:ci --test_env=GO_TEST_WRAP_TESTV=1).
# Without it the proof cannot be judged: in CI (CI set) that fails the target; elsewhere the check
# says so and passes, as the proof was judged in CI alone.
#
# Exit 0: every required case passed. 1: a refused run, or a required case missing, failed or
# skipped. 2: it could not judge (no report, no TEST_TARGET, a target the declaration does not name).
set -euo pipefail

say() { printf 'component-inputs-check: %s\n' "$*" >&2; }

[[ $# -ge 1 ]] || {
  say "usage: component-inputs-check.sh <test log> <test arguments>..."
  exit 2
}
shift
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
if [[ -n ${PRODUCTION_RENDER_OUT:-} ]]; then
  say "the test ran with PRODUCTION_RENDER_OUT set, which the proof refuses"
  exit 1
fi
label=${TEST_TARGET:?Bazel sets TEST_TARGET to the label it tests}
label=${label#@@}
label=${label#@}
report=${XML_OUTPUT_FILE:?Bazel sets XML_OUTPUT_FILE to the report rules_go writes}
declared="$TEST_SRCDIR/_main/packages/envoy/infra/scripts/component-inputs.json"

python3 - "$declared" "$label" "$report" <<'PY'
import json
import sys
import xml.etree.ElementTree as ET

declared, label, report = sys.argv[1:4]
required = json.load(open(declared)).get(label)
if not required:
    print(f"component-inputs-check: {declared} names no required case of {label}", file=sys.stderr)
    sys.exit(2)
try:
    root = ET.parse(report).getroot()
except (OSError, ET.ParseError) as error:
    print(f"component-inputs-check: cannot read rules_go's test.xml {report}: {error}", file=sys.stderr)
    sys.exit(2)
if root.tag != "testsuites":
    print(f"component-inputs-check: {report} is not rules_go's testsuites report", file=sys.stderr)
    sys.exit(2)
cases = {}
for case in root.iter("testcase"):
    name = case.get("name")
    if not name or name in cases:
        print(f"component-inputs-check: {report} has an unnamed or repeated testcase {name!r}", file=sys.stderr)
        sys.exit(2)
    cases[name] = not any(case.find(tag) is not None for tag in ("failure", "error", "skipped"))
failed = sorted(name for name in required if name in cases and not cases[name])
missing = sorted(name for name in required if name not in cases)
if failed:
    print(f"component-inputs-check: {label}: required assertions were skipped or failed: " + ", ".join(failed), file=sys.stderr)
if missing:
    print(f"component-inputs-check: {label}: missing passing assertions: " + ", ".join(missing), file=sys.stderr)
if failed or missing:
    sys.exit(1)
print(f"component-inputs-check: {label}: all {len(required)} required cases passed")
PY
