#!/usr/bin/env bash
set -euo pipefail

PROMTOOL_VERSION=3.16.0
PROMTOOL_SHA256=68727009472a2c02e1ff7f062fd5b3e637285bffc8fc2d340c76fb449d6e0f34

CHECKS='^(TestEveryRuleNamesOnlyServedSeriesAndItsThresholdAsAParameter|TestEveryRuleAggregatesAwayTargetLabels|TestEveryRuleHasARuleTestThatFiresAndOneThatDoesNot|TestThePromQLParserIsTheReleaseOfThePromtoolRow|TestEveryJoinOnAnAbsenceMatchesOnAnEmptyLabelList|TestEveryCatchupSelectorUsesExactStackMatchersAndAbsenceUsesItsDeployment|TestEveryIncreaseACatchupRuleReadsIsServedAtZeroFromTheStart|TestTheAggregationCheckRefusesAJoinedComparisonThatKeepsPod|TestTheAggregationCheckExemptsOnlyTheSessionHoldRuleThatCarriesTheField|TestTheOneProgramCheckAppliesToEveryRuleWithoutTheField|TestTheOneProgramCheckUsesTheOwnerField|TestTheSeriesCheckUsesOnlyTheOwnersDeclaredSources|TestTheAbsenceJoinCheckReadsNestedOperandsAndIgnoresScalars|TestTheStackCheckRequiresExactSelectorsAndTheCatchupDeployment|TestTheStartCheckNamesAnIncreaseWithNoMatchingStartSample|TestEveryCatchupRuleHasARunbookHeading|TestTheReadMissRunbookNamesARefusedItemByItsLogLine|TestTheScriptRunsEveryTestOfThisModule)$'

die() {
  echo "test-rules.sh: $*" >&2
  exit 1
}

manual_promtool() {
  if command -v promtool >/dev/null; then
    answered=$(promtool --version 2>/dev/null || true)
    if [[ $answered == "promtool, version $PROMTOOL_VERSION "* ]]; then
      promtool=$(command -v promtool)
      case "$promtool" in
        /*) ;;
        *) promtool=$PWD/$promtool ;;
      esac
      return
    fi
  fi

  [ "$(uname -s)/$(uname -m)" = Linux/x86_64 ] ||
    die "the pinned archive is built for linux-amd64, and this machine is $(uname -s)/$(uname -m): put promtool $PROMTOOL_VERSION on PATH"
  for tool in curl sha256sum tar; do
    command -v "$tool" >/dev/null || die "needs $tool on PATH to fetch promtool $PROMTOOL_VERSION, or that promtool on PATH"
  done
  work=$(mktemp -d "${TMPDIR:-/tmp}/test-rules.XXXXXX")
  case "$work" in
    /*) ;;
    *) work=$PWD/$work ;;
  esac
  trap 'rm -rf -- "$work"' EXIT
  url=https://github.com/prometheus/prometheus/releases/download/v$PROMTOOL_VERSION/prometheus-$PROMTOOL_VERSION.linux-amd64.tar.gz
  echo "test-rules.sh: fetching $url into $work"
  curl --fail --silent --show-error --location --max-time 300 -o "$work/p.tgz" "$url" ||
    die "could not fetch $url"
  (cd -- "$work" && printf '%s  p.tgz\n' "$PROMTOOL_SHA256" | sha256sum -c -) ||
    die "$url is not the archive PROMTOOL_SHA256 pins; refusing it"
  tar -xzf "$work/p.tgz" -C "$work" "prometheus-$PROMTOOL_VERSION.linux-amd64/promtool"
  promtool=$work/prometheus-$PROMTOOL_VERSION.linux-amd64/promtool
}

if [ "${1:-}" = --bazel ]; then
  runfiles=${TEST_SRCDIR:?"Bazel must provide the runfiles root"}
  alerts=$runfiles/_main/packages/envoy/alerts
  promtool=$runfiles/${PROMTOOL_RUNFILE:?"Bazel must provide the promtool runfile"}
  check=$runfiles/${RULES_CHECK_RUNFILE:?"Bazel must provide the expression check binary"}
  [ -x "$check" ] || die "RULES_CHECK_RUNFILE names $check, which is no executable file"
else
  alerts=$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd)
  command -v go >/dev/null || die "needs go on PATH"
  manual_promtool
fi

[ -x "$promtool" ] || die "$promtool is no executable file"
answered=$("$promtool" --version 2>/dev/null || true)
first=${answered%%$'\n'*}
[[ $answered == "promtool, version $PROMTOOL_VERSION "* ]] ||
  die "$promtool answers '$first', not promtool $PROMTOOL_VERSION: the promtool row of .github/ci-tools.yaml and PROMTOOL_VERSION move together"
echo "test-rules.sh: running $promtool, which answers version $PROMTOOL_VERSION"

if [ "${1:-}" = --bazel ]; then
  echo "test-rules.sh: the check module's tests"
  (cd -- "$alerts/check" && "$check" -test.v -test.run "$CHECKS")
else
  echo "test-rules.sh: the committed renders are fresh renders"
  go -C "$(dirname -- "$alerts")" test -count=1 -run '^TestTheCommittedRenderIsAFreshRender$' ./alertrules/

  echo "test-rules.sh: the check module's tests"
  GOWORK=off go -C "$alerts/check" test -count=1 -run "$CHECKS" .
fi

echo "test-rules.sh: promtool check rules and promtool test rules"
(cd -- "$alerts" && "$promtool" check rules delivery.rules.rendered.yaml delivery.rules.test-stack.yaml && "$promtool" test rules delivery.rules.test.yaml)
