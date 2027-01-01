#!/usr/bin/env bash
# Scratch only (INFRA-10310, legion #19552 round 4: reviewer notes T2 and L3, Tester19552's faults): red of the L3 tests at
# the fix commit's tests on the earlier head's sql.go, green at the fix, one mutant of publicNames per
# statement kind it reads, two L3 mutants and Tester19552's faults adapted to this code, each of which must fail exactly
# the cases it names, and a names probe at this scratch commit that prints what previousNames reads
# from the shipped store migrations. One Job. The script copies itself out of the tree first, because
# it checks out other commits.
set -uo pipefail
if [[ -z ${SCHEMA_RUNS_COPY:-} ]]; then
  copy=$RUNNER_TEMP/schema-runs
  mkdir -p "$copy"
  cp .scratch-infra-10310/schema-19552-r4-runs.sh .scratch-infra-10310/mutants-19552-r4.py "$copy/"
  SCHEMA_RUNS_COPY=$copy exec bash "$copy/schema-19552-r4-runs.sh" "$@"
fi
unit=//packages/daemon/cmd/migration-rollback-check:migration-rollback-check_test
old=6c6d92958de641036ec073f6feadb84244e56155
fix=8d2a5dabf5c7
mutants=$SCHEMA_RUNS_COPY/mutants-19552-r4.py
bindir=$RUNNER_TEMP/scratch-bin
mkdir -p "$bindir"
# shellcheck source=/dev/null
source .github/scripts/ci-tools.sh
ci_tools_fetch bazel "$bindir/bazel" || exit 70
chmod 755 "$bindir/bazel"
export PATH=$bindir:$PATH
/work/bin/rt-npm-cache bun install --frozen-lockfile --ignore-scripts || exit 70
scratch=$(git rev-parse HEAD) fix=$(git rev-parse "$fix")
echo "SCRATCH head=$scratch parent=$(git rev-parse HEAD^) fix=$fix old-pr-head=$old"

