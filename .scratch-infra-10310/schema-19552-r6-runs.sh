#!/usr/bin/env bash
# Scratch only (INFRA-10310, legion #19552 round 6: Tester19552's fault R15): R15 at the earlier head's tests,
# where it must fail no test case, R15 at the commit that adds the control for a renamed index whose table
# was dropped, where it must fail exactly that control, and green at that commit. One Job. The script copies
# itself out of the tree first, because it checks out other commits.
set -uo pipefail
if [[ -z ${SCHEMA_RUNS_COPY:-} ]]; then
  copy=$RUNNER_TEMP/schema-runs
  mkdir -p "$copy"
  cp .scratch-infra-10310/schema-19552-r6-runs.sh .scratch-infra-10310/mutants-19552-r6.py "$copy/"
  SCHEMA_RUNS_COPY=$copy exec bash "$copy/schema-19552-r6-runs.sh" "$@"
fi
unit=//packages/daemon/cmd/migration-rollback-check:migration-rollback-check_test
old=c2d23378dd95c4c113e0c0fd80fd8650d6ca7a9f
fix=21011d4d0a8447070b596c467d1e14a01803d6a9
mutants=$SCHEMA_RUNS_COPY/mutants-19552-r6.py
bindir=$RUNNER_TEMP/scratch-bin
mkdir -p "$bindir"
# shellcheck source=/dev/null
source .github/scripts/ci-tools.sh
ci_tools_fetch bazel "$bindir/bazel" || exit 70
chmod 755 "$bindir/bazel"
export PATH=$bindir:$PATH
/work/bin/rt-npm-cache bun install --frozen-lockfile --ignore-scripts || exit 70
scratch=$(git rev-parse HEAD)
echo "SCRATCH head=$scratch parent=$(git rev-parse HEAD^) fix=$fix old-pr-head=$old"

T5=TestAnUnqualifiedCreateOfANameThePreviousReleaseHasRefuses
# Each prediction is the exact set of failed testcase names in the unit target's test.xml.
PRED_r15old=""
PRED_r15="$T5
$T5/control:_a_table_of_the_name_of_a_renamed_index_whose_table_was_dropped"
PRED_green=""
count() { printf '%s' "$1" | grep -c .; }
echo "PREDICTION r15old (tests of $old with $(python3 -I "$mutants" --describe t_R15)): unit exit 0; no failed testcase"
echo "PREDICTION r15 (tests of $fix with the same fault): unit exit 3; failed testcases exactly these $(count "$PRED_r15"):"
printf '  %s\n' "$PRED_r15"
echo "PREDICTION green ($fix): exit 0 for the unit target, //:release_check_daemon_rollback_test, //scripts:bun_test_semantic_line_breaks_guides and //:gazelle_test; no failed testcase"

cases() {
  python3 -I - "$1" "$2" <<'PY'
import os, sys, xml.etree.ElementTree as ET
path, name = sys.argv[1], sys.argv[2]
want = set(filter(None, os.environ.get("PRED", "").split("\n")))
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
new = "TestAnUnqualifiedCreateOfANameThePreviousReleaseHasRefuses/control:_a_table_of_the_name_of_a_renamed_index_whose_table_was_dropped"
print(f"CASES {name} the new control {'is' if any(c.get('name') == new for c in cases) else 'is not'} in test.xml")
if not cases:
    print(f"CASES {name} UNKNOWN: test.xml lists no testcase")
elif failed == want:
    print(f"CASES {name} MATCH the prediction ({len(want)} failed)")
else:
    for case in sorted(failed - want):
        print(f"CASES {name} MISMATCH failed, not predicted: {case}")
    for case in sorted(want - failed):
        print(f"CASES {name} MISMATCH predicted, did not fail: {case}")
PY
}

testlogs() {
  printf '%s/packages/daemon/cmd/migration-rollback-check/migration-rollback-check_test/test.xml' "$(bazel info bazel-testlogs 2>/dev/null)"
}

# phase NAME COMMIT MUTANT|- TARGET...
phase() {
  local name=$1 commit=$2 mutant=$3
  shift 3
  git checkout -q --force --detach "$commit" || { echo "PHASE $name: cannot check out $commit"; exit 1; }
  local sql=packages/daemon/cmd/migration-rollback-check/sql.go
  if [[ $mutant != - ]]; then
    python3 -I "$mutants" "$sql" "$mutant" || { eval "status_$name=UNKNOWN"; return; }
  fi
  echo "PHASE $name begin $(date -u +%FT%TZ) at $(git rev-parse HEAD) dirty=$(git status --porcelain --untracked-files=no | wc -l)"
  bazel test --config=ci --nocache_test_results --test_output=errors "--build_metadata=COMMIT_SHA=$commit" "$@"
  local status=$?
  echo "PHASE $name end $(date -u +%FT%TZ) exit=$status"
  local var=PRED_$name
  PRED=${!var} cases "$(testlogs)" "$name"
  eval "status_$name=$status"
  git checkout -q --force --detach "$commit"
}

phase r15old "$old" t_R15 "$unit"
phase r15 "$fix" t_R15 "$unit"
phase green "$fix" - "$unit" //:release_check_daemon_rollback_test //scripts:bun_test_semantic_line_breaks_guides //:gazelle_test
git checkout -q --force --detach "$scratch"

echo "VERDICT r15old=$status_r15old r15=$status_r15 green=$status_green (want 0 3 0)"
[[ $status_r15old == 0 && $status_r15 == 3 && $status_green == 0 ]]
