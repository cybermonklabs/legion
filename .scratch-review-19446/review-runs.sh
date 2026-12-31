#!/usr/bin/env bash
# Scratch only (review of cybermonklabs/legion #19446, INFRA-10310): not for merge.
# Phase review: d72d616b plus review probe tests appended to carry_test.go.
# Phase mutantpr: d72d616b with the closure cut to one pass, the PR's own tests only.
# Phase mutantreview: the same mutant plus the review probe tests.
set -uo pipefail
if [[ -z ${REVIEW_RUNS_COPY:-} ]]; then
  copy=$RUNNER_TEMP/review-runs
  mkdir -p "$copy"
  cp .scratch-review-19446/* "$copy/"
  REVIEW_RUNS_COPY=$copy exec bash "$copy/review-runs.sh" "$@"
fi
here=$REVIEW_RUNS_COPY
unit=//packages/daemon/cmd/migration-rollback-check:migration-rollback-check_test
tip=d72d616bbde1755a3a6393656d3d47479f0f46e0
pkg=packages/daemon/cmd/migration-rollback-check
bindir=$RUNNER_TEMP/scratch-bin
mkdir -p "$bindir"
# shellcheck source=/dev/null
source .github/scripts/ci-tools.sh
ci_tools_fetch bazel "$bindir/bazel" || exit 70
chmod 755 "$bindir/bazel"
export PATH=$bindir:$PATH
/work/bin/rt-npm-cache bun install --frozen-lockfile --ignore-scripts || exit 70
echo "SCRATCH head=$(git rev-parse HEAD) parent=$(git rev-parse HEAD^)"

cases() {
  python3 -I - "$1" <<'PY'
import sys, xml.etree.ElementTree as ET
path = sys.argv[1]
try:
    root = ET.parse(path).getroot()
except Exception as error:
    print(f"CASES UNKNOWN: {path}: {error}")
    raise SystemExit(0)
cases = list(root.iter("testcase"))
failed = [c.get("name") for c in cases if c.find("failure") is not None or c.find("error") is not None]
review = [c.get("name") for c in cases if c.get("name", "").startswith("TestReview")]
print(f"CASES {len(cases)} cases, {len(failed)} failed, {len(review)} review cases")
for name in failed:
    print(f"CASE FAILED {name}")
for c in cases:
    if c.get("name", "").startswith("TestReview"):
        state = "FAILED" if (c.find("failure") is not None or c.find("error") is not None) else "passed"
        print(f"REVIEW CASE {state} {c.get('name')}")
PY
}

testlogs() {
  printf '%s/%s/migration-rollback-check_test/test.xml' "$(bazel info bazel-testlogs 2>/dev/null)" "$pkg"
}

phase() {
  local name=$1 mutant=$2 probes=$3
  git checkout -q --detach "$tip" || { echo "PHASE $name: cannot check out $tip"; exit 1; }
  git checkout -- packages
  if [[ $mutant == yes ]]; then
    git apply "$here/single-pass.patch" || { echo "PHASE $name: the mutant did not apply"; exit 1; }
  fi
  if [[ $probes == yes ]]; then
    cat "$here/review_tests.go.txt" >>"$pkg/carry_test.go"
  fi
  echo "PHASE $name (mutant=$mutant probes=$probes) diff stat:"
  git diff --stat -- packages
  git diff -- "$pkg/carry.go"
  echo "PHASE $name begin $(date -u +%FT%TZ)"
  bazel test --config=ci --nocache_test_results --test_output=all "--build_metadata=COMMIT_SHA=$tip" "$unit" --test_filter='^TestReview|^TestARecord' 2>&1 | grep -E 'REVIEW|^(---|===|PASS|FAIL|ok)|carry_test.go:[0-9]+'
  local status=${PIPESTATUS[0]}
  echo "PHASE $name filtered end $(date -u +%FT%TZ) exit=$status"
  cases "$(testlogs)"
  bazel test --config=ci --nocache_test_results --test_output=errors "--build_metadata=COMMIT_SHA=$tip" "$unit"
  local full=$?
  echo "PHASE $name full end $(date -u +%FT%TZ) exit=$full"
  cases "$(testlogs)"
  git checkout -- packages
  if git diff --quiet -- packages; then
    echo "PHASE $name reset: the tree matches $tip"
  else
    echo "PHASE $name reset: the tree still differs"
    exit 1
  fi
  eval "status_$name=$full"
}

phase review no yes
phase mutantpr yes no
phase mutantreview yes yes
echo "VERDICT review=$status_review mutantpr=$status_mutantpr mutantreview=$status_mutantreview"
