#!/usr/bin/env bash
# Scratch only (INFRA-10310). legion #22203 (the follow-ups of #19552) at 9031552c, its merge of #19552's
# merge d2965185. Batch 1 at 9031552c: the four targets, then eight mutants of the own-temporary rule
# and of publicNames, and mj, previousNames' error that ends the check again. Batch 2 on the older base:
# rlow, the shadow-reason test on #19552's 4cd73177; rtemp, 8fa56b38's tests on the sql.go and main.go of
# 0e5aafde.
set -uo pipefail
if [[ -z ${RUNS21_COPY:-} ]]; then
  copy=$RUNNER_TEMP/runs21
  mkdir -p "$copy"
  cp .scratch-infra-10310/runs21.sh .scratch-infra-10310/mutants21.py .scratch-infra-10310/low-test.go.txt "$copy/"
  RUNS21_COPY=$copy exec bash "$copy/runs21.sh" "$@"
fi
unit=//packages/daemon/cmd/migration-rollback-check:migration-rollback-check_test
four=("$unit" //:release_check_daemon_rollback_test //scripts:bun_test_semantic_line_breaks_guides //:gazelle_test)
dir=packages/daemon/cmd/migration-rollback-check
head=9031552cee2eb0e272a26b33db7f2266af471733
h19=4cd731778c90badc4eaa1cdccd5fae25c295e625
fix=8fa56b38e0e4a387fd19d17b576e15c05481beca
old=0e5aafdec8ed9df37e3480bcb10e795bd639f82f
bindir=$RUNNER_TEMP/scratch-bin
mkdir -p "$bindir"
export PATH=$bindir:$PATH
setup() {
  # shellcheck source=/dev/null
  source .github/scripts/ci-tools.sh
  ci_tools_fetch bazel "$bindir/bazel" || exit 70
  chmod 755 "$bindir/bazel"
  /work/bin/rt-npm-cache bun install --frozen-lockfile --ignore-scripts || exit 70
}
setup
echo "SCRATCH head=$(git rev-parse HEAD) parents=$(git log -1 --format=%P)"

TL3=TestAnIndexOnTheNameOfAnEndedTemporaryTableRefuses
TOWN=TestADropOrRenameOfTheMigrationsOwnTemporaryRelationPasses
TLOW=TestAPartialIndexAfterADropIfExistsOfItsNameRefusesOnlyForItsPredicate
TT=TestATemporaryRelationEndsWithThePreviousMigrationThatMadeIt
T5=TestAnUnqualifiedCreateOfANameThePreviousReleaseHasRefuses
L3_DROPPED="$TL3/a_hash_index_claims_on_the_name_of_a_temporary_table_that_the_migration_dropped"
L3_DROPPED_PG="$TL3/a_hash_index_claims_on_the_name_of_a_temporary_table_that_the_migration_dropped_as_pg_temp.scratch"
TE=TestAnErrorReadingThePreviousReleasesFunctionsKeepsTheCandidatesOtherRefusals
L3_RENAMED="$TL3/a_hash_index_claims_on_the_name_of_a_temporary_table_that_the_migration_renamed"
L3_GAVE="$TL3/control:_a_hash_index_claims_on_a_temporary_table_by_the_name_that_a_rename_gave_it"
L3_AGAIN="$TL3/control:_a_hash_index_claims_on_a_temporary_table_that_the_migration_made_again_after_a_DROP"
L3_PUBLIC="$TL3/control:_a_hash_index_claims_on_a_temporary_table_after_a_DROP_of_public.scratch"
L3_PLANS="$TL3/control:_a_hash_index_claims_on_a_temporary_table_after_DISCARD_PLANS"
L3_MOVE="$TL3/control:_a_hash_index_claims_on_a_temporary_table_after_a_SET_SCHEMA_of_it"
O_DROP="$TOWN/a_DROP_of_the_migration's_temporary_table"
O_DROP_PG="$TOWN/a_DROP_of_the_migration's_temporary_table_as_pg_temp.claims"
O_RENAME="$TOWN/a_rename_of_the_migration's_temporary_table"
O_COLUMN="$TOWN/a_rename_of_a_column_of_the_migration's_temporary_table"
O_VIEW="$TOWN/a_DROP_of_the_migration's_temporary_view"
O_PUBLIC="$TOWN/control:_a_DROP_of_public.claims_past_the_migration's_temporary_table"
O_ENUM="$TOWN/control:_a_DROP_of_claims_past_a_temporary_enum_claims"
PRED_g22=""
PRED_rlow="$TLOW
$TLOW/a_partial_index_after_DROP_INDEX_IF_EXISTS_of_its_name"
PRED_rtemp="$TOWN
$O_DROP
$O_DROP_PG
$O_RENAME
$O_COLUMN
$O_VIEW
$TL3
$L3_DROPPED
$L3_DROPPED_PG
$L3_RENAMED
$L3_GAVE
$L3_AGAIN"
PRED_m1="$TOWN
$O_DROP
$O_DROP_PG
$O_RENAME
$O_VIEW
$TL3
$L3_DROPPED
$L3_DROPPED_PG
$L3_RENAMED
$L3_GAVE
$L3_AGAIN"
PRED_m3="$TOWN
$O_ENUM"
PRED_m4="$TOWN
$O_PUBLIC
$TL3
$L3_PUBLIC"
PRED_mo="$TOWN
$O_DROP
$O_RENAME
$O_VIEW
$TL3
$L3_DROPPED
$L3_RENAMED
$L3_GAVE
$L3_AGAIN"
PRED_md="$T5
$T5/a_table_that_takes_the_name_of_a_table_whose_temporary_namesake_DISCARD_PLANS_keeps
$T5/control:_a_hash_index_claims_on_a_temporary_table_after_DISCARD_PLANS
$TL3
$L3_PLANS"
PRED_mp="$TL3
$L3_PUBLIC"
PRED_ms="$TL3
$L3_MOVE"
PRED_ma="$TL3
$L3_AGAIN"
PRED_mj="$TE"
# Testcase counts (subtests plus the parent) that each phase's tree must run.
GUARD_head="$TL3=11 $TOWN=12 $TLOW=3 $TT=5 $TE=1"
GUARD_rlow="$TLOW=3"
GUARD_rtemp="$TL3=11 $TOWN=12"

count() { printf '%s\n' "$1" | grep -c .; }
predict() {
  echo "PREDICTION $1: unit exit 3; failed testcases exactly these $(count "$2"):"
  printf '  %s\n' "$2"
}
echo "PREDICTION g22 (#22203 at $head): exit 0 for the four targets; no failed testcase"
predict "rlow ($h19 with $TLOW appended to schema_test.go)" "$PRED_rlow"
predict "rtemp ($fix's tests on the sql.go and main.go of $old)" "$PRED_rtemp"
predict "m1 ($head; checkReferences reads the own-temporary change again)" "$PRED_m1"
predict "m3 ($head; own() counts a temporary type)" "$PRED_m3"
predict "m4 ($head; own() counts a name with a schema other than pg_temp)" "$PRED_m4"
predict "mo ($head; ownTemporary after publicNames)" "$PRED_mo"
predict "md ($head; every DISCARD ends pg_temp)" "$PRED_md"
predict "mp ($head; found() reads public.X as the temporary X)" "$PRED_mp"
predict "ms ($head; SET SCHEMA moves a relation out of pg_temp)" "$PRED_ms"
predict "mj ($head; previousNames' error ends the check again)" "$PRED_mj"
predict "ma ($head; a temporary relation that a DROP ended cannot be made again)" "$PRED_ma"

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
    print(f"CASES {name} {test} ran {len(got)} testcases (want {expected})")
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

phase() {
  local name=$1 commit=$2 guard=$3
  shift 3
  git checkout -q --force --detach "$commit" || { echo "PHASE $name: cannot check out $commit"; exit 1; }
  local ok=0
  case $name in
  m1 | m3 | m4 | mo | md | mp | ms | ma | mj) python3 -I "$RUNS21_COPY/mutants21.py" "$name" . || ok=1 ;;
  rlow)
    if grep -q "func $TLOW(" "$dir/schema_test.go"; then
      echo "PHASE rlow: $TLOW is already in $h19"
      ok=1
    else
      { echo; cat "$RUNS21_COPY/low-test.go.txt"; } >> "$dir/schema_test.go" || ok=1
    fi
    ;;
  rtemp) { git checkout -q "$old" -- "$dir/sql.go" "$dir/main.go" && echo "PARENTCODE $old for sql.go and main.go"; } || ok=1 ;;
  esac
  if [[ $ok != 0 ]]; then
    eval "status_$name=UNKNOWN"
    git checkout -q --force --detach "$commit"
    return
  fi
  local xml
  xml="$(bazel info bazel-testlogs 2>/dev/null)/$dir/migration-rollback-check_test/test.xml"
  rm -f "$xml"
  echo "PHASE $name begin $(date -u +%FT%TZ) at $(git rev-parse HEAD) dirty=$(git status --porcelain --untracked-files=no | wc -l)"
  git diff --stat | sed "s/^/PHASE $name diff /"
  bazel test --config=ci --nocache_test_results --test_output=errors "--build_metadata=COMMIT_SHA=$commit" "$@"
  local status=$?
  echo "PHASE $name end $(date -u +%FT%TZ) exit=$status"
  local var=PRED_$name
  PRED=${!var} cases "$xml" "$name" "$guard"
  eval "status_$name=$status"
  git checkout -q --force --detach "$commit"
}

phase g22 "$head" "$GUARD_head" "${four[@]}"
for m in m1 m3 m4 mo md mp ms ma mj; do
  phase "$m" "$head" "$GUARD_head" "$unit"
done
bazel shutdown
echo "SCRATCH batch 1 done; bazel shut down $(date -u +%FT%TZ)"
git checkout -q --force --detach "$h19" && setup
phase rlow "$h19" "$GUARD_rlow" "$unit"
phase rtemp "$fix" "$GUARD_rtemp" "$unit"
bazel shutdown
echo "SCRATCH bazel shut down $(date -u +%FT%TZ); cgroup max $(cat /sys/fs/cgroup/memory.max 2>/dev/null)"
got="$status_g22 $status_m1 $status_m3 $status_m4 $status_mo $status_md $status_mp $status_ms $status_ma $status_mj $status_rlow $status_rtemp"
want="0 3 3 3 3 3 3 3 3 3 3 3"
echo "VERDICT g22 m1 m3 m4 mo md mp ms ma mj rlow rtemp = $got (want $want; read the CASES lines)"
[[ $got == "$want" ]]
