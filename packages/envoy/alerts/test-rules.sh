#!/usr/bin/env bash
# test-rules.sh: every check of the alert rules (packages/envoy/alerts/README.md, "Running the
# checks"), from any directory:
#
#   bash packages/envoy/alerts/test-rules.sh
#
# 1. The committed render, delivery.rules.rendered.yaml, is a fresh render of delivery.rules.yaml
#    (TestTheCommittedRenderIsAFreshRender, in the envoy module). The script writes no render: a
#    rules file changed without its render fails here.
# 2. The check module's four tests, by name, with GOWORK=off, since no go.work lists the module.
# 3. promtool check rules on the committed render, and promtool test rules on
#    delivery.rules.test.yaml, from this directory.
#
# Under Bazel, PROMTOOL_RUNFILE names the runfile of the promtool row's release, which
# //packages/envoy/alerts:test_rules takes as data (MODULE.bazel's promtool_linux_amd64), and the
# script runs that promtool, refusing it if it answers another version than PROMTOOL_VERSION, and
# fetches nothing. Otherwise it runs the promtool on PATH where that promtool answers exactly
# PROMTOOL_VERSION, or else fetches the release archive into a directory of its own under TMPDIR,
# checks the archive's SHA-256 against PROMTOOL_SHA256 before it takes anything out of it, runs the
# promtool inside, and removes that directory when it ends. That archive is built for linux-amd64,
# so on any other machine the script needs the pinned promtool on PATH. It needs go, and curl,
# sha256sum and tar where it fetches.
set -euo pipefail

# The promtool release the rule tests run under, and the SHA-256 of its linux-amd64 archive. The
# promtool row of .github/ci-tools.yaml, from which Bazel fetches the promtool CI runs, carries the
# same version and digest, and .github/scripts/check-ci-tools.sh refuses the two apart, so a raise
# moves these two lines and that row (its version, digest and URLs) in one commit, with the check
# module's parser.
PROMTOOL_VERSION=3.16.0
PROMTOOL_SHA256=68727009472a2c02e1ff7f062fd5b3e637285bffc8fc2d340c76fb449d6e0f34

# The check module's tests, each by name, so the script runs no package pattern.
CHECKS='^(TestEveryRuleNamesOnlyServedSeriesAndItsThresholdAsAParameter|TestEveryRuleAggregatesAwayTargetLabels|TestEveryRuleHasARuleTestThatFiresAndOneThatDoesNot|TestThePromQLParserIsTheReleaseOfThePromtoolRow)$'

die() {
  echo "test-rules.sh: $*" >&2
  exit 1
}

alerts=$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd)
envoy=$(dirname -- "$alerts")

command -v go >/dev/null || die "needs go on PATH"

# The promtool that runs: Bazel's, where PROMTOOL_RUNFILE names it; else the one on PATH where its
# first line names PROMTOOL_VERSION; else the pinned archive's, fetched and checked here.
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
fi
if [ -z "$promtool" ]; then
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
fi

echo "test-rules.sh: the committed render is a fresh render"
go -C "$envoy" test -count=1 -run '^TestTheCommittedRenderIsAFreshRender$' ./alertrules/

echo "test-rules.sh: the check module's four tests"
GOWORK=off go -C "$alerts/check" test -count=1 -run "$CHECKS" .

echo "test-rules.sh: promtool check rules and promtool test rules"
(cd -- "$alerts" && "$promtool" check rules delivery.rules.rendered.yaml && "$promtool" test rules delivery.rules.test.yaml)
