#!/usr/bin/env bash
# usage: scratch2.sh <base commit> <branch>   -> prints the scratch commit and pushes it
set -euo pipefail
base=$1; branch=${2:?branch}
G=$(git -C /legion/workspaces/cybermonklabs/legion/infra-10507 rev-parse --path-format=absolute --git-common-dir)
W=$(mktemp -d /legion/scratch/tmp/fd/scratch.XXXX)
export GIT_DIR=$G GIT_INDEX_FILE=$W/index
git read-tree "$base"
git show "$base:packages/envoy/cmd/dispatch/BUILD.bazel" > "$W/BUILD.bazel"
F=bazel/casecap/fragments/packages/envoy/cmd/dispatch/dispatch_twobuild_previous_test.tsv
git show "$base:$F" > "$W/caps.tsv"
T=TestZZAnEarlierBuildServesWhileTheUnusedTablesGo
printf '["%s"]\t1500\n' "$T" >> "$W/caps.tsv"
K=TestZZAnEarlierBuildsKeyFillPassesOverTheDroppedMarks
printf '["%s"]\t1500\n' "$K" >> "$W/caps.tsv"
for one in zz_floor_drops_test:$T zz_key_fill_test:$K; do python3 -I - "$W/BUILD.bazel" "${one#*:}" "${one%%:*}" <<'P'
import sys
p,t,n=sys.argv[1:]; s=open(p).read()
a='''dispatch_build_test(
    name = "dispatch_previous_schema_test",
'''
assert s.count(a)==1
s=s.replace(a,'''dispatch_build_test(
    name = "@@",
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
'''.replace('@@',n)%t+a)
open(p,'w').write(s)
P
done
add() { git update-index --add --cacheinfo "100644,$(git hash-object -w "$1"),$2"; }
add "$W/BUILD.bazel" packages/envoy/cmd/dispatch/BUILD.bazel
add "$W/caps.tsv" "$F"
add /legion/scratch/tmp/fd/zz_floor_drops_proof_test.go packages/envoy/cmd/dispatch/zz_floor_drops_proof_test.go
add /legion/scratch/tmp/fd/zz_key_fill_proof_test.go packages/envoy/cmd/dispatch/zz_key_fill_proof_test.go
tree=$(git write-tree)
commit=$(git commit-tree "$tree" -p "$base" -m "test(dispatch): scratch proof for INFRA-10507, not for merge")
git push origin "$commit:refs/heads/$branch" >&2
echo "$commit"
