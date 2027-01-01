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
printf '["TestZZTesterAMigrateStepKilledHalfWay"]\t1500\n["TestZZTesterAReadOnlyTokenWritesNowhere"]\t1500\n["TestZZTesterTablesGoUnderHeldLocks"]\t1500\n["TestZZTesterThreeWindowsInARow"]\t1500\n' >> "$W/caps.tsv"
python3 -I - "$W/BUILD.bazel" <<'P'
import sys
p=sys.argv[1]; s=open(p).read()
a='''dispatch_build_test(
    name = "dispatch_previous_schema_test",
'''
assert s.count(a)==1
new=''
for target,test in (("zz_tester_locks_test","TestZZTesterTablesGoUnderHeldLocks"),("zz_tester_killed_test","TestZZTesterAMigrateStepKilledHalfWay"),("zz_tester_read_token_test","TestZZTesterAReadOnlyTokenWritesNowhere"),("zz_tester_threewaits_test","TestZZTesterThreeWindowsInARow")):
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
open(p,'w').write(s.replace(a,new+a))
P
add() { git update-index --add --cacheinfo "100644,$(git hash-object -w "$1"),$2"; }
add "$W/BUILD.bazel" "$B"; add "$W/caps.tsv" "$F"
cp $D/t500/zz_tester_floor_drops_test.go "$W/t.go"; cp $D/t500/zz_tester_read_token_test.go "$W/r.go"; cp $D/t500/zz_tester_threewaits_test.go "$W/x.go"
if git show "$base:packages/envoy/cmd/dispatch/twobuild_harness_test.go" | grep -q 'fixtureEnv \.\.\.string'; then sed -i '/startLaneMigrate(/s/, nil)/)/g' "$W/t.go" "$W/r.go" "$W/x.go"; fi
add "$W/t.go" packages/envoy/cmd/dispatch/zz_tester_floor_drops_test.go
add "$W/r.go" packages/envoy/cmd/dispatch/zz_tester_read_token_test.go
add "$W/x.go" packages/envoy/cmd/dispatch/zz_tester_threewaits_test.go
add $D/w/zz_tester_window_test.go packages/envoy/internal/dispatch/mergewindow/zz_tester_window_test.go
add $D/w/driver.go packages/envoy/internal/dispatch/mergewindow/journaldriver/main.go
if [ "$control" = no-propagate ]; then
  M=packages/envoy/internal/dispatch/store/migrations/20270101051001_key_fill_leaves_two_tables.up.sql
  git show "$base:$M" | sed '/^create or replace function public.artifacts_row_security_propagate/,$d' > "$W/m.sql"
  tail -4 "$W/m.sql" >&2
  add "$W/m.sql" "$M"
fi
commit=$(git commit-tree "$(git write-tree)" -p "$base" -m "test(dispatch): scratch attacks of INFRA-10507's tester, not for merge")
git push -f origin "$commit:refs/heads/scratch/infra-10507-floor-drops-tester-$suffix" >&2
echo "$commit"
