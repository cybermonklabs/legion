#!/usr/bin/env bash
# Scratch only (INFRA-10310). legion #22203 at fba084cf: run23's phase g again, as the unit target
# timed out there while four targets ran at once. g1: the unit target alone. g1t: only when g1 timed
# out, the unit target again with --test_timeout=300, to read its test results and times. g2: the
# other three targets.
set -uo pipefail
if [[ -z ${RUNS24_COPY:-} ]]; then
  copy=$RUNNER_TEMP/runs24
  mkdir -p "$copy"
  cp .scratch-infra-10310/runs24.sh "$copy/"
  RUNS24_COPY=$copy exec bash "$copy/runs24.sh" "$@"
fi
unit=//packages/daemon/cmd/migration-rollback-check:migration-rollback-check_test
three=(//:release_check_daemon_rollback_test //scripts:bun_test_semantic_line_breaks_guides //:gazelle_test)
dir=packages/daemon/cmd/migration-rollback-check
head=fba084cf6962ebe19572bdf84cb2b5e5ef5fc3da
bindir=$RUNNER_TEMP/scratch-bin
mkdir -p "$bindir"
export PATH=$bindir:$PATH
# shellcheck source=/dev/null
source .github/scripts/ci-tools.sh
ci_tools_fetch bazel "$bindir/bazel" || exit 70
chmod 755 "$bindir/bazel"
/work/bin/rt-npm-cache bun install --frozen-lockfile --ignore-scripts || exit 70
echo "SCRATCH head=$(git rev-parse HEAD) parents=$(git log -1 --format=%P)"

TX=TestATransactionStatementRefusesWithNoFindingARecordCanList
TOWN=TestADropOrRenameOfTheMigrationsOwnTemporaryRelationPasses
TB=TestADropOfTheMigrationsTemporaryTableBesideAPublicTableRefusesForThePublicTableAlone
GUARD="$TX=6 $TOWN=16 $TB=3"
echo "PREDICTION g1 (#22203 at $head, the unit target alone): exit 0; no failed testcase; 912 testcases"
echo "PREDICTION g2 (the other three targets): exit 0"

cases() {
  python3 -I - "$1" "$2" "$3" <<'PY'
import sys, xml.etree.ElementTree as ET
path, name, guard = sys.argv[1], sys.argv[2], sys.argv[3]
try:
    root = ET.parse(path).getroot()
except Exception as error:
    print(f"CASES {name} UNKNOWN: {path}: {error}")
    raise SystemExit(0)
cases = list(root.iter("testcase"))
failed = {c.get("name") for c in cases if c.find("failure") is not None or c.find("error") is not None}
print(f"CASES {name} {len(cases)} cases, {len(failed)} failed")
for case in sorted(failed):
    print(f"CASE {name} FAILED {case}")
suites = list(root.iter("testsuite"))
print(f"CASES {name} testsuite time " + ", ".join(s.get("time", "?") for s in suites))
top = sorted((float(c.get("time") or 0), c.get("name")) for c in cases if "/" not in (c.get("name") or ""))
for t, n in reversed(top[-12:]):
    print(f"SLOW {name} {t:7.2f}s {n}")
off = {}
for item in guard.split():
    test, expected = item.rsplit("=", 1)
    got = [c.get("name") for c in cases if c.get("name", "") == test or c.get("name", "").startswith(test + "/")]
    print(f"CASES {name} {test} ran {len(got)} testcases (want {expected})")
    if len(got) != int(expected):
        off[test] = len(got)
if not cases:
    print(f"CASES {name} UNKNOWN: test.xml lists no testcase")
elif off:
    print(f"CASES {name} UNKNOWN: a guarded test ran another count of testcases: {off}")
elif not failed:
    print(f"CASES {name} MATCH the prediction (0 failed)")
else:
    print(f"CASES {name} MISMATCH: {len(failed)} failed, none predicted")
PY
}

testlogs=""
phase() {
  local name=$1
  shift
  git checkout -q --force --detach "$head" || { echo "PHASE $name: cannot check out $head"; exit 1; }
  [[ -n $testlogs ]] || testlogs="$(bazel info bazel-testlogs 2>/dev/null)"
  local xml="$testlogs/$dir/migration-rollback-check_test/test.xml"
  local log="$testlogs/$dir/migration-rollback-check_test/test.log"
  rm -f "$xml" "$log"
  echo "PHASE $name begin $(date -u +%FT%TZ) at $(git rev-parse HEAD) dirty=$(git status --porcelain --untracked-files=no | wc -l)"
  local start=$SECONDS
  bazel test --config=ci --nocache_test_results --test_output=errors "--build_metadata=COMMIT_SHA=$head" "$@"
  local status=$?
  echo "PHASE $name end $(date -u +%FT%TZ) exit=$status wall=$((SECONDS - start))s"
  if [[ $name == g1* ]]; then
    cases "$xml" "$name" "$GUARD"
    if [[ -f $log ]] && grep -q 'panic: test timed out' "$log"; then
      echo "TIMEOUT $name: $(grep -m1 'panic: test timed out' "$log")"
      eval "timeout_$name=yes"
    else
      eval "timeout_$name=no"
    fi
  fi
  eval "status_$name=$status"
}

phase g1 "$unit"
status_g1t=skipped
if [[ $timeout_g1 == yes ]]; then
  phase g1t "$unit" --test_timeout=300
fi
phase g2 "${three[@]}"
bazel shutdown
echo "VERDICT g1 g2 = $status_g1 $status_g2 (want 0 0); g1 timed out: $timeout_g1; g1t = $status_g1t"
[[ "$status_g1 $status_g2" == "0 0" ]]
