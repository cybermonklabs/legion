#!/usr/bin/env bash
# Scratch only (INFRA-10310, follow-ups of legion #19552: bot review 6586621472 and Reviewer19552's
# findings at f10cc374). One Job: red for each fix commit (its tests on its parent's code), green at
# the head with the guides, gazelle and release checks, the test-only commit against a planted defect,
# and mutants of the fixes that each must fail the cases they name. The script copies itself out of
# the tree first, because it checks out other commits.
set -uo pipefail
if [[ -z ${SCHEMA_RUNS_COPY:-} ]]; then
  copy=$RUNNER_TEMP/schema-runs
  mkdir -p "$copy"
  cp .scratch-infra-10310/followups-runs.sh "$copy/"
  SCHEMA_RUNS_COPY=$copy exec bash "$copy/followups-runs.sh" "$@"
fi
unit=//packages/daemon/cmd/migration-rollback-check:migration-rollback-check_test
dir=packages/daemon/cmd/migration-rollback-check
kinds=a76dff9b888cb6662316d83c9801cf4bad7cd494
temp=5bbcf032302583abfff2e4fcceed1b24252f078f
l1=b566516ef8041a9b353498688267194c6c87b059
using=db9fd01c4a0f98afcc0160cc179a4a3515959a59
nit2=57fba751ada00ce915dc7c7d0b4a70adb6cfebb3
head=dfa62d11b8c39934ae84c666d7580ad3083cbd8c
bindir=$RUNNER_TEMP/scratch-bin
mkdir -p "$bindir"
# shellcheck source=/dev/null
source .github/scripts/ci-tools.sh
ci_tools_fetch bazel "$bindir/bazel" || exit 70
chmod 755 "$bindir/bazel"
export PATH=$bindir:$PATH
/work/bin/rt-npm-cache bun install --frozen-lockfile --ignore-scripts || exit 70
echo "SCRATCH head=$(git rev-parse HEAD) parent=$(git rev-parse HEAD^)"

T5=TestAnUnqualifiedCreateOfANameThePreviousReleaseHasRefuses
TI=TestAnIndexOrASequenceInASchemaOtherThanPublicRefuses
TE=TestAnEarlierNewMigrationCanFreeANameOfThePreviousRelease
# Each prediction is the exact set of failed testcase names in the unit target's test.xml.
PRED_redkinds="$T5
$T5/control:_a_hash_index_of_the_name_of_an_enum
$T5/control:_an_enum_of_the_name_of_an_index
$T5/control:_an_enum_of_the_name_of_a_sequence
$T5/a_table_that_takes_the_name_a_table_was_renamed_to_past_a_temporary_enum_of_its_old_name
$T5/control:_a_table_of_the_name_a_table_was_renamed_from_past_a_temporary_enum_of_that_name
$T5/control:_a_table_of_the_name_of_a_table_dropped_past_a_temporary_enum_of_its_name"
PRED_redtemp="$T5
$T5/control:_a_table_of_the_name_of_a_table_dropped_after_DISCARD_TEMP_ended_its_temporary_namesake
$T5/control:_a_table_of_the_name_of_a_table_dropped_after_DISCARD_ALL_ended_its_temporary_namesake
$T5/a_hash_index_that_takes_the_name_claims_on_a_table_of_the_name_of_a_temporary_table_that_a_DROP_ended
$T5/a_hash_index_that_takes_the_name_claims_on_a_table_of_the_name_of_a_temporary_table_that_was_renamed
$T5/a_hash_index_that_takes_the_name_claims_on_a_table_of_the_name_of_a_temporary_table_that_DISCARD_TEMP_ended
$T5/a_hash_index_that_takes_the_name_claims_on_a_table_of_the_name_of_a_temporary_table_that_DISCARD_ALL_ended
$T5/control:_a_hash_index_claims_on_a_temporary_table_created_as_a_query"
PRED_redl1="$T5
$T5/control:_an_index_of_the_name_of_an_index_that_the_migration_dropped
$T5/control:_a_hash_index_of_the_name_of_an_index_that_the_migration_renamed
$T5/control:_an_identity_column_whose_sequence_has_the_name_of_a_sequence_that_the_migration_dropped
$T5/control:_an_enum_of_the_name_of_an_enum_that_the_migration_dropped
$TE
$TE/an_index_of_the_name_of_an_index_that_an_earlier_new_migration_dropped"
PRED_redusing="$TI
$TI/control:_a_PRIMARY_KEY_with_no_name_added_USING_INDEX_to_a_table_of_a_role_schema_refuses_only_as_a_constraint
$TI/control:_a_UNIQUE_constraint_with_no_name_added_USING_INDEX_to_a_table_of_a_role_schema_refuses_only_as_a_constraint"
PRED_green=""
PRED_n2old=""
PRED_n2new="$TI
$TI/control:_a_UNIQUE_constraint_added_to_a_table_of_public_refuses_only_as_a_constraint"
PRED_mkindcollide="$T5
$T5/control:_a_hash_index_of_the_name_of_an_enum
$T5/control:_an_enum_of_the_name_of_an_index
$T5/control:_an_enum_of_the_name_of_a_sequence"
PRED_mtempkind="$T5
$T5/a_table_that_takes_the_name_a_table_was_renamed_to_past_a_temporary_enum_of_its_old_name
$T5/control:_a_table_of_the_name_a_table_was_renamed_from_past_a_temporary_enum_of_that_name
$T5/control:_a_table_of_the_name_of_a_table_dropped_past_a_temporary_enum_of_its_name"
PRED_mindextaken="$T5
$T5/a_hash_index_that_takes_the_name_of_an_index_that_has_the_name_of_an_enum"
PRED_mdiscard="$T5
$T5/a_table_that_takes_the_name_of_a_table_whose_temporary_namesake_DISCARD_PLANS_keeps
$T5/control:_a_hash_index_claims_on_a_temporary_table_after_DISCARD_PLANS"
PRED_mtempfollow="$T5
$T5/a_hash_index_that_takes_the_name_claims_on_a_table_of_the_name_of_a_temporary_enum"
PRED_mcarry="$TE
$TE/an_index_of_the_name_of_an_index_that_an_earlier_new_migration_dropped"
PRED_mview="$T5
$T5/control:_an_index_of_the_name_of_an_index_that_the_migration_dropped
$T5/control:_a_hash_index_of_the_name_of_an_index_that_the_migration_renamed
$T5/control:_an_identity_column_whose_sequence_has_the_name_of_a_sequence_that_the_migration_dropped
$T5/control:_an_enum_of_the_name_of_an_enum_that_the_migration_dropped
$TE
$TE/an_index_of_the_name_of_an_index_that_an_earlier_new_migration_dropped"
N2_OLD='		case schema == "public", schema == "pg_temp", temporarySchema(schema) && created.kind != plainType:'
N2_NEW='		case schema == "public" && created.name == "probe_token":
			reasons = append(reasons, "mutant")
		case schema == "public", schema == "pg_temp", temporarySchema(schema) && created.kind != plainType:'
