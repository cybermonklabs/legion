#!/usr/bin/env bash
# Scratch only (INFRA-10310, legion #19552 round 5: review 6586053889 at 329c28a1). One Job:
# red at the test commit (the new tests on 329c28a1's code), green at the head with the guides,
# gazelle and release checks, the shipped-record test with its earlier harness (the previous commit
# without the earlier migrations), and four mutants of the fix that each must fail the cases they
# name. The script copies itself out of the tree first, because it checks out other commits.
set -uo pipefail
if [[ -z ${SCHEMA_RUNS_COPY:-} ]]; then
  copy=$RUNNER_TEMP/schema-runs
  mkdir -p "$copy"
  cp .scratch-infra-10310/schema-19552-r5-runs.sh "$copy/"
  SCHEMA_RUNS_COPY=$copy exec bash "$copy/schema-19552-r5-runs.sh" "$@"
fi
unit=//packages/daemon/cmd/migration-rollback-check:migration-rollback-check_test
red=c0381f8ecc599b0cee2237466e32108a3d35e2d7
fix=f10cc3742f870eaf8623db6bf706669858d79b36
bindir=$RUNNER_TEMP/scratch-bin
mkdir -p "$bindir"
# shellcheck source=/dev/null
source .github/scripts/ci-tools.sh
ci_tools_fetch bazel "$bindir/bazel" || exit 70
chmod 755 "$bindir/bazel"
export PATH=$bindir:$PATH
/work/bin/rt-npm-cache bun install --frozen-lockfile --ignore-scripts || exit 70
red=$(git rev-parse "$red") fix=$(git rev-parse "$fix")
echo "SCRATCH head=$(git rev-parse HEAD) parent=$(git rev-parse HEAD^) red=$red fix=$fix"

TI=TestAnIndexOrASequenceInASchemaOtherThanPublicRefuses
T5=TestAnUnqualifiedCreateOfANameThePreviousReleaseHasRefuses
TC=TestACheckAfterARefusedStatementTakesTheFindingOfAStatementThatCreatesElsewhere
TR=TestEachShippedRecordAcceptsEachOfItsFindingsOnce
# Each prediction is the exact set of failed testcase names in the unit target's test.xml.
PRED_red="$TI
$TI/an_identity_column_of_a_table_of_public_whose_sequence_is_in_a_role_schema
$TI/a_UNIQUE_constraint_added_to_a_table_of_a_role_schema
$TI/a_PRIMARY_KEY_with_no_name_added_to_a_table_of_a_role_schema
$T5
$T5/a_table_that_takes_the_name_of_a_table_whose_temporary_namesake_was_dropped
$T5/a_table_that_takes_the_name_of_a_table_whose_temporary_namesake_was_renamed
$T5/control:_a_table_of_the_name_a_temporary_table_was_renamed_to
$T5/control:_a_table_of_the_name_of_an_index_of_a_temporary_table
$T5/a_table_that_takes_the_name_of_a_table_that_an_index_created_only_if_it_did_not_exist_left_in_place
$T5/a_hash_index_that_takes_the_name_claims
$T5/a_hash_index_created_only_if_it_does_not_exist_that_takes_the_name_claims
$T5/a_PRIMARY_KEY_of_a_column_that_takes_the_name_claims
$T5/a_UNIQUE_constraint_of_a_table_that_takes_the_name_claims
$T5/an_EXCLUDE_constraint_that_takes_the_name_claims
$T5/an_identity_column_whose_sequence_takes_the_name_claims
$T5/a_UNIQUE_constraint_that_ALTER_TABLE_adds_that_takes_the_name_claims
$T5/an_identity_column_that_ALTER_TABLE_adds_whose_sequence_takes_the_name_claims_keeps_its_own_reason
$T5/a_hash_index_that_takes_the_name_of_an_index
$T5/a_record_that_lists_the_finding_accepts_the_index
$TC
$TC/a_serial_column_on_a_table_of_a_role_schema"
PRED_green=""
PRED_oldharness="$TR
$TR/a_record_of_an_unqualified_create_of_a_name_an_earlier_migration_gives"
PRED_tempmutant="$T5
$T5/control:_a_temporary_table
$T5/control:_a_temporary_table_with_a_PRIMARY_KEY_named_claims
$T5/control:_a_hash_index_claims_on_a_temporary_table"
PRED_takenmutant="$T5
$T5/a_table_that_takes_the_name_of_a_table_that_an_index_created_only_if_it_did_not_exist_left_in_place"
PRED_pgtempmutant="$T5
$T5/a_table_that_takes_the_name_of_a_table_whose_temporary_namesake_was_dropped
$T5/a_table_that_takes_the_name_of_a_table_whose_temporary_namesake_was_renamed
$T5/control:_a_table_of_the_name_a_temporary_table_was_renamed_to
$T5/control:_a_table_of_the_name_of_an_index_of_a_temporary_table"
PRED_settlemutant="$TC
$TC/a_serial_column_on_a_table_of_a_role_schema"
HARNESS_OLD='before[filepath.Dir(record.path)+"/"+m.Name] = m.SQL'
HARNESS_NEW='_ = m'
TEMP_OLD='if created.name != "" && !created.temporary && existing[created.name] {'
TEMP_NEW='if created.name != "" && existing[created.name] {'
TAKEN_OLD='taken := indexed || schema == "public" && names[index] || schema == "pg_temp" && temporary[index]'
TAKEN_NEW='taken := indexed'
PGTEMP_OLD='if schema == "" && temporary[name] {'
PGTEMP_NEW='if schema == "" && temporary["\x00"+name] {'
SETTLE_OLD='if (refusal == nil || onlyShadow) && unsettled != "" {'
SETTLE_NEW='if refusal == nil && unsettled != "" {'
count() { printf '%s\n' "$1" | grep -c .; }
predict() {
  echo "PREDICTION $1: unit exit 3; failed testcases exactly these $(count "$2"):"
  printf '  %s\n' "$2"
}
predict "red (tests $red on 329c28a1's code)" "$PRED_red"
echo "PREDICTION red: every other testcase passes, including $TR's new record case, since 329c28a1's code refuses create table if not exists claims"
echo "PREDICTION green ($fix): exit 0 for the unit target, //:release_check_daemon_rollback_test, //scripts:bun_test_semantic_line_breaks_guides and //:gazelle_test; no failed testcase"
predict "oldharness ($fix with $TR's previous commit lacking the earlier migrations, as at 329c28a1)" "$PRED_oldharness"
predict "tempmutant ($fix with shadowOf refusing a temporary relation of a name the previous release has)" "$PRED_tempmutant"
predict "takenmutant ($fix with publicNames recording an index whose name public already has)" "$PRED_takenmutant"
predict "pgtempmutant ($fix with publicNames finding no temporary table for a name with no schema)" "$PRED_pgtempmutant"
predict "settlemutant ($fix with a CHECK after a refused statement settled only where the statement does not refuse)" "$PRED_settlemutant"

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

