#!/usr/bin/env bash
# Scratch only (INFRA-10310). One Job, two batches, one Bazel server at a time.
# Batch 1, legion #19552 at fdc816d4. c78263e9 tests Tester19552's finding F9 (previousNames keeps
# the pg_temp indexes of one previous migration in the next); F9 and F10 (previousNames keeps the
# temporary relations of one previous migration in the next) are planted in sql.go. fdc816d4 keeps
# temporaryTables in step (Reviewer19552's L3): phase rl3 runs its tests on c78263e9's sql.go.
# PostgreSQL then runs each case. Batch 2, the follow-ups at b00404d1, the merge of fdc816d4, with the
# same two faults planted in names.go.
set -uo pipefail
if [[ -z ${SCHEMA_RUNS_COPY:-} ]]; then
  copy=$RUNNER_TEMP/schema-runs
  mkdir -p "$copy"
  cp .scratch-infra-10310/runs20.sh "$copy/"
  SCHEMA_RUNS_COPY=$copy exec bash "$copy/runs20.sh" "$@"
fi
unit=//packages/daemon/cmd/migration-rollback-check:migration-rollback-check_test
four=("$unit" //:release_check_daemon_rollback_test //scripts:bun_test_semantic_line_breaks_guides //:gazelle_test)
dir=packages/daemon/cmd/migration-rollback-check
h19=4cd731778c90badc4eaa1cdccd5fae25c295e625
f9test=c78263e9482a0e785f7f9e4c2f99c10c6c267605
fu=0e5aafdec8ed9df37e3480bcb10e795bd639f82f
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

TT=TestATemporaryRelationEndsWithThePreviousMigrationThatMadeIt
C1="$TT/a_table_that_takes_the_name_of_an_index_of_public,_past_a_temporary_index_of_that_name_in_each_migration"
C4="$TT/control:_a_table_of_the_name_of_a_table_of_public_that_the_second_migration_dropped,_past_a_temporary_table_of_that_name_in_the_first"
PRED_g19=""
PRED_r9="$TT
$C1"
PRED_r10="$TT
$C4"
PRED_fgreen=""
TL3=TestAnIndexOnTheNameOfAnEndedTemporaryTableRefuses
PRED_rl3="$TL3
$TL3/a_hash_index_claims_on_the_name_of_a_temporary_table_that_the_migration_dropped
$TL3/a_hash_index_claims_on_the_name_of_a_temporary_table_that_the_migration_dropped_as_pg_temp.scratch
$TL3/a_hash_index_claims_on_the_name_of_a_temporary_table_that_the_migration_renamed
$TL3/a_hash_index_claims_on_the_name_of_a_temporary_table_that_DISCARD_TEMP_ended
$TL3/a_hash_index_claims_on_the_name_of_a_temporary_table_that_DISCARD_ALL_ended
$TL3/control:_a_hash_index_claims_on_a_temporary_table_by_the_name_that_a_rename_gave_it"
PRED_f9=$PRED_r9
PRED_f10=$PRED_r10

# #19552's sql.go. F9: the tester's fault, sql.go:1022. F10: one temporary map for every migration.
F9_OLD=$'\t\tfor index := range indexes {\n\t\t\tif index[0] == "pg_temp" {'
F9_NEW=$'\t\tfor index := range indexes {\n\t\t\tif false && index[0] == "pg_temp" {'
F10A_OLD=$'\tindexes := make(map[[2]string]string)\n\tfor _, filename := range migrationOrder(slices.Collect(maps.Keys(files))) {\n\t\tparsed, err := pgquery.Parse(files[filename])\n\t\tif err != nil {\n\t\t\treturn nil, fmt.Errorf("cannot parse previous migration'
F10A_NEW=$'\tindexes := make(map[[2]string]string)\n\ttemporary := make(map[string]bool)\n\tfor _, filename := range migrationOrder(slices.Collect(maps.Keys(files))) {\n\t\tparsed, err := pgquery.Parse(files[filename])\n\t\tif err != nil {\n\t\t\treturn nil, fmt.Errorf("cannot parse previous migration'
F10B_OLD=$'\t\ttemporary := make(map[string]bool)\n\t\tfor _, statement := range parsed.GetStmts() {\n\t\t\tpublicNames(statement.GetStmt(), names, indexes, temporary)'
F10B_NEW=$'\t\tfor _, statement := range parsed.GetStmts() {\n\t\t\tpublicNames(statement.GetStmt(), names, indexes, temporary)'
# The follow-ups' names.go: the same two faults.
FF9_OLD=$'\t\tendTemporary(indexes)\n\t}\n\treturn releaseNames{names, maps.Clone(names), indexes}, nil'
FF9_NEW=$'\t}\n\treturn releaseNames{names, maps.Clone(names), indexes}, nil'
FF10A_OLD=$'\tindexes := make(map[[2]string]string)\n\tfor _, filename := range migrationOrder(slices.Collect(maps.Keys(files))) {\n\t\tparsed, err := pgquery.Parse(files[filename])\n\t\tif err != nil {\n\t\t\treturn releaseNames{}, fmt.Errorf("cannot parse previous migration'
FF10A_NEW=$'\tindexes := make(map[[2]string]string)\n\ttemporary := make(map[string]nameKind)\n\tfor _, filename := range migrationOrder(slices.Collect(maps.Keys(files))) {\n\t\tparsed, err := pgquery.Parse(files[filename])\n\t\tif err != nil {\n\t\t\treturn releaseNames{}, fmt.Errorf("cannot parse previous migration'
FF10B_OLD=$'\t\ttemporary := make(map[string]nameKind)\n\t\tfor _, statement := range parsed.GetStmts() {\n\t\t\tpublicNames(statement.GetStmt(), names, indexes, temporary)'
FF10B_NEW=$'\t\tfor _, statement := range parsed.GetStmts() {\n\t\t\tpublicNames(statement.GetStmt(), names, indexes, temporary)'

count() { printf '%s\n' "$1" | grep -c .; }
predict() {
  echo "PREDICTION $1: unit exit 3; failed testcases exactly these $(count "$2"):"
  printf '  %s\n' "$2"
}
echo "PREDICTION g19 (#19552 at $h19): exit 0 for the four targets; no failed testcase"
predict "r9 ($h19 with F9: previousNames keeps each pg_temp index into the next migration)" "$PRED_r9"
predict "r10 ($h19 with F10: previousNames keeps one temporary map for every migration)" "$PRED_r10"
predict "rl3 ($h19's tests on the sql.go of its parent $f9test, where temporaryTables only gains names)" "$PRED_rl3"
echo "PREDICTION pgl3: after a DROP TABLE scratch, a DROP TABLE pg_temp.scratch, a rename or DISCARD TEMP of the temporary scratch, 'scratch' is public.scratch; after a rename to scratch_new, 'scratch_new' is in pg_temp; DISCARD ALL fails in a transaction block; SET SCHEMA of the temporary scratch fails"
echo "PREDICTION pg: PostgreSQL 'relation \"lodge_key\" already exists' for lodge_each and lodge_second; CREATE TABLE for lodge_dropped and kept"
echo "PREDICTION fgreen (the follow-ups at $fu): exit 0 for the four targets; no failed testcase"
predict "f9 ($fu with F9 in names.go: no endTemporary at the end of a previous migration)" "$PRED_f9"
predict "f10 ($fu with F10 in names.go)" "$PRED_f10"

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
ran = {}
for test, expected in (("TestATemporaryRelationEndsWithThePreviousMigrationThatMadeIt", 5), ("TestAnIndexOnTheNameOfAnEndedTemporaryTableRefuses", 11)):
    got = sorted(c.get("name") for c in cases if c.get("name", "") == test or c.get("name", "").startswith(test + "/"))
    print(f"CASES {name} {test} ran {len(got)} testcases (want {expected}): {got}")
    if len(got) != expected:
        ran[test] = len(got)
if not cases:
    print(f"CASES {name} UNKNOWN: test.xml lists no testcase")
elif ran:
    print(f"CASES {name} UNKNOWN: a new test ran another count of testcases: {ran}")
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

phase() {
  local name=$1 commit=$2
  shift 2
  git checkout -q --force --detach "$commit" || { echo "PHASE $name: cannot check out $commit"; exit 1; }
  local ok=0
  case $name in
  r9) mutate "$dir/sql.go" "$F9_OLD" "$F9_NEW" || ok=1 ;;
  r10) { mutate "$dir/sql.go" "$F10B_OLD" "$F10B_NEW" && mutate "$dir/sql.go" "$F10A_OLD" "$F10A_NEW"; } || ok=1 ;;
  f9) mutate "$dir/names.go" "$FF9_OLD" "$FF9_NEW" || ok=1 ;;
  f10) { mutate "$dir/names.go" "$FF10B_OLD" "$FF10B_NEW" && mutate "$dir/names.go" "$FF10A_OLD" "$FF10A_NEW"; } || ok=1 ;;
  rl3) { git checkout -q "$f9test" -- "$dir/sql.go" && echo "PARENTCODE $f9test for sql.go"; } || ok=1 ;;
  esac
  if [[ $ok != 0 ]]; then
    eval "status_$name=UNKNOWN"
    git checkout -q --force --detach "$commit"
    return
  fi
  echo "PHASE $name begin $(date -u +%FT%TZ) at $(git rev-parse HEAD) dirty=$(git status --porcelain --untracked-files=no | wc -l)"
  git diff --stat | sed "s/^/PHASE $name diff /"
  bazel test --config=ci --nocache_test_results --test_output=errors "--build_metadata=COMMIT_SHA=$commit" "$@"
  local status=$?
  echo "PHASE $name end $(date -u +%FT%TZ) exit=$status"
  local var=PRED_$name
  PRED=${!var} cases "$(testlogs test.xml)" "$name"
  eval "status_$name=$status"
  git checkout -q --force --detach "$commit"
}

