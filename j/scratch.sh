#!/usr/bin/env bash
# usage: scratch.sh <base commit> <branch suffix> [no-propagate]  -> pushes scratch/infra-10507-floor-drops-tester-<suffix>, prints the commit
set -euo pipefail
base=$1 suffix=$2 control=${3:-}
D=/legion/scratch/tmp/fd-tester7
G=$(git -C /legion/workspaces/cybermonklabs/legion/infra-10507 rev-parse --path-format=absolute --git-common-dir)
W=$(mktemp -d $D/scratch.XXXX)
export GIT_DIR=$G GIT_INDEX_FILE=$W/index
git read-tree "$base"
B=packages/envoy/cmd/dispatch/BUILD.bazel
F=bazel/casecap/fragments/packages/envoy/cmd/dispatch/dispatch_twobuild_previous_test.tsv
git show "$base:$B" > "$W/BUILD.bazel"; git show "$base:$F" > "$W/caps.tsv"
printf '["TestZZTesterAConversationFileMovesInOneStep"]\t1500\n["TestZZTesterAMigrateStepKilledHalfWay"]\t1500\n["TestZZTesterANewDatabaseMovesADocument"]\t1500\n["TestZZTesterAReadOnlyTokenWritesNowhere"]\t1500\n["TestZZTesterARestoreOpensEveryRowOfTheKeyFill"]\t1500\n["TestZZTesterGitHubEventsAfterTheDrop"]\t1500\n["TestZZTesterKeyFillOfAnEarlierBuildAfterTheDrop"]\t1500\n["TestZZTesterTablesGoUnderHeldLocks"]\t1500\n["TestZZTesterTheChangeMeetsARunningKeyFill"]\t1500\n["TestZZTesterThreeWindowsInARow"]\t1500\n' >> "$W/caps.tsv"
python3 -I - "$W/BUILD.bazel" <<'P'
import sys
p=sys.argv[1]; s=open(p).read()
a='''dispatch_build_test(
    name = "dispatch_previous_schema_test",
'''
assert s.count(a)==1
new=''
for target,test in (("zz_tester_conversation_test","TestZZTesterAConversationFileMovesInOneStep"),("zz_tester_locks_test","TestZZTesterTablesGoUnderHeldLocks"),("zz_tester_killed_test","TestZZTesterAMigrateStepKilledHalfWay"),("zz_tester_read_token_test","TestZZTesterAReadOnlyTokenWritesNowhere"),("zz_tester_fresh_test","TestZZTesterANewDatabaseMovesADocument"),("zz_tester_keyfill_test","TestZZTesterKeyFillOfAnEarlierBuildAfterTheDrop"),("zz_tester_runningfill_test","TestZZTesterTheChangeMeetsARunningKeyFill"),("zz_tester_restore_test","TestZZTesterARestoreOpensEveryRowOfTheKeyFill"),("zz_tester_threewaits_test","TestZZTesterThreeWindowsInARow"),("zz_tester_events_test","TestZZTesterGitHubEventsAfterTheDrop")):
    new+='''dispatch_build_test(
    name = "%s",
    size = "medium",
    builds = {
        "DISPATCH_PREVIOUS_BUILD": "//packages/envoy/scripts:dispatch_previous_release",
        "DISPATCH_ROLLBACK_FLOOR_BUILD": "//packages/envoy/scripts:dispatch_rollback_floor_release",
    },
    case_caps = "//bazel/casecap/fragments:packages/envoy/cmd/dispatch/dispatch_twobuild_previous_test.tsv",
    data = _CURRENT_DATA,
    deadline = 1500,
    declare = _CURRENT_DECLARE,
    env = dict(_CURRENT_ENV, DISPATCH_TEST_LAZY_TEMPLATES = "1"),
    inner = ":dispatch_twobuild_inner",
    services = ["postgres_dispatch_cold_start"],
    tags = [
        "cpu:5",
        "release-comparison",
        "x86_64",
    ],
    test = "%s",
)

# keep
''' % (target,test)
s=s.replace(a,new+a)
c='''# keep
go_binary(
    name = "dispatch_twobuild_plain",
'''
assert s.count(c)==1
s=s.replace(c,'''# keep
go_binary(
    name = "zz_tester_shipped",
    basename = "dispatch",
    embed = [":dispatch_lib"],
    race = "off",
)

'''+c)
e='''                "path": "$(rlocationpath :dispatch_twobuild_plain)",
            },
'''
assert s.count(e)==1
s=s.replace(e,e+'''            {
                "flags": [],
                "path": "$(rlocationpath :zz_tester_shipped)",
            },
''')
g='''_CURRENT_DATA = [
    ":dispatch_test_current",
    ":dispatch_twobuild_plain",
'''
assert s.count(g)==1
s=s.replace(g,g+'''    ":zz_tester_shipped",
''')
open(p,'w').write(s)
P
add() { git update-index --add --cacheinfo "100644,$(git hash-object -w "$1"),$2"; }
add "$W/BUILD.bazel" "$B"; add "$W/caps.tsv" "$F"
cp $D/j/zz_tester_floor_drops_test.go "$W/t.go"; cp $D/j/zz_tester_read_token_test.go "$W/r.go"; cp $D/j/zz_tester_threewaits_test.go "$W/x.go"; cp $D/j/zz_tester_fresh_test.go "$W/y.go"; cp $D/j/zz_tester_conversation_test.go "$W/z.go"; cp $D/j/zz_tester_keyfill_test.go "$W/k.go"; cp $D/j/zz_tester_runningfill_test.go "$W/n.go"
if git show "$base:packages/envoy/cmd/dispatch/twobuild_harness_test.go" | grep -q 'fixtureEnv \.\.\.string'; then sed -i '/startLaneMigrate(/s/, nil)/)/g' "$W/t.go" "$W/r.go" "$W/x.go" "$W/y.go" "$W/z.go" "$W/k.go" "$W/n.go"; fi
cp $D/j/zz_tester_restore_test.go "$W/q.go"; cp $D/j/zz_tester_events_test.go "$W/g.go"
main=${CHANGE_BASE:?the commit that the change was joined with}
S=packages/envoy/internal/dispatch/store
mapfile -t files < <(git diff --name-only --diff-filter=A "$main" "$base" -- $S/migrations/ | grep '\.up\.sql$')
numbers=$(printf '%s\n' "${files[@]}" | sed -E 's#.*/([0-9]{14})_.*#\1#' | paste -sd, | sed 's/,/, /g')
of() { printf '%s\n' "${files[@]}" | sed -nE "s#.*/([0-9]{14})_$1\.up\.sql#\1#p"; }
marks=$(of drop_project_role_holder_marks) mapping=$(of drop_repo_projects)
[ ${#marks} = 14 ] && [ ${#mapping} = 14 ] || { echo "the change's files are not as expected: ${files[*]}" >&2; exit 1; }
sed -i "s#/\*CHANGE\*/#$numbers#; s/20270101133003/$marks/g; s/20270101133004/$mapping/g" "$W"/[kntrxyz].go
gofmt -w "$W"/[gknqtrxyz].go
echo "numbers of the change: $(grep -h 'var ztChange' "$W/t.go")" >&2
add "$W/t.go" packages/envoy/cmd/dispatch/zz_tester_floor_drops_test.go
add "$W/r.go" packages/envoy/cmd/dispatch/zz_tester_read_token_test.go
add "$W/x.go" packages/envoy/cmd/dispatch/zz_tester_threewaits_test.go
add "$W/y.go" packages/envoy/cmd/dispatch/zz_tester_fresh_test.go
add "$W/k.go" packages/envoy/cmd/dispatch/zz_tester_keyfill_test.go
add "$W/n.go" packages/envoy/cmd/dispatch/zz_tester_runningfill_test.go
add "$W/z.go" packages/envoy/cmd/dispatch/zz_tester_conversation_test.go
add "$W/g.go" packages/envoy/cmd/dispatch/zz_tester_events_test.go
add "$W/q.go" packages/envoy/cmd/dispatch/zz_tester_restore_test.go
if [ -n "${FLOOR:-}" ]; then
  P=packages/envoy/scripts/dispatch-build-pins.txt
  git show "$base:$P" | sed "s/^ROLLBACK_FLOOR_COMMIT=.*/ROLLBACK_FLOOR_COMMIT=$FLOOR/" > "$W/pins"; grep -q "^ROLLBACK_FLOOR_COMMIT=$FLOOR$" "$W/pins"; add "$W/pins" "$P"
fi
case $control in
"") ;;
no-retire)
  git show "$base:$S/retired_indexes.go" > "$W/ri.go"
  M=$(git grep -l 'insert into public.key_fills' "$base" -- "${files[@]}" | sed 's/^[^:]*://')
  [ "$(grep -c . <<<"$M")" = 1 ] || { echo "no single file with the row of key_fills: $M" >&2; exit 1; }
  git show "$base:$M" > "$W/m.sql"
  python3 -I $D/j/cut.py "$W/ri.go" "$W/m.sql"
  add "$W/ri.go" "$S/retired_indexes.go"; add "$W/m.sql" "$M" ;;
no-ends)
  git show "$base:$S/key_fill.go" > "$W/kf.go"
  python3 -I $D/j/cutends.py "$W/kf.go"; gofmt -l "$W/kf.go"
  add "$W/kf.go" "$S/key_fill.go" ;;
queue-too)
  M=${files[-1]}; { git show "$base:$M"; printf 'drop table public.doc_conditional_edit_queue;\n'; } > "$W/m.sql"; add "$W/m.sql" "$M" ;;
tables-too)
  M=${files[-1]}; { git show "$base:$M"; printf 'drop table public.doc_conditional_edit_queue;\ndrop table public.ci_workflow_jobs cascade;\n'; } > "$W/m.sql"; add "$W/m.sql" "$M" ;;
*) echo "no control $control" >&2; exit 1 ;;
esac
commit=$(git commit-tree "$(git write-tree)" -p "$base" -m "test(dispatch): scratch attacks of INFRA-10507's tester, not for merge")
[ -n "${DRY:-}" ] && { echo "$commit"; exit 0; }
git push -f origin "$commit:refs/heads/scratch/infra-10507-floor-drops-tester-$suffix" >&2
echo "$commit"
