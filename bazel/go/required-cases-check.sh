#!/usr/bin/env bash


set -euo pipefail

name=required-cases-check
say() { printf '%s: %s\n' "$name" "$*" >&2; }
usage() {
  say "usage: required-cases-check.sh --name <name> --cases <declaration> --judge <requiredcases> [--refuse-env <variable>]... -- <test log> <test arguments>..."
  exit 2
}

named='' declared='' judge='' refused=()
while [[ $# -gt 0 && $1 != -- ]]; do
  case $1 in
    --name) [[ $# -ge 2 ]] || usage; named=$2 ;;
    --cases) [[ $# -ge 2 ]] || usage; declared=$2 ;;
    --judge) [[ $# -ge 2 ]] || usage; judge=$2 ;;
    --refuse-env) [[ $# -ge 2 && $2 =~ ^[A-Za-z_][A-Za-z0-9_]*$ ]] || usage; refused+=("$2") ;;
    *) usage ;;
  esac
  shift 2
done
[[ -n $named ]] && name=$named
[[ -n $named && -n $declared && -n $judge && $# -ge 2 ]] || usage
shift 2
if [[ ${GO_TEST_WRAP_TESTV:-} != 1 ]]; then
  if [[ -n ${CI:-} ]]; then
    say "GO_TEST_WRAP_TESTV is not 1, so test.xml holds no passed case and the proof cannot be judged; CI runs bazel test with --config=ci, which sets it"
    exit 2
  fi
  say "GO_TEST_WRAP_TESTV is not 1 outside CI, so the proof is not judged; run with --config=ci to judge it"
  exit 0
fi
whole_names='^\^\(([A-Za-z_][A-Za-z0-9_]*(\|[A-Za-z_][A-Za-z0-9_]*)*)\)\$$'
# A tagged test's wrapper gives the inner -test.run <the tag's tests> and exports that selector as
# GO_TEST_TAG_SELECTOR. The check takes that one selector as the tag's selection, not as a filter:
# each required case must be among the tag's tests, and a shard is judged on its tests the tag
# selects. Any other -test.run is a filter.
tag_selector=${GO_TEST_TAG_SELECTOR:-} tagged='' tag_seen=''
if [[ -n $tag_selector ]]; then
  if [[ ! $tag_selector =~ $whole_names ]]; then
    say "GO_TEST_TAG_SELECTOR $tag_selector is not one list of whole test names"
    exit 2
  fi
  tagged=${BASH_REMATCH[1]}
fi
skipped=''
while [[ $# -gt 0 ]]; do
  if [[ -n $tagged && -z $tag_seen && $1 == -test.run && ${2-} == "$tag_selector" ]]; then
    tag_seen=1
    shift 2
    continue
  fi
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
# A check that another script calls with the selector taken out judges the run as it is given.
[[ -n $tag_seen ]] || tagged=''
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
if [[ ! -f $judge || ! -x $judge ]]; then
  say "no requiredcases judge at $judge, the program that reads the report (//bazel/go/internal/requiredcases)"
  exit 2
fi
exec "$judge" "$name" "$declared" "$label" "$report" "$skipped" "$tagged"
