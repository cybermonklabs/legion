set -eu
G=/legion/repos/github.com/cybermonklabs/legion/.git; C=$1; KEEP=${2:-}; export GIT_DIR=$G
T=$(mktemp -d /legion/scratch/tmp/sc/ctl.XXXX); export GIT_INDEX_FILE=$T/index
git read-tree $C
M=packages/envoy/internal/dispatch/store/migrations/20270101182001_components_hold_their_facts.up.sql
B=packages/envoy/cmd/dispatch/BUILD.bazel
git show $C:$M > $T/m.sql; git show $C:$B > $T/b.bazel
python3 -I - $T/m.sql $T/b.bazel $KEEP <<'P'
import sys
m,b=sys.argv[1:3]; keep=len(sys.argv)>3
s=open(m).read()
if not keep:
  for a in ('''create trigger components_mirror_facts after insert or update of made_at, changed_at, digest on public.components
  for each row execute function public.components_mirror_facts();
''','''create trigger component_facts_mirror after insert or update of made_at, changed_at, digest or delete
  on public.component_facts
  for each row execute function public.component_facts_mirror();
'''):
      assert s.count(a)==1; s=s.replace(a,'')
open(m,'w').write(s)
s=open(b).read()
a='''# keep
dispatch_build_test(
    name = "dispatch_previous_schema_test",
'''
assert s.count(a)==1
s=s.replace(a,'''# keep
dispatch_build_test(
    name = "control_component_times_test",
    size = "medium",
    builds = {
        "DISPATCH_PREVIOUS_BUILD": "//packages/envoy/scripts:dispatch_previous_release",
        "DISPATCH_ROLLBACK_FLOOR_BUILD": "//packages/envoy/scripts:dispatch_rollback_floor_release",
    },
    data = _CURRENT_DATA,
    deadline = 120,
    declare = _CURRENT_DECLARE,
    env = dict(
        _CURRENT_ENV,
        DISPATCH_TEST_LAZY_TEMPLATES = "1",
    ),
    inner = ":dispatch_twobuild_inner",
    services = ["postgres"],
    tags = [
        "release-comparison",
        "x86_64",
    ],
    test = "TestComponentTimesMoveBetweenTheBuildsThatImportAndRemoveThem",
    tools = [
        "bun",
        "postgresql",
    ],
)

'''+a)
open(b,'w').write(s)
P
git update-index --cacheinfo 100644,$(git hash-object -w $T/m.sql),$M --cacheinfo 100644,$(git hash-object -w $T/b.bazel),$B
K=$(git commit-tree $(git write-tree) -p $C -m "INFRA-10507: scratch control, no mirror triggers between components and component_facts")
rm -r $T; git diff --stat $C $K; echo $K
