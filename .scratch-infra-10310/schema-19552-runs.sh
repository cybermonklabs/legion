#!/usr/bin/env bash
# Scratch only (INFRA-10310, legion #19552 review fixes L1, L2, N1, N2, N4): red at the test commit,
# green at the fix, and two mutants for N1, in one Job. The script copies itself out of the tree first,
# because it checks out other commits.
set -uo pipefail
if [[ -z ${SCHEMA_RUNS_COPY:-} ]]; then
  copy=$RUNNER_TEMP/schema-runs
  mkdir -p "$copy"
  cp .scratch-infra-10310/schema-19552-runs.sh "$copy/"
  SCHEMA_RUNS_COPY=$copy exec bash "$copy/schema-19552-runs.sh" "$@"
fi
unit=//packages/daemon/cmd/migration-rollback-check:migration-rollback-check_test
head=3c87680a9a1da343434df3f1fcf8135ea20c80ad
red=5146d1c52c32
fix=b79ae25a49d1
bindir=$RUNNER_TEMP/scratch-bin
mkdir -p "$bindir"
# shellcheck source=/dev/null
source .github/scripts/ci-tools.sh
ci_tools_fetch bazel "$bindir/bazel" || exit 70
chmod 755 "$bindir/bazel"
export PATH=$bindir:$PATH
/work/bin/rt-npm-cache bun install --frozen-lockfile --ignore-scripts || exit 70
red=$(git rev-parse "$red") fix=$(git rev-parse "$fix")
echo "SCRATCH head=$(git rev-parse HEAD) parent=$(git rev-parse HEAD^) red=$red fix=$fix pr-head=$head"