# PostgreSQL runs each case of the new test: each previous migration in its own session, then the
# candidate's statement. The SQL is the test's, as written at c78263e9.
LODGE=$'create table lodge (id integer);\ncreate index lodge_key on lodge (id);\ncreate temp table lodge_scratch (id integer);\n'
SCRATCH=$'create temp table lodge_scratch (id integer);\ncreate index lodge_key on lodge_scratch (id);\ndrop index lodge_key;\n'
INDEX='create table lodge_key (token text);'
SU='postgresql://postgres:ci@127.0.0.1:5432/postgres'
pgcase() {
  local name=$1 first=$2 second=$3 candidate=$4 want=$5 db=rt19_$1 got out
  PGPASSWORD=ci psql -X -q -v ON_ERROR_STOP=1 "$SU" -c "drop database if exists $db" -c "create database $db" || { echo "PG $name UNKNOWN: cannot create $db"; pg_bad=1; return; }
  local url=postgresql://postgres:ci@127.0.0.1:5432/$db
  printf '%s' "$first" | PGPASSWORD=ci psql -X -q -v ON_ERROR_STOP=1 -1 "$url" || { echo "PG $name UNKNOWN: the first migration failed"; pg_bad=1; return; }
  printf '%s' "$second" | PGPASSWORD=ci psql -X -q -v ON_ERROR_STOP=1 -1 "$url" || { echo "PG $name UNKNOWN: the second migration failed"; pg_bad=1; return; }
  PGPASSWORD=ci psql -X -At "$url" -c "select n.nspname || '.' || c.relname || ' ' || c.relkind from pg_class c join pg_namespace n on n.oid = c.relnamespace where c.relname in ('lodge_key', 'kept') order by 1" | sed "s/^/PG $name catalog /"
  if out=$(PGPASSWORD=ci psql -X -v ON_ERROR_STOP=1 "$url" -c "$candidate" 2>&1); then got=created; else got=$out; fi
  echo "PG $name candidate: $got"
  if [[ $want == created && $got == created ]] || [[ $want != created && $got == *"$want"* ]]; then
    echo "PG $name MATCH"
  else
    echo "PG $name MISMATCH want $want"
    pg_bad=1
  fi
}

