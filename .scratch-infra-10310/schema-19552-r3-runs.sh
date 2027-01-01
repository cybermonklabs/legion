#!/usr/bin/env bash
# Scratch only (INFRA-10310, legion #19552 round 3: reviewer note T1 and tester gap G1/G2): red at the
# test commit on the earlier head's code, green at the fix, and mutants of the fix that each must fail
# the cases they name, plus both schemaChange mutants at the earlier head b79ae25a with its own tests
# (the gap: they pass). One Job. The script copies itself out of the tree first, because it checks
# out other commits.
set -uo pipefail
if [[ -z ${SCHEMA_RUNS_COPY:-} ]]; then
  copy=$RUNNER_TEMP/schema-runs
  mkdir -p "$copy"
  cp .scratch-infra-10310/schema-19552-r3-runs.sh "$copy/"
  SCHEMA_RUNS_COPY=$copy exec bash "$copy/schema-19552-r3-runs.sh" "$@"
fi
unit=//packages/daemon/cmd/migration-rollback-check:migration-rollback-check_test
old=b79ae25a49d1cb3f11fbfea7c101ab3ef803f447
red=563471daebc0
fix=6c6d92958de6
bindir=$RUNNER_TEMP/scratch-bin
mkdir -p "$bindir"
# shellcheck source=/dev/null
source .github/scripts/ci-tools.sh
ci_tools_fetch bazel "$bindir/bazel" || exit 70
chmod 755 "$bindir/bazel"
export PATH=$bindir:$PATH
/work/bin/rt-npm-cache bun install --frozen-lockfile --ignore-scripts || exit 70
red=$(git rev-parse "$red") fix=$(git rev-parse "$fix")
echo "SCRATCH head=$(git rev-parse HEAD) parent=$(git rev-parse HEAD^) red=$red fix=$fix old-pr-head=$old"

T2=TestARecordAcceptsOnlyTheStatementsItLists
T5=TestAnUnqualifiedCreateOfANameThePreviousReleaseHasRefuses
T6=TestTheStoreTablesOfTheShippedMigrationsAreNamesThePreviousReleaseHas
# Each prediction is the exact set of failed testcase names in the unit target's test.xml.
PRED_red="$T5
$T5/a_view_that_takes_the_name_claims
$T5/a_table_created_only_if_it_does_not_exist_that_takes_the_name_claims
$T5/a_table_that_takes_the_name_claims
$T5/an_enum_that_takes_the_name_of_an_enum
$T5/a_composite_type_that_takes_the_name_of_a_table
$T5/a_table_that_takes_the_name_a_table_was_renamed_to
$T5/a_record_that_lists_the_finding_accepts_the_table
$T6"
PRED_green=""
PRED_grantmutant="$T2
$T2/control:_a_REVOKE_on_a_schema_other_than_public"
PRED_ownermutant="$T2
$T2/control:_an_owner_change_of_public"
PRED_keepnames="$T5
$T5/control:_a_table_of_a_name_the_previous_release_dropped
$T5/control:_a_table_of_the_name_a_table_was_renamed_from"
PRED_tempmutant="$T5
$T5/control:_a_temporary_table"
PRED_oldmutants=""
GRANT_OLD='if grant := stmt.GetGrantStmt(); grant.GetIsGrant() && grant.GetObjtype() == pgquery.ObjectType_OBJECT_SCHEMA {'
GRANT_NEW='if grant := stmt.GetGrantStmt(); grant.GetObjtype() == pgquery.ObjectType_OBJECT_SCHEMA {'
OWNER_OLD='if name := owner.GetObject().GetString_().GetSval(); name != "public" {'
OWNER_NEW='if name := owner.GetObject().GetString_().GetSval(); name != "" {'
KEEP_OLD='delete(names, name)'
KEEP_NEW='_ = names'
TEMP_OLD='if rel.GetSchemaname() != "" || rel.GetRelpersistence() == "t" {'
TEMP_NEW='if rel.GetSchemaname() != "" {'
count() { printf '%s\n' "$1" | grep -c .; }
predict() {
  echo "PREDICTION $1: unit exit 3; failed testcases exactly these $(count "$2"):"
  printf '  %s\n' "$2"
}
predict "red (tests $red on the earlier head's code)" "$PRED_red"
echo "PREDICTION red: every other testcase passes, including the new REVOKE and owner-of-public controls of $T2"
echo "PREDICTION green ($fix): exit 0 for the unit target, //:release_check_daemon_rollback_test, //scripts:bun_test_semantic_line_breaks_guides and //:gazelle_test; no failed testcase"
predict "grantmutant ($fix with schemaChange's GetIsGrant check dropped, so a REVOKE on a schema counts as a GRANT)" "$PRED_grantmutant"
predict "ownermutant ($fix with the OWNER branch's name != \"public\" changed to name != \"\", so an owner change of public refuses)" "$PRED_ownermutant"
predict "keepnames ($fix with publicNames removing no name on DROP, RENAME or SET SCHEMA)" "$PRED_keepnames"
predict "tempmutant ($fix with unqualifiedCreate giving the name of a temporary table)" "$PRED_tempmutant"
echo "PREDICTION oldmutants (earlier PR head $old with the grant and owner mutations, its own tests): unit exit 0; no failed testcase, so the earlier head's tests could not see either exemption"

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
  grantmutant)
    mutate "$sql" "$GRANT_OLD" "$GRANT_NEW" || { eval "status_$name=UNKNOWN"; return; }
    ;;
  ownermutant)
    mutate "$sql" "$OWNER_OLD" "$OWNER_NEW" || { eval "status_$name=UNKNOWN"; return; }
    ;;
  keepnames)
    mutate "$sql" "$KEEP_OLD" "$KEEP_NEW" || { eval "status_$name=UNKNOWN"; return; }
    ;;
  tempmutant)
    mutate "$sql" "$TEMP_OLD" "$TEMP_NEW" || { eval "status_$name=UNKNOWN"; return; }
    ;;
  oldmutants)
    { mutate "$sql" "$GRANT_OLD" "$GRANT_NEW" && mutate "$sql" "$OWNER_OLD" "$OWNER_NEW"; } || { eval "status_$name=UNKNOWN"; return; }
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

phase red "$red" "$unit"
phase green "$fix" "$unit" //:release_check_daemon_rollback_test //scripts:bun_test_semantic_line_breaks_guides //:gazelle_test
phase grantmutant "$fix" "$unit"
phase ownermutant "$fix" "$unit"
phase keepnames "$fix" "$unit"
phase tempmutant "$fix" "$unit"
phase oldmutants "$old" "$unit"
echo "VERDICT red=$status_red green=$status_green grantmutant=$status_grantmutant ownermutant=$status_ownermutant keepnames=$status_keepnames tempmutant=$status_tempmutant oldmutants=$status_oldmutants (want 3 0 3 3 3 3 0)"
[[ $status_red == 3 && $status_green == 0 && $status_grantmutant == 3 && $status_ownermutant == 3 && $status_keepnames == 3 && $status_tempmutant == 3 && $status_oldmutants == 0 ]]
