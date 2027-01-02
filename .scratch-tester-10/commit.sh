#!/usr/bin/env bash
# usage: commit.sh <base commit>; writes a scratch commit with my test on it, prints its id
set -euo pipefail
base=$(git --git-dir="$(git -C "$LEGION_WORKSPACE" rev-parse --path-format=absolute --git-common-dir)" rev-parse "$1^{commit}")
export GIT_DIR; GIT_DIR=$(git -C "$LEGION_WORKSPACE" rev-parse --path-format=absolute --git-common-dir)
here=/legion/scratch/tmp/t10.WTPY
export GIT_INDEX_FILE=$here/index
rm -f "$GIT_INDEX_FILE"
git read-tree "$base"
put() { git update-index --add --cacheinfo "100644,$(git hash-object -w --stdin < "$2"),$1"; }
d=packages/envoy/cmd/dispatch
put $d/twobuild_tester10_test.go $here/src/twobuild_tester10_test.go
printf '["TestTester10SourcesAndComponents"]\t300\n' > $here/caps.tsv
put bazel/casecap/fragments/$d/dispatch_tester10_test.tsv $here/caps.tsv
git show "$base:$d/BUILD.bazel" > $here/BUILD.in
python3 -I - $here/BUILD.in $here/BUILD.out <<'P'
import sys
s=open(sys.argv[1]).read()
mark='''# keep
dispatch_build_test(
    name = "dispatch_previous_schema_test",'''
assert s.count(mark)==1
new='''# keep
dispatch_build_test(
    name = "dispatch_tester10_test",
    size = "medium",
    builds = {
        "DISPATCH_PREVIOUS_BUILD": "//packages/envoy/scripts:dispatch_previous_release",
        "DISPATCH_ROLLBACK_FLOOR_BUILD": "//packages/envoy/scripts:dispatch_rollback_floor_release",
    },
    case_caps = "//bazel/casecap/fragments:packages/envoy/cmd/dispatch/dispatch_tester10_test.tsv",
    data = _CURRENT_DATA,
    deadline = 280,
    declare = _CURRENT_DECLARE,
    env = dict(
        _CURRENT_ENV,
        DISPATCH_TEST_LAZY_TEMPLATES = "1",
    ),
    inner = ":dispatch_twobuild_inner",
    services = ["postgres"],
    tags = [
        "cpu:5",
        "release-comparison",
        "x86_64",
    ],
    test = "TestTester10SourcesAndComponents",
    tools = [
        "bun",
        "jq",
        "postgresql",
    ],
)

'''
open(sys.argv[2],'w').write(s.replace(mark,new+mark))
P
put $d/BUILD.bazel $here/BUILD.out
tree=$(git write-tree)
git commit-tree "$tree" -p "$base" -m "INFRA-10507: scratch, the tester's play of sources-components" -m "Legion-Role: tester"
