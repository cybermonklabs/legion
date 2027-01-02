#!/usr/bin/env bash
# Scratch only (INFRA-10310). One Job, two batches, one Bazel server at a time.
# Batch 1, the follow-ups of legion #19552 at a26b065f: run16 found the control "an index of the name of
# an index that the migration dropped" refused by the B-tree rule, so 0a1e0e98 makes it a hash index.
# This batch re-runs each run16 phase that control spoiled. Batch 2, legion #20851 at 60387784: the merge
# 6ccfd975 of main 3c6be503 (which holds #20733) and Reviewer19552's nit (a missing middle migration).
set -uo pipefail
if [[ -z ${SCHEMA_RUNS_COPY:-} ]]; then
  copy=$RUNNER_TEMP/schema-runs
  mkdir -p "$copy"
  cp .scratch-infra-10310/runs17.sh .scratch-infra-10310/nit2.diff "$copy/"
  SCHEMA_RUNS_COPY=$copy exec bash "$copy/runs17.sh" "$@"
fi
unit=//packages/daemon/cmd/migration-rollback-check:migration-rollback-check_test
four=("$unit" //:release_check_daemon_rollback_test //scripts:bun_test_semantic_line_breaks_guides //:gazelle_test)
dir=packages/daemon/cmd/migration-rollback-check
base_go=packages/daemon/internal/store/migrationtest/base.go
l1=b566516ef8041a9b353498688267194c6c87b059
using=db9fd01c4a0f98afcc0160cc179a4a3515959a59
fu=a26b065f123596e4df21d85bdc97d78e5f6773be
merge20=6ccfd97592fc3649b61ec4254d9a235cfd0e6369
head20=603877846568fb6fa1147088652962a734e46213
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

T5=TestAnUnqualifiedCreateOfANameThePreviousReleaseHasRefuses
TI=TestAnIndexOrASequenceInASchemaOtherThanPublicRefuses
TE=TestAnEarlierNewMigrationCanFreeANameOfThePreviousRelease
TB=TestTheReplayGivesThePreviousStoreTestsTheChangeBaseOfThePreviousRelease
DROPPED="$T5/control:_a_hash_index_of_the_name_of_an_index_that_the_migration_dropped"
PRED_redl1b="$T5
$DROPPED
$T5/control:_a_hash_index_of_the_name_of_an_index_that_the_migration_renamed
$T5/control:_an_identity_column_whose_sequence_has_the_name_of_a_sequence_that_the_migration_dropped
$T5/control:_an_enum_of_the_name_of_an_enum_that_the_migration_dropped
$TE
$TE/an_index_of_the_name_of_an_index_that_an_earlier_new_migration_dropped"
PRED_redusingb="$TI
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
$DROPPED
$T5/control:_a_hash_index_of_the_name_of_an_index_that_the_migration_renamed
$T5/control:_an_identity_column_whose_sequence_has_the_name_of_a_sequence_that_the_migration_dropped
$T5/control:_an_enum_of_the_name_of_an_enum_that_the_migration_dropped
$TE
$TE/an_index_of_the_name_of_an_index_that_an_earlier_new_migration_dropped"
PRED_p20merge=""
PRED_p20head=""
PRED_BASE="$TB
$TB/untouched_schema
$TB/candidate-migrated_schema"
PRED_p20midold=$PRED_BASE
PRED_p20midnew=$PRED_BASE
PRED_p20extranew=$PRED_BASE
PRED_p20lastnew=$PRED_BASE
# MSG_<phase>: a text that test.log must hold; NOMSG_<phase>: a text that it must not hold.
MSG_p20midold="the first that differs: migration 1 is 0003_launch_uncertain.up.sql; its name differs from the previous release's 0002_claims.up.sql"
MSG_p20midnew="the first that differs: migration 1 is missing; the previous release's is 0002_claims.up.sql"
NOMSG_p20midnew="its name differs"
MSG_p20extranew="the first that differs: migration 1, 0001_extra.up.sql, is not in the previous release"
NOMSG_p20extranew="its name differs"
MSG_p20lastnew="is missing; the previous release's is 29991230000000_replay_previous_only.up.sql"
CONTROL_OLD='		{"control: an index of the name of an index that the migration dropped", dropIndex + "\n" + recreateIndex, [][2]string{{"DROP", dropIndex}}, nil},'
CONTROL_NEW='		{"control: a hash index of the name of an index that the migration dropped", probe + "\n" + dropIndex + "\n" + indexOfIndex, [][2]string{{"DROP", dropIndex}}, nil},'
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
LOAD_OLD='	base, err := migrations.Load(files)
'
MID_NEW='	base, err := migrations.Load(files)
	if len(base) > 2 {
		base = append(base[:1:1], base[2:]...)
	}
'
EXTRA_NEW='	base, err := migrations.Load(files)
	if len(base) > 2 {
		base = append(base[:1:1], append([]migrations.Migration{{Name: "0001_extra.up.sql"}}, base[1:]...)...)
	}
'
LAST_NEW='	base, err := migrations.Load(files)
	if len(base) > 2 {
		base = base[:len(base)-1]
	}
'
count() { printf '%s\n' "$1" | grep -c .; }
predict() {
  echo "PREDICTION $1: unit exit 3; failed testcases exactly these $(count "$2"):"
  printf '  %s\n' "$2"
}
predict "redl1b (tests of $l1 with the hash-index control of 0a1e0e98, on its parent's code)" "$PRED_redl1b"
predict "redusingb (tests of $using with the same control, on its parent's code)" "$PRED_redusingb"
echo "PREDICTION green ($fu): exit 0 for the four targets; no failed testcase"
echo "PREDICTION n2old ($fu with a refusal with a finding for probe_token on public, and nit 2's test change reversed): exit 0; no failed testcase"
predict "n2new ($fu with the same planted refusal)" "$PRED_n2new"
for m in mkindcollide mtempkind mindextaken mdiscard mtempfollow mcarry mview; do
  var=PRED_$m
  predict "$m ($fu, mutant)" "${!var}"
done
echo "PREDICTION p20merge (#20851's main merge $merge20): exit 0 for the four targets; no failed testcase"
echo "PREDICTION p20head (#20851's head $head20): exit 0 for the four targets; no failed testcase"
predict "p20midold ($merge20 with LoadBase leaving out migration 1, 0002_claims; old message: \"$MSG_p20midold\")" "$PRED_p20midold"
predict "p20midnew ($head20 with the same fault; message \"$MSG_p20midnew\", and no \"$NOMSG_p20midnew\")" "$PRED_p20midnew"
predict "p20extranew ($head20 with LoadBase adding 0001_extra.up.sql at place 1; message \"$MSG_p20extranew\", and no \"$NOMSG_p20extranew\")" "$PRED_p20extranew"
predict "p20lastnew ($head20 with LoadBase leaving out its last migration; message \"$MSG_p20lastnew\")" "$PRED_p20lastnew"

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

# messages PHASE LOG: MSG_<phase> must be in the log, NOMSG_<phase> must not.
messages() {
  local name=$1 log=$2 must=MSG_$1 mustnot=NOMSG_$1
  [[ -n ${!must:-} || -n ${!mustnot:-} ]] || return 0
  if [[ ! -s $log ]]; then
    echo "MSG $name UNKNOWN: no test.log at $log"
    return
  fi
  if [[ -n ${!must:-} ]]; then
    if grep -qF -- "${!must}" "$log"; then echo "MSG $name MATCH holds: ${!must}"; else echo "MSG $name MISMATCH lacks: ${!must}"; fi
    grep -F "the first that differs" "$log" | sed 's/^ *//' | sort -u | head -n 3 | sed "s/^/MSG $name LINE /"
  fi
  if [[ -n ${!mustnot:-} ]]; then
    if grep -qF -- "${!mustnot}" "$log"; then echo "MSG $name MISMATCH holds: ${!mustnot}"; else echo "MSG $name MATCH lacks: ${!mustnot}"; fi
  fi
}

testlogs() {
  printf '%s/packages/daemon/cmd/migration-rollback-check/migration-rollback-check_test/%s' "$(bazel info bazel-testlogs 2>/dev/null)" "$1"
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
  redl1b | redusingb) { mutate "$dir/schema_test.go" "$CONTROL_OLD" "$CONTROL_NEW" && parentcode "$commit"; } || ok=1 ;;
  n2old) { git apply -R "$SCHEMA_RUNS_COPY/nit2.diff" && echo "REVERSED nit 2's test change" && mutate "$dir/names.go" "$N2_OLD" "$N2_NEW"; } || ok=1 ;;
  n2new) mutate "$dir/names.go" "$N2_OLD" "$N2_NEW" || ok=1 ;;
  mkindcollide) mutate "$dir/names.go" "$KINDCOLLIDE_OLD" "$KINDCOLLIDE_NEW" || ok=1 ;;
  mtempkind) mutate "$dir/names.go" "$TEMPKIND_OLD" "$TEMPKIND_NEW" || ok=1 ;;
  mindextaken) mutate "$dir/names.go" "$INDEXTAKEN_OLD" "$INDEXTAKEN_NEW" || ok=1 ;;
  mdiscard) mutate "$dir/names.go" "$DISCARD_OLD" "$DISCARD_NEW" || ok=1 ;;
  mtempfollow) mutate "$dir/names.go" "$TEMPFOLLOW_OLD" "$TEMPFOLLOW_NEW" || ok=1 ;;
  mcarry) mutate "$dir/main.go" "$CARRY_OLD" "$CARRY_NEW" || ok=1 ;;
  mview) mutate "$dir/names.go" "$VIEW_OLD" "$VIEW_NEW" || ok=1 ;;
  p20midold | p20midnew) mutate "$base_go" "$LOAD_OLD" "$MID_NEW" || ok=1 ;;
  p20extranew) mutate "$base_go" "$LOAD_OLD" "$EXTRA_NEW" || ok=1 ;;
  p20lastnew) mutate "$base_go" "$LOAD_OLD" "$LAST_NEW" || ok=1 ;;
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
  PRED=${!var} cases "$(testlogs test.xml)" "$name"
  messages "$name" "$(testlogs test.log)"
  eval "status_$name=$status"
  git checkout -q --force --detach "$commit"
}

