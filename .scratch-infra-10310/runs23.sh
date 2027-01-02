#!/usr/bin/env bash
# Scratch only (INFRA-10310). legion #22203 at fba084cf: M1 (6ffa595d, a transaction statement
# refuses with no finding) and L1 (fba084cf, a column DROP of the migration's own temporary table
# passes). Phase g: the four targets at the head. c1: the unit test at 6ffa595d. r1: 6ffa595d with
# sql.go of 802b9202 (red for M1). r2: the head with sql.go of 6ffa595d (red for L1, and the mutant
# without the DROP COLUMN branch). m1: the head without the TransactionStmt check. m2: the head
# without the own() test of the DROP COLUMN branch, the TOWN test alone.
set -uo pipefail
if [[ -z ${RUNS23_COPY:-} ]]; then
  copy=$RUNNER_TEMP/runs23
  mkdir -p "$copy"
  cp .scratch-infra-10310/runs23.sh "$copy/"
  RUNS23_COPY=$copy exec bash "$copy/runs23.sh" "$@"
fi
unit=//packages/daemon/cmd/migration-rollback-check:migration-rollback-check_test
four=("$unit" //:release_check_daemon_rollback_test //scripts:bun_test_semantic_line_breaks_guides //:gazelle_test)
dir=packages/daemon/cmd/migration-rollback-check
parent=802b9202913395f179617e2b5781d6eb90da68c4
c1=6ffa595d710fd3f723a923179b674498eca2ca66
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
PRED_g=""
PRED_c1=""
PRED_TX="$TX
$TX/a_ROLLBACK_TO_SAVEPOINT
$TX/a_ROLLBACK
$TX/a_COMMIT_of_an_ON_COMMIT_DROP_table
$TX/a_SAVEPOINT_that_nothing_rolls_back_to"
PRED_r1=$PRED_TX
PRED_r2="$TOWN
$TOWN/a_DROP_of_a_column_of_the_migration's_temporary_table
$TOWN/a_DROP_CASCADE_of_a_column_of_the_migration's_temporary_table"
PRED_m1=$PRED_TX
PRED_m2="$TOWN
$TOWN/control:_a_DROP_of_the_column_of_public.claims_past_the_migration's_temporary_table
$TOWN/control:_a_DROP_of_the_column_of_claims_with_no_temporary_table"
GUARD_g="$TX=6 $TOWN=16 $TB=3"
GUARD_c1="$TX=6 $TOWN=12 $TB=3"
GUARD_r1="$TX=6 $TOWN=12 $TB=3"
GUARD_r2="$TX=6 $TOWN=16 $TB=3"
GUARD_m1="$TX=6 $TOWN=16 $TB=3"
GUARD_m2="$TOWN=16"
M1_OLD=$'\tif stmt.GetTransactionStmt() != nil {\n\t\treturn "controls the transaction in which the migration runner applies the migration, whose commit or rollback the check does not follow"\n\t}\n'
M2_OLD=$'\t\tif !own(relation.GetSchemaname(), relation.GetRelname()) {\n\t\t\treturn\n\t\t}\n'
count() { printf '%s\n' "$1" | grep -c .; }
echo "PREDICTION g (#22203 at $head): exit 0 for the four targets; no failed testcase"
echo "PREDICTION c1 ($c1): unit exit 0; no failed testcase"
for p in r1 r2 m1 m2; do
  var=PRED_$p
  echo "PREDICTION $p: unit exit 3; failed testcases exactly these $(count "${!var}"):"
  printf '  %s\n' "${!var}"
done

cases() {
  python3 -I - "$1" "$2" "$3" <<'PY'
import os, sys, xml.etree.ElementTree as ET
path, name, guard = sys.argv[1], sys.argv[2], sys.argv[3]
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
off = {}
for item in guard.split():
    test, expected = item.rsplit("=", 1)
    got = [c.get("name") for c in cases if c.get("name", "") == test or c.get("name", "").startswith(test + "/")]
    print(f"CASES {name} {test} ran {len(got)} testcases (want {expected}): {sorted(got) if len(got) < 4 else ''}")
    if len(got) != int(expected):
        off[test] = len(got)
if not cases:
    print(f"CASES {name} UNKNOWN: test.xml lists no testcase")
elif off:
    print(f"CASES {name} UNKNOWN: a guarded test ran another count of testcases: {off}")
elif failed == want:
    print(f"CASES {name} MATCH the prediction ({len(want)} failed)")
else:
    for case in sorted(failed - want):
        print(f"CASES {name} MISMATCH failed, not predicted: {case}")
    for case in sorted(want - failed):
        print(f"CASES {name} MISMATCH predicted, did not fail: {case}")
PY
}

mutate() {
  python3 -I - "$@" <<'PY'
import sys
path, old, new = sys.argv[1:4]
text = open(path).read()
if text.count(old) != 1:
    print(f"MUTANT UNKNOWN: {path} holds {text.count(old)} copies of {old!r}")
    raise SystemExit(1)
open(path, "w").write(text.replace(old, new))
print(f"MUTANT applied to {path}: {old!r} -> {new!r}")
PY
}

phase() {
  local name=$1 at=$2
  shift 2
  git checkout -q --force --detach "$at" || { echo "PHASE $name: cannot check out $at"; exit 1; }
  local ok=0
  case $name in
  r1) git checkout -q "$parent" -- "$dir/sql.go" || ok=1 ;;
  r2) git checkout -q "$c1" -- "$dir/sql.go" || ok=1 ;;
  m1) mutate "$dir/sql.go" "$M1_OLD" "" || ok=1 ;;
  m2) mutate "$dir/sql.go" "$M2_OLD" "" || ok=1 ;;
  esac
  if [[ $ok != 0 ]]; then
    echo "PHASE $name: setup failed"
    eval "status_$name=UNKNOWN"
    git checkout -q --force --detach "$head"
    return
  fi
  local xml
  xml="$(bazel info bazel-testlogs 2>/dev/null)/$dir/migration-rollback-check_test/test.xml"
  rm -f "$xml"
  echo "PHASE $name begin $(date -u +%FT%TZ) at $(git rev-parse HEAD) parents=$(git log -1 --format=%P) dirty=$(git status --porcelain --untracked-files=no | wc -l)"
  git diff HEAD | sed "s/^/PHASE $name diff /"
  bazel test --config=ci --nocache_test_results --test_output=errors "--build_metadata=COMMIT_SHA=$at" "$@"
  local status=$?
  echo "PHASE $name end $(date -u +%FT%TZ) exit=$status"
  local pvar=PRED_$name gvar=GUARD_$name
  PRED=${!pvar} cases "$xml" "$name" "${!gvar}"
  eval "status_$name=$status"
  git checkout -q --force --detach "$head"
}

phase g "$head" "${four[@]}"
phase c1 "$c1" "$unit"
phase r1 "$c1" "$unit"
phase r2 "$head" "$unit"
phase m1 "$head" "$unit"
phase m2 "$head" "$unit" "--test_filter=$TOWN"
bazel shutdown
got="$status_g $status_c1 $status_r1 $status_r2 $status_m1 $status_m2"
want="0 0 3 3 3 3"
echo "VERDICT g c1 r1 r2 m1 m2 = $got (want $want; read the CASES lines)"
[[ $got == "$want" ]]