phase g19 "$h19" "${four[@]}"
phase r9 "$h19" "$unit"
phase r10 "$h19" "$unit"
phase rl3 "$h19" "$unit"
pg_bad=0
echo "PHASE pg begin $(date -u +%FT%TZ) $(psql --version 2>&1)"
pgcase lodge_each "${LODGE}create index lodge_key on lodge_scratch (id);"$'\n' "$SCRATCH" "$INDEX" 'relation "lodge_key" already exists'
pgcase lodge_second "$LODGE" "$SCRATCH" "$INDEX" 'relation "lodge_key" already exists'
pgcase lodge_dropped "$LODGE" $'drop index lodge_key;\n' "$INDEX" created
pgcase kept $'create table kept (id integer);\ncreate temp table kept (id integer);\n' $'drop table kept;\n' 'create table kept (id integer);' created
status_pg=$pg_bad
echo "PHASE pg end $(date -u +%FT%TZ) exit=$status_pg"
# pgl3: one database with a table public.scratch and a schema side. Each case runs in one session and
# one transaction (psql -1), as a migration does, and reads where 'scratch' or 'scratch_new' resolves.
pgl3_bad=0
L3URL=postgresql://postgres:ci@127.0.0.1:5432/rt19_l3
WHERE="select n.nspname from pg_catalog.pg_class c join pg_catalog.pg_namespace n on n.oid = c.relnamespace where c.oid = 'scratch'::regclass;"
WHERE_NEW="select n.nspname from pg_catalog.pg_class c join pg_catalog.pg_namespace n on n.oid = c.relnamespace where c.oid = 'scratch_new'::regclass;"
pgl3() {
  local name=$1 sql=$2 want=$3 out
  out=$(printf '%s\n' "$sql" | PGPASSWORD=ci psql -X -At -v ON_ERROR_STOP=1 -1 "$L3URL" 2>&1)
  printf '%s\n' "$out" | sed "s/^/PG $name out /"
  if [[ $want == pg_temp_ ]] && printf '%s\n' "$out" | grep -qx 'pg_temp_[0-9]*'; then
    echo "PG $name MATCH"
  elif [[ $want != pg_temp_ ]] && printf '%s\n' "$out" | grep -qxF -- "$want"; then
    echo "PG $name MATCH"
  elif [[ $want != pg_temp_ && $want != public ]] && printf '%s\n' "$out" | grep -qF -- "$want"; then
    echo "PG $name MATCH"
  else
    echo "PG $name MISMATCH want $want"
    pgl3_bad=1
  fi
}
echo "PHASE pgl3 begin $(date -u +%FT%TZ)"
if PGPASSWORD=ci psql -X -q -v ON_ERROR_STOP=1 "$SU" -c "drop database if exists rt19_l3" -c "create database rt19_l3" &&
  PGPASSWORD=ci psql -X -q -v ON_ERROR_STOP=1 "$L3URL" -c "create table public.scratch (token text)" -c "create schema side"; then
  T3='create temp table scratch (token text);'
  pgl3 control_temp "$T3