T1=TestAMigrationThatCreatesInASchemaOtherThanPublicRefusesWithNoRecord
T2=TestARecordAcceptsOnlyTheStatementsItLists
T3=TestAnIndexOrASequenceInASchemaOtherThanPublicRefuses
T4=TestAnIndexInASchemaOtherThanPublicRefusesBeforeTheReplay
# Each prediction is the exact set of failed testcase names in the unit target's test.xml.
PRED_red=$(cat <<EOF
$T1
$T1/a_schema_named_for_the_daemon's_role
$T1/a_schema_named_for_a_role_by_AUTHORIZATION
$T1/a_schema_named_for_the_current_role
$T1/a_schema_created_only_if_it_does_not_exist
$T1/a_schema_with_a_view_in_it
$T1/a_view_in_the_new_schema_that_takes_the_name_claims
$T1/a_schema_renamed_for_the_daemon's_role
$T1/a_schema_whose_owner_becomes_the_daemon's_role
$T1/USAGE_on_a_schema
$T1/CREATE_on_a_schema
$T1/every_privilege_on_public_and_another_schema
$T1/a_view_that_replaces_one_in_a_role_schema_keeps_its_own_refusal
$T1/an_enum_in_a_temporary_schema_named_by_its_own_name,_which_can_be_another_session's
$T1/control:_a_table,_a_view_and_a_composite_type_in_a_temporary_schema_named_by_its_own_name
$T2
$T2/a_schema_for_the_current_role_before_the_store's_CREATE_TABLE_IF_NOT_EXISTS_with_no_schema
$T2/a_schema_and_a_view_in_it
$T2/a_schema_renamed_for_the_daemon's_role
$T2/USAGE_and_CREATE_on_a_schema
$T3
$T3/a_hash_index_named_claims
$T3/a_hash_index_with_no_name
$T3/a_B-tree_index,_which_keeps_the_refusal_that_asks_for_the_replay
$T3/a_unique_index,_which_keeps_its_refusal_of_the_UNIQUE_index
$T3/an_index_with_a_WHERE_predicate_keeps_that_reason
$T3/a_serial_column
$T3/a_bigserial_column_after_a_text_column
$T3/an_identity_column_keeps_its_own_reason
$T3/identity_added_to_a_column_keeps_its_own_reason
$T4
$T4/a_B-tree_index
$T4/a_hash_index
$T4/a_B-tree_index_whose_finding_a_record_lists
EOF
)
PRED_green=""
PRED_fixmutant=$(cat <<EOF
$T1
$T1/a_view_in_the_new_schema_that_takes_the_name_claims
$T1/a_view_in_a_role_schema_that_already_exists
$T1/a_table_in_a_role_schema_that_already_exists
$T1/a_table_created_only_if_it_does_not_exist_in_a_role_schema
$T1/an_enum_in_a_role_schema
$T1/a_composite_type_in_a_role_schema
$T1/a_view_in_pg_catalog
$T1/a_view_in_a_quoted_schema_whose_name_differs_from_public_only_in_case
$T1/a_view_that_replaces_one_in_a_role_schema_keeps_its_own_refusal
$T2
$T2/a_second_view_of_another_name
$T2/the_listed_statement_a_second_time
$T2/a_changed_statement
$T3
$T3/a_hash_index_named_claims
$T3/a_hash_index_with_no_name
$T3/a_B-tree_index,_which_keeps_the_refusal_that_asks_for_the_replay
$T3/a_unique_index,_which_keeps_its_refusal_of_the_UNIQUE_index
$T3/an_index_with_a_WHERE_predicate_keeps_that_reason
$T3/a_serial_column
$T3/a_bigserial_column_after_a_text_column
$T3/an_identity_column_keeps_its_own_reason
$T3/identity_added_to_a_column_keeps_its_own_reason
$T4
$T4/a_B-tree_index
$T4/a_hash_index
EOF
)
PRED_headmutant=""
echo "PREDICTION red (tests $red on PR head $head): unit exit 3; failed testcases exactly these $(printf '%s\n' "$PRED_red" | grep -c .):"
printf '  %s\n' "$PRED_red"
echo "PREDICTION red: every other testcase passes, including rollback_test's 'default set after a CHECK on a table the migration moves to another schema' without its CREATE SCHEMA; //:gazelle_test passes"
echo "PREDICTION green ($fix): exit 0 for the unit target, //:release_check_daemon_rollback_test, //scripts:bun_test_semantic_line_breaks_guides and //:gazelle_test; no failed testcase"
echo "PREDICTION fixmutant ($fix with createdIn's reason for a schema other than public replaced by 'cannot classify migration statement'): unit exit 3; failed testcases exactly these $(printf '%s\n' "$PRED_fixmutant" | grep -c .):"
printf '  %s\n' "$PRED_fixmutant"
echo "PREDICTION headmutant (PR head $head with the same mutation, its own tests): unit exit 0; no failed testcase, so the PR head's tests could not see a refusal as 'cannot classify' (nit N1)"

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
  local sql=packages/daemon/cmd/migration-rollback-check/sql.go
  case $name in
  fixmutant)
    mutate "$sql" 'shadow = fmt.Errorf("creates %s in a schema other than public, which can come before public on the search path \"$user\", public and take a name that the previous release writes without a schema", object)' \
      'shadow = errors.New("cannot classify migration statement")' || { eval "status_$name=UNKNOWN"; return; }
    ;;
  headmutant)
    mutate "$sql" 'if schema, name := createdIn(node); schema != ""' 'if schema, _ := createdIn(node); schema != ""' &&
      mutate "$sql" 'return result, fmt.Errorf("creates %s.%s in a schema other than public, which can come before public on the search path \"$user\", public and take a name that the previous release writes without a schema", schema, name)' \
        'return result, errors.New("cannot classify migration statement")' || { eval "status_$name=UNKNOWN"; return; }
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

phase red "$red" "$unit" //:gazelle_test
phase green "$fix" "$unit" //:release_check_daemon_rollback_test //scripts:bun_test_semantic_line_breaks_guides //:gazelle_test
phase fixmutant "$fix" "$unit"
phase headmutant "$head" "$unit"
echo "VERDICT red=$status_red green=$status_green fixmutant=$status_fixmutant headmutant=$status_headmutant (want 3 0 3 0)"
[[ $status_red == 3 && $status_green == 0 && $status_fixmutant == 3 && $status_headmutant == 0 ]]