# mutate FILE OLD NEW: replace the one occurrence of OLD, or say UNKNOWN and fail.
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
  local name=$1 commit=$2
  shift 2
  git checkout -q --force --detach "$commit" || { echo "PHASE $name: cannot check out $commit"; exit 1; }
  local dir=packages/daemon/cmd/migration-rollback-check
  case $name in
  oldharness) mutate "$dir/rollback_test.go" "$HARNESS_OLD" "$HARNESS_NEW" || { eval "status_$name=UNKNOWN"; return; } ;;
  tempmutant) mutate "$dir/sql.go" "$TEMP_OLD" "$TEMP_NEW" || { eval "status_$name=UNKNOWN"; return; } ;;
  takenmutant) mutate "$dir/sql.go" "$TAKEN_OLD" "$TAKEN_NEW" || { eval "status_$name=UNKNOWN"; return; } ;;
  pgtempmutant) mutate "$dir/sql.go" "$PGTEMP_OLD" "$PGTEMP_NEW" || { eval "status_$name=UNKNOWN"; return; } ;;
  settlemutant) mutate "$dir/sql.go" "$SETTLE_OLD" "$SETTLE_NEW" || { eval "status_$name=UNKNOWN"; return; } ;;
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

phase red "$red" "$unit"
phase green "$fix" "$unit" //:release_check_daemon_rollback_test //scripts:bun_test_semantic_line_breaks_guides //:gazelle_test
phase oldharness "$fix" "$unit"
phase tempmutant "$fix" "$unit"
phase takenmutant "$fix" "$unit"
phase pgtempmutant "$fix" "$unit"
phase settlemutant "$fix" "$unit"
echo "VERDICT red=$status_red green=$status_green oldharness=$status_oldharness tempmutant=$status_tempmutant takenmutant=$status_takenmutant pgtempmutant=$status_pgtempmutant settlemutant=$status_settlemutant (want 3 0 3 3 3 3 3)"
[[ $status_red == 3 && $status_green == 0 && $status_oldharness == 3 && $status_tempmutant == 3 && $status_takenmutant == 3 && $status_pgtempmutant == 3 && $status_settlemutant == 3 ]]