KINDCOLLIDE_OLD='names.taken(created.name)&created.kind.collides() != 0'
KINDCOLLIDE_NEW='names.taken(created.name) != 0'
TEMPKIND_OLD='if schema == "" && temporary[name]&kinds != 0 {'
TEMPKIND_NEW='if schema == "" && temporary[name] != 0 {'
INDEXTAKEN_OLD='if index != "" && !indexed && in(schema)[index]&relationKinds == 0 {'
INDEXTAKEN_NEW='if index != "" && !indexed && in(schema)[index] == 0 {'
DISCARD_OLD='target == pgquery.DiscardMode_DISCARD_TEMP || target == pgquery.DiscardMode_DISCARD_ALL {'
DISCARD_NEW='target == pgquery.DiscardMode_DISCARD_TEMP || target != pgquery.DiscardMode_DISCARD_TEMP {'
TEMPFOLLOW_OLD='index := table(rel, rel.GetSchemaname() == "" && temporary[rel.GetRelname()]&relationKinds != 0)'
TEMPFOLLOW_NEW='index := table(rel, rel.GetSchemaname() == "" && temporary[rel.GetRelname()] != 0)'
CARRY_OLD='if part.names.public != nil {'
CARRY_NEW='if false && part.names.public != nil {'
VIEW_OLD='return names.previous[name] & names.public[name]'
VIEW_NEW='return names.previous[name]'
count() { printf '%s\n' "$1" | grep -c .; }
predict() {
  echo "PREDICTION $1: unit exit 3; failed testcases exactly these $(count "$2"):"
  printf '  %s\n' "$2"
}
predict "redkinds (tests of $kinds on its parent's code)" "$PRED_redkinds"
predict "redtemp (tests of $temp on its parent's code)" "$PRED_redtemp"
predict "redl1 (tests of $l1 on its parent's code)" "$PRED_redl1"
predict "redusing (tests of $using on its parent's code)" "$PRED_redusing"
echo "PREDICTION green ($head): exit 0 for the unit target, //:release_check_daemon_rollback_test, //scripts:bun_test_semantic_line_breaks_guides and //:gazelle_test; no failed testcase"
echo "PREDICTION n2old ($head code with a refusal with a finding for probe_token on public, and the test file before $nit2): exit 0; no failed testcase"
predict "n2new ($head with the same planted refusal and its own test file)" "$PRED_n2new"
predict "mkindcollide ($head with shadowOf refusing a name of any kind)" "$PRED_mkindcollide"
predict "mtempkind ($head with publicNames finding a temporary name of any kind)" "$PRED_mtempkind"
predict "mindextaken ($head with publicNames adding no index whose name public has for a type)" "$PRED_mindextaken"
predict "mdiscard ($head with each DISCARD ending the temporary relations)" "$PRED_mdiscard"
predict "mtempfollow ($head with createdRelations counting a temporary type as the index's table)" "$PRED_mtempfollow"
predict "mcarry ($head with each new migration starting from the previous release's names)" "$PRED_mcarry"
predict "mview ($head with shadowOf reading the previous release's names only)" "$PRED_mview"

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

