#!/usr/bin/env bash


set -euo pipefail

name=required-cases-check
say() { printf '%s: %s\n' "$name" "$*" >&2; }
usage() {
  say "usage: required-cases-check.sh --name <name> [--cases <declaration>] [--refuse-env <variable>]... [--selected] [--refuse-skips] -- <test log> <test arguments>...; --cases may be left out only with --refuse-skips"
  exit 2
}

named='' declared='' refused=() selected='' refuse_skips=''
while [[ $# -gt 0 && $1 != -- ]]; do
  case $1 in
    --name) [[ $# -ge 2 ]] || usage; named=$2 ;;
    --cases) [[ $# -ge 2 ]] || usage; declared=$2 ;;
    --refuse-env) [[ $# -ge 2 && $2 =~ ^[A-Za-z_][A-Za-z0-9_]*$ ]] || usage; refused+=("$2") ;;
    --selected) selected=1; shift; continue ;;
    --refuse-skips) refuse_skips=1; shift; continue ;;
    *) usage ;;
  esac
  shift 2
done
[[ -n $named ]] && name=$named
[[ -n $named && -n $declared$refuse_skips && $# -ge 2 ]] || usage
shift 2
if [[ ${GO_TEST_WRAP_TESTV:-} != 1 ]]; then
  if [[ -n ${CI:-} ]]; then
    say "GO_TEST_WRAP_TESTV is not 1, so test.xml holds no passed case and the proof cannot be judged; CI runs bazel test with --config=ci, which sets it"
    exit 2
  fi
  say "GO_TEST_WRAP_TESTV is not 1 outside CI, so the proof is not judged; run with --config=ci to judge it"
  exit 0
fi
skipped=''
if [[ -z $selected ]]; then
  whole_names='^\^\(([A-Za-z_][A-Za-z0-9_]*(\|[A-Za-z_][A-Za-z0-9_]*)*)\)\$$'
  while [[ $# -gt 0 ]]; do
    if [[ $1 == -test.skip && -z $skipped && ${2-} =~ $whole_names ]]; then
      skipped=${BASH_REMATCH[1]}
      shift 2
      continue
    fi
    case $1 in
      -test.run | -test.run=* | --test.run | --test.run=* | -test.skip | -test.skip=* | --test.skip | --test.skip=*)
        say "the test ran with $1, a test-name filter, instead of the complete assertions"
        exit 1
        ;;
    esac
    shift
  done
fi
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

python3 - "$name" "$declared" "$label" "$report" "$skipped" "$refuse_skips" <<'PY'
import json
import os
from pathlib import Path
import sys
import xml.etree.ElementTree as ET

name, declared, label, report = sys.argv[1:5]
skipped = set(sys.argv[5].split("|")) - {""}
refuse_skips = bool(sys.argv[6])

def refuse(message, status=2):
    print(f"{name}: {label}: {message}", file=sys.stderr)
    sys.exit(status)

def top_level(case):
    return case.split("/", 1)[0]

declaration_label = label
shard_list = os.getenv("GO_TEST_SHARD_TESTS")
declared_list = os.getenv("GO_TEST_DECLARED_TESTS")
shard_tests = None
if shard_list or declared_list:
    try:
        index = int(os.environ["TEST_SHARD_INDEX"])
        count = int(os.environ["TEST_TOTAL_SHARDS"])
    except (KeyError, ValueError):
        refuse("missing or invalid shard index or count")
    if not shard_list or not declared_list or count < 2 or not 0 <= index < count:
        refuse("invalid shard or missing test inventory")
    if index:
        declaration_label = label.removesuffix(f"_shard_{index + 1}")
        if declaration_label == label:
            refuse(f"target label does not name shard {index + 1}")
    try:
        shard_tests = set(Path(shard_list).read_text().splitlines())
        binary_tests = set(Path(declared_list).read_text().splitlines())
    except OSError as error:
        refuse(f"cannot read the binary's test inventories: {error}")
    if not shard_tests or not shard_tests <= binary_tests:
        refuse("the shard's test list is empty or names tests absent from the binary")

required = json.load(open(declared)).get(declaration_label) if declared else []
if declared and not required:
    print(f"{name}: {declared} names no required case of {declaration_label}", file=sys.stderr)
    sys.exit(2)
if skipped and shard_tests is None:
    refuse("-test.skip needs the binary's test inventory, which only a shard's run lists")
if shard_tests is not None:
    absent = sorted({top_level(case) for case in required} - binary_tests)
    if absent:
        refuse("required tests missing from the binary: " + ", ".join(absent), 1)
    held = sorted(skipped & {top_level(case) for case in required})
    if held:
        refuse("-test.skip names required tests: " + ", ".join(held), 1)
    unknown = sorted(skipped - binary_tests)
    if unknown:
        refuse("-test.skip names tests missing from the binary: " + ", ".join(unknown), 1)
    shard_tests -= skipped
    required = [case for case in required if top_level(case) in shard_tests]
try:
    root = ET.parse(report).getroot()
except (OSError, ET.ParseError) as error:
    print(f"{name}: cannot read rules_go's test.xml {report}: {error}", file=sys.stderr)
    sys.exit(2)
if root.tag != "testsuites":
    print(f"{name}: {report} is not rules_go's testsuites report", file=sys.stderr)
    sys.exit(2)
cases = {}
skips = []
for case in root.iter("testcase"):
    case_name = case.get("name")
    if not case_name or case_name in cases:
        print(f"{name}: {report} has an unnamed or repeated testcase {case_name!r}", file=sys.stderr)
        sys.exit(2)
    cases[case_name] = not any(case.find(tag) is not None for tag in ("failure", "error", "skipped"))
    if case.find("skipped") is not None:
        skips.append(case_name)
if shard_tests is not None:
    observed = {case for case in cases if "/" not in case}
    if observed != shard_tests:
        refuse("test.xml does not match the shard's test list"
               f" (missing: {sorted(shard_tests - observed)}; unexpected: {sorted(observed - shard_tests)})", 1)
failed = sorted(case for case in required if case in cases and not cases[case])
missing = sorted(case for case in required if case not in cases)
if failed:
    print(f"{name}: {label}: required assertions were skipped or failed: " + ", ".join(failed), file=sys.stderr)
if missing:
    print(f"{name}: {label}: missing passing assertions: " + ", ".join(missing), file=sys.stderr)
if refuse_skips and skips:
    print(f"{name}: {label}: skipped cases, which this check refuses: " + ", ".join(sorted(skips)), file=sys.stderr)
if failed or missing or refuse_skips and skips:
    sys.exit(1)
if not declared and not any(cases.values()):
    refuse("test.xml holds no passed case", 1)
held = [f"all {len(required)} required cases passed"] if declared else []
if refuse_skips:
    held.append(f"none of the {len(cases)} reported cases was skipped")
print(f"{name}: {label}: " + ", ".join(held))
PY