$WHERE" pg_temp_
  pgl3 dropped "$T3
drop table scratch;
$WHERE" public
  pgl3 dropped_pg_temp "$T3
drop table pg_temp.scratch;
$WHERE" public
  pgl3 renamed "$T3
alter table scratch rename to scratch_old;
$WHERE" public
  pgl3 renamed_to "$T3
alter table scratch rename to scratch_new;
$WHERE_NEW" pg_temp_
  pgl3 discard_temp "$T3
discard temp;
$WHERE" public
  pgl3 discard_all "$T3
discard all;" 'DISCARD ALL cannot run inside a transaction block'
  pgl3 set_schema "$T3
alter table scratch set schema side;" 'cannot move objects into or out of temporary schemas'
else
  echo "PG pgl3 UNKNOWN: cannot make database rt19_l3"
  pgl3_bad=1
fi
status_pgl3=$pgl3_bad
echo "PHASE pgl3 end $(date -u +%FT%TZ) exit=$status_pgl3"
bazel shutdown
echo "SCRATCH batch 1 done; bazel shut down $(date -u +%FT%TZ)"
git checkout -q --force --detach "$fu" && setup
phase fgreen "$fu" "${four[@]}"
phase f9 "$fu" "$unit"
phase f10 "$fu" "$unit"
bazel shutdown
echo "SCRATCH bazel shut down $(date -u +%FT%TZ); cgroup max $(cat /sys/fs/cgroup/memory.max 2>/dev/null)"
got="$status_g19 $status_r9 $status_r10 $status_rl3 $status_pg $status_pgl3 $status_fgreen $status_f9 $status_f10"
want="0 3 3 3 0 0 0 3 3"
echo "VERDICT g19 r9 r10 rl3 pg pgl3 fgreen f9 f10 = $got (want $want; read the CASES and PG lines)"
[[ $got == "$want" ]]