T5=TestAnUnqualifiedCreateOfANameThePreviousReleaseHasRefuses
T6=TestTheStoreTablesOfTheShippedMigrationsAreNamesThePreviousReleaseHas
T7=TestAPreviousMigrationThatDoesNotParseFailsTheCheck
# Each prediction is the exact set of failed testcase names in the unit target's test.xml.
PRED_red="$T5
$T5/control:_a_table_of_the_name_of_an_index_whose_table_the_previous_release_dropped
$T5/control:_a_table_of_the_name_of_an_index_whose_table_was_renamed_and_then_dropped
$T5/control:_a_table_of_the_name_of_an_index_whose_table_was_moved_out_of_public
$T5/a_table_that_takes_the_name_of_an_index_whose_table_was_moved_into_public
$T6
$T6/a_table_of_the_name_of_an_index_whose_table_a_later_migration_drops"
PRED_green=""
PRED_names=""
PRED_m_view="$T5
$T5/a_table_that_takes_the_name_of_a_view"
PRED_m_ctas="$T5
$T5/a_table_that_takes_the_name_of_a_materialized_view
$T5/a_table_that_takes_the_name_of_a_table_created_as_a_query"
PRED_m_sequence="$T5
$T5/a_table_that_takes_the_name_of_a_sequence"
PRED_m_index="$T5
$T5/a_table_that_takes_the_name_of_an_index"
PRED_m_domain="$T5
$T5/an_enum_that_takes_the_name_of_a_domain
$T5/an_enum_that_takes_the_name_of_a_domain_dropped_only_in_another_schema"
PRED_m_range="$T5
$T5/a_table_that_takes_the_name_of_a_range_type"
PRED_m_foreign="$T5
$T5/a_table_that_takes_the_name_of_a_foreign_table"
PRED_m_relrename="$T5
$T5/a_table_that_takes_the_name_a_table_was_renamed_to
$T5/control:_a_table_of_the_name_a_table_was_renamed_from
$T5/a_table_that_takes_the_name_an_index_was_renamed_to
$T5/control:_a_table_of_the_name_an_index_was_renamed_from
$T5/a_view_that_takes_the_name_a_view_was_renamed_to
$T5/control:_a_view_of_the_name_a_view_was_renamed_from
$T5/control:_a_table_of_the_name_of_an_index_whose_table_was_renamed_and_then_dropped"
PRED_m_typerename="$T5
$T5/an_enum_that_takes_the_name_a_type_was_renamed_to
$T5/control:_an_enum_of_the_name_a_type_was_renamed_from
$T5/an_enum_that_takes_the_name_a_domain_was_renamed_to
$T5/control:_an_enum_of_the_name_a_domain_was_renamed_from"
PRED_m_relmove="$T5
$T5/a_table_that_takes_the_name_of_a_table_moved_into_public
$T5/control:_a_table_of_the_name_of_a_table_moved_out_of_public
$T5/control:_a_table_of_the_name_of_an_index_whose_table_was_moved_out_of_public
$T5/a_table_that_takes_the_name_of_an_index_whose_table_was_moved_into_public"
PRED_m_typemove="$T5
$T5/an_enum_that_takes_the_name_of_a_type_moved_into_public
$T5/control:_an_enum_of_the_name_of_a_type_moved_out_of_public"
PRED_m_droptype="$T5
$T5/control:_an_enum_of_the_name_of_a_dropped_type
$T5/control:_an_enum_of_the_name_of_a_dropped_domain"
PRED_m_dropindexes="$T5
$T5/control:_a_table_of_the_name_of_an_index_whose_table_the_previous_release_dropped
$T5/control:_a_table_of_the_name_of_an_index_whose_table_was_renamed_and_then_dropped
$T6
$T6/a_table_of_the_name_of_an_index_whose_table_a_later_migration_drops"
PRED_m_relocateindexes="$T5
$T5/control:_a_table_of_the_name_of_an_index_whose_table_was_renamed_and_then_dropped
$T5/control:_a_table_of_the_name_of_an_index_whose_table_was_moved_out_of_public
$T5/a_table_that_takes_the_name_of_an_index_whose_table_was_moved_into_public"
PRED_t_R2="$T5
$T5/a_table_that_takes_the_name_of_a_table_moved_into_public
$T5/control:_a_table_of_the_name_of_a_table_moved_out_of_public
$T5/control:_a_table_of_the_name_of_an_index_whose_table_was_moved_out_of_public
$T5/a_table_that_takes_the_name_of_an_index_whose_table_was_moved_into_public
$T5/an_enum_that_takes_the_name_of_a_type_moved_into_public
$T5/control:_an_enum_of_the_name_of_a_type_moved_out_of_public"
PRED_t_R2b="$T5
$T5/a_table_that_takes_the_name_of_a_table_moved_into_public
$T5/control:_a_table_of_the_name_of_an_index_whose_table_was_moved_out_of_public
$T5/a_table_that_takes_the_name_of_an_index_whose_table_was_moved_into_public"
PRED_t_R2c="$T5
$T5/control:_a_table_of_the_name_of_a_table_moved_out_of_public
$T5/control:_a_table_of_the_name_of_an_index_whose_table_was_moved_out_of_public
$T5/a_table_that_takes_the_name_of_an_index_whose_table_was_moved_into_public"
PRED_t_R3="$T7
$T7/a_previous_migration_that_does_not_parse"
PRED_t_R4="$T5
$T5/control:_a_table_of_the_name_of_a_view_in_another_schema
$T5/control:_a_table_of_the_name_of_a_materialized_view_in_another_schema
$T5/control:_a_table_of_the_name_of_a_table_created_as_a_query_in_another_schema
$T5/control:_a_table_of_the_name_of_a_sequence_in_another_schema
$T5/control:_a_table_of_the_name_of_an_index_in_another_schema
$T5/control:_an_enum_of_the_name_of_a_domain_in_another_schema
$T5/control:_a_table_of_the_name_of_a_range_type_in_another_schema
$T5/control:_a_table_of_the_name_of_a_foreign_table_in_another_schema
$T5/control:_a_table_of_the_name_of_a_table_moved_out_of_public
$T5/control:_an_enum_of_the_name_of_a_type_moved_out_of_public
$T5/control:_a_table_of_the_name_of_an_index_whose_table_was_moved_out_of_public
$T5/an_enum_that_takes_the_name_of_a_type_dropped_only_in_another_schema
$T5/an_enum_that_takes_the_name_of_a_domain_dropped_only_in_another_schema"
PRED_t_R4b="$T5
$T5/a_table_that_takes_the_name_of_a_table_created_as_public.name
$T5/control:_a_table_of_the_name_of_a_table_dropped_as_public.name
$T5/a_table_that_takes_the_name_of_a_table_moved_into_public
$T5/an_enum_that_takes_the_name_of_a_type_moved_into_public
$T5/a_table_that_takes_the_name_of_an_index_whose_table_was_moved_into_public"
PRED_t_R10="$T5
$T5/a_table_that_takes_the_name_of_an_index
$T5/a_table_that_takes_the_name_of_an_index_whose_table_was_renamed
$T5/a_table_that_takes_the_name_of_an_index_whose_table_was_moved_into_public"
MUTANTS="m_view m_ctas m_sequence m_index m_domain m_range m_foreign m_relrename m_typerename m_relmove m_typemove m_droptype m_dropindexes m_relocateindexes t_R2 t_R2b t_R2c t_R3 t_R4 t_R4b t_R10"
count() { printf '%s\n' "$1" | grep -c .; }
predict() {
  echo "PREDICTION $1: unit exit 3; failed testcases exactly these $(count "$2"):"
  printf '  %s\n' "$2"
}
predict "red (tests of $fix on the sql.go of $old)" "$PRED_red"
echo "PREDICTION red: every other testcase passes, including each new T2 case of $T5 and both cases of $T7"
echo "PREDICTION green ($fix): exit 0 for the unit target, //:release_check_daemon_rollback_test, //scripts:bun_test_semantic_line_breaks_guides and //:gazelle_test; no failed testcase"
for m in $MUTANTS; do
  var=PRED_$m
  predict "$m ($fix with $(python3 -I "$mutants" --describe "$m"))" "${!var}"