phase redl1b "$l1" "$unit"
phase redusingb "$using" "$unit"
phase green "$fu" "${four[@]}"
phase n2old "$fu" "$unit"
phase n2new "$fu" "$unit"
for m in mkindcollide mtempkind mindextaken mdiscard mtempfollow mcarry mview; do
  phase "$m" "$fu" "$unit"
done
bazel shutdown
echo "SCRATCH batch 1 done; bazel shut down $(date -u +%FT%TZ)"
git checkout -q --force --detach "$head20" && setup
phase p20merge "$merge20" "${four[@]}"
phase p20head "$head20" "${four[@]}"
phase p20midold "$merge20" "$unit"
for m in p20midnew p20extranew p20lastnew; do
  phase "$m" "$head20" "$unit"
done
bazel shutdown
echo "SCRATCH bazel shut down $(date -u +%FT%TZ); cgroup max $(cat /sys/fs/cgroup/memory.max 2>/dev/null)"
got="$status_redl1b $status_redusingb $status_green $status_n2old $status_n2new $status_mkindcollide $status_mtempkind $status_mindextaken $status_mdiscard $status_mtempfollow $status_mcarry $status_mview $status_p20merge $status_p20head $status_p20midold $status_p20midnew $status_p20extranew $status_p20lastnew"
want="3 3 0 0 3 3 3 3 3 3 3 3 0 0 3 3 3 3"
echo "VERDICT redl1b redusingb green n2old n2new mkindcollide mtempkind mindextaken mdiscard mtempfollow mcarry mview p20merge p20head p20midold p20midnew p20extranew p20lastnew = $got (want $want; read the CASES and MSG lines)"
[[ $got == "$want" ]]
