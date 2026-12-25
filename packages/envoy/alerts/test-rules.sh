#!/usr/bin/env bash
set -euo pipefail

PROMTOOL_VERSION=3.16.0
PROMTOOL_SHA256=68727009472a2c02e1ff7f062fd5b3e637285bffc8fc2d340c76fb449d6e0f34

CHECKS='^(TestEveryRuleNamesOnlyServedSeriesAndItsThresholdAsAParameter|TestEveryRuleAggregatesAwayTargetLabels|TestEveryRuleHasARuleTestThatFiresAndOneThatDoesNot|TestEveryRuleTestGroupRunsInOnePart|TestThePromQLParserIsTheReleaseOfThePromtoolRow)$'

USAGE='usage: test-rules.sh [--checks] [--targets <part>,<part>...] [--part <part>]...
  --checks   the committed render and lag groups, the check module'"'"'s tests and promtool check rules
  --targets  the parts that Bazel targets run, which must be the parts of rule-test-parts.txt
  --part     promtool test rules on the groups of one part of rule-test-parts.txt
With no argument it runs the checks and every group of delivery.rules.test.yaml and
delivery.rules.test-horizon.yaml.'

die() {
  echo "test-rules.sh: $*" >&2
  exit 1
}

alerts=$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd)
envoy=$(dirname -- "$alerts")

checks=false
every=false
targets=""
parts=()
[ $# -gt 0 ] || { checks=true; every=true; }
while [ $# -gt 0 ]; do
  case "$1" in
    --checks) checks=true; shift ;;
    --targets) [ $# -ge 2 ] || die "$USAGE"; targets=$2; shift 2 ;;
    --part) [ $# -ge 2 ] || die "$USAGE"; parts+=("$2"); shift 2 ;;
    *) die "$USAGE" ;;
  esac
done

declare -A files runs
names=()
while IFS= read -r line; do
  case "$line" in '' | '#'*) continue ;; esac
  name=${line%% *}
  rest=${line#* }
  names+=("$name")
  files[$name]=${rest%% *}
  runs[$name]=${rest#* }
done <"$alerts/rule-test-parts.txt"
for part in "${parts[@]}"; do
  [ -n "${runs[$part]+set}" ] || die "no part $part in rule-test-parts.txt, whose parts are ${names[*]}"
done
if [ -n "$targets" ]; then
  listed=$(printf '%s\n' "${names[@]}" | sort | tr '\n' ' ')
  built=$(tr ',' '\n' <<<"$targets" | sort | tr '\n' ' ')
  [ "$listed" = "$built" ] ||
    die "Bazel targets run the parts $built, and rule-test-parts.txt names the parts $listed: give each part one target (BUILD.bazel's RULE_TEST_PARTS)"
fi

promtool=""
if [ -n "${PROMTOOL_RUNFILE:-}" ]; then
  promtool=${TEST_SRCDIR:?"PROMTOOL_RUNFILE names a runfile, and TEST_SRCDIR, the runfiles' root, is unset"}/$PROMTOOL_RUNFILE
  [ -x "$promtool" ] || die "PROMTOOL_RUNFILE names $promtool, which is no executable file"
  answered=$("$promtool" --version 2>/dev/null || true)
  first=${answered%%$'\n'*}
  [[ $answered == "promtool, version $PROMTOOL_VERSION "* ]] ||
    die "$promtool answers '$first', not promtool $PROMTOOL_VERSION: the promtool row of .github/ci-tools.yaml and PROMTOOL_VERSION move together"
  echo "test-rules.sh: running $promtool, the promtool row's release, which answers version $PROMTOOL_VERSION"
elif command -v promtool >/dev/null; then
  answered=$(promtool --version 2>/dev/null || true)
  if [[ $answered == "promtool, version $PROMTOOL_VERSION "* ]]; then
    promtool=$(command -v promtool)
    case "$promtool" in
      /*) ;;
      *) promtool=$PWD/$promtool ;;
    esac
    echo "test-rules.sh: running $promtool, which answers version $PROMTOOL_VERSION"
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

if $checks; then
  command -v go >/dev/null || die "the checks need go on PATH"
  echo "test-rules.sh: the committed renders and envoy_marks_fanout_lag's groups are fresh generations"
  go -C "$envoy" test -count=1 -run '^(TestTheCommittedRenderIsAFreshRender|TestTheLagRuleTestsAreAFreshGeneration)$' ./alertrules/

  echo "test-rules.sh: the check module's five tests"
  GOWORK=off go -C "$alerts/check" test -count=1 -run "$CHECKS" .

  echo "test-rules.sh: promtool check rules"
  (cd -- "$alerts" && "$promtool" check rules delivery.rules.rendered.yaml delivery.rules.test-stack.yaml)
fi

if $every; then
  echo "test-rules.sh: promtool test rules, every group"
  (cd -- "$alerts" && "$promtool" test rules delivery.rules.test.yaml delivery.rules.test-horizon.yaml)
fi
for part in "${parts[@]}"; do
  echo "test-rules.sh: promtool test rules, part $part of ${files[$part]}: --run '${runs[$part]}'"
  (cd -- "$alerts" && "$promtool" test rules --run "${runs[$part]}" "${files[$part]}")
done