done
echo "PREDICTION names ($scratch, TestScratchNamesOfTheShippedMigrations alone): exit 0; it prints SCRATCH NAMES with each name previousNames reads"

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

phase() {
  local name=$1 commit=$2
  shift 2
  git checkout -q --force --detach "$commit" || { echo "PHASE $name: cannot check out $commit"; exit 1; }
  local sql=packages/daemon/cmd/migration-rollback-check/sql.go
  case $name in
  red)
    git checkout -q "$old" -- "$sql" || { eval "status_$name=UNKNOWN"; return; }
    echo "RED $sql from $old: $(git hash-object "$sql") (want $(git rev-parse "$old:$sql"))"
    ;;
  m_* | t_*)
    python3 -I "$mutants" "$sql" "$name" || { eval "status_$name=UNKNOWN"; return; }
    ;;
  esac
  echo "PHASE $name begin $(date -u +%FT%TZ) at $(git rev-parse HEAD) dirty=$(git status --porcelain --untracked-files=no | wc -l)"
  bazel test --config=ci --nocache_test_results --test_output=errors "--build_metadata=COMMIT_SHA=$commit" "$@"
  local status=$?
  echo "PHASE $name end $(date -u +%FT%TZ) exit=$status"
  local var=PRED_$name
  PRED=${!var} cases "$(testlogs)" "$name"
  eval "status_$name=$status"
  git checkout -q --force --detach "$commit"
}

phase red "$fix" "$unit"
phase green "$fix" "$unit" //:release_check_daemon_rollback_test //scripts:bun_test_semantic_line_breaks_guides //:gazelle_test
for m in $MUTANTS; do
  phase "$m" "$fix" "$unit"
done
git checkout -q --force --detach "$scratch"
echo "PHASE names begin $(date -u +%FT%TZ) at $(git rev-parse HEAD) dirty=$(git status --porcelain --untracked-files=no | wc -l)"
bazel test --config=ci --nocache_test_results --test_output=all --test_filter=TestScratchNamesOfTheShippedMigrations "--build_metadata=COMMIT_SHA=$scratch" "$unit" 2>&1 | grep -E 'SCRATCH NAMES|PASSED|FAILED|Executed'
status_names=${PIPESTATUS[0]}
echo "PHASE names end $(date -u +%FT%TZ) exit=$status_names"

verdict="red=$status_red green=$status_green"
want="3 0"
ok=1
[[ $status_red == 3 && $status_green == 0 ]] || ok=0
for m in $MUTANTS; do
  var=status_$m
  verdict+=" $m=${!var}"
  want+=" 3"
  [[ ${!var} == 3 ]] || ok=0
done
verdict+=" names=$status_names"
want+=" 0"
[[ $status_names == 0 ]] || ok=0
echo "VERDICT $verdict (want $want)"
[[ $ok == 1 ]]