# parentcode COMMIT: the code of COMMIT's parent under COMMIT's tests.
parentcode() {
  git checkout -q "$1^" -- "$dir/sql.go" "$dir/names.go" "$dir/main.go" || return 1
  echo "PARENTCODE $1^ for sql.go names.go main.go"
}

phase() {
  local name=$1 commit=$2
  shift 2
  git checkout -q --force --detach "$commit" || { echo "PHASE $name: cannot check out $commit"; exit 1; }
  local ok=0
  case $name in
  redkinds | redtemp | redl1 | redusing) parentcode "$commit" || ok=1 ;;
  n2old) { git checkout -q "$nit2^" -- "$dir/schema_test.go" && mutate "$dir/names.go" "$N2_OLD" "$N2_NEW"; } || ok=1 ;;
  n2new) mutate "$dir/names.go" "$N2_OLD" "$N2_NEW" || ok=1 ;;
  mkindcollide) mutate "$dir/names.go" "$KINDCOLLIDE_OLD" "$KINDCOLLIDE_NEW" || ok=1 ;;
  mtempkind) mutate "$dir/names.go" "$TEMPKIND_OLD" "$TEMPKIND_NEW" || ok=1 ;;
  mindextaken) mutate "$dir/names.go" "$INDEXTAKEN_OLD" "$INDEXTAKEN_NEW" || ok=1 ;;
  mdiscard) mutate "$dir/names.go" "$DISCARD_OLD" "$DISCARD_NEW" || ok=1 ;;
  mtempfollow) mutate "$dir/names.go" "$TEMPFOLLOW_OLD" "$TEMPFOLLOW_NEW" || ok=1 ;;
  mcarry) mutate "$dir/main.go" "$CARRY_OLD" "$CARRY_NEW" || ok=1 ;;
  mview) mutate "$dir/names.go" "$VIEW_OLD" "$VIEW_NEW" || ok=1 ;;
  esac
  if [[ $ok != 0 ]]; then
    eval "status_$name=UNKNOWN"
    git checkout -q --force --detach "$commit"
    return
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

phase redkinds "$kinds" "$unit"
phase redtemp "$temp" "$unit"
phase redl1 "$l1" "$unit"
phase redusing "$using" "$unit"
phase green "$head" "$unit" //:release_check_daemon_rollback_test //scripts:bun_test_semantic_line_breaks_guides //:gazelle_test
phase n2old "$head" "$unit"
phase n2new "$head" "$unit"
phase mkindcollide "$head" "$unit"
phase mtempkind "$head" "$unit"
phase mindextaken "$head" "$unit"
phase mdiscard "$head" "$unit"
phase mtempfollow "$head" "$unit"
phase mcarry "$head" "$unit"
phase mview "$head" "$unit"
all="redkinds=$status_redkinds redtemp=$status_redtemp redl1=$status_redl1 redusing=$status_redusing green=$status_green n2old=$status_n2old n2new=$status_n2new"
all+=" mkindcollide=$status_mkindcollide mtempkind=$status_mtempkind mindextaken=$status_mindextaken mdiscard=$status_mdiscard mtempfollow=$status_mtempfollow mcarry=$status_mcarry mview=$status_mview"
echo "VERDICT $all (want 3 3 3 3 0 0 3 3 3 3 3 3 3 3)"
[[ "$status_redkinds $status_redtemp $status_redl1 $status_redusing $status_green $status_n2old $status_n2new" == "3 3 3 3 0 0 3" ]] &&
  [[ "$status_mkindcollide $status_mtempkind $status_mindextaken $status_mdiscard $status_mtempfollow $status_mcarry $status_mview" == "3 3 3 3 3 3 3" ]]
