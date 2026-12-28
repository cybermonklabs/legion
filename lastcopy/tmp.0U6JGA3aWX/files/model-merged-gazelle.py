from pathlib import Path
import os, subprocess

root=Path('/dev/shm/model-reach-merge.wVRchm')
scratch=Path(__file__).parent
bin='/work/.cache/bazel/_bazel_legion/09d598d4109fb25302a2985efec6eb3a/execroot/_main/bazel-out/k8-fastbuild/bin/gazelle'
packages=['packages/envoy/internal/dispatch/'+p for p in ('api','blockwire','docs','goingtools','graphstore','model','pmdoc','tables')]+['packages/envoy/cmd/dispatch-modules','packages/pi-legion']

def output(arm):
    workspace=root/arm
    selected=[p for p in packages if (workspace/p).is_dir()]
    omitted=set(packages)-set(selected)
    assert omitted==({'packages/envoy/internal/dispatch/blockwire'} if arm=='main' else set())
    completed=subprocess.run([bin,'-mode=diff','-r=false',*selected],cwd=scratch,env={**os.environ,'BUILD_WORKSPACE_DIRECTORY':str(workspace)},text=True,capture_output=True)
    assert completed.returncode==1 and not completed.stderr, (arm, completed.returncode, completed.stderr)
    (scratch/f'gazelle-merged-model-{arm}.diff').write_text(completed.stdout)
    # Main's raw diff is a control for tool drift; disregard hunk offsets, not content.
    return [l.split('\t')[0] if l.startswith(('--- ','+++ ')) else l for l in completed.stdout.splitlines() if l.startswith(('+','-'))]

base=output('main'); head=output('tree')
assert base==head, (base,head)
assert sum('com_github_jackc_pgerrcode//:go_default_library' in line for line in head)==5
assert sum('size = "medium"' in line for line in head)==2 and sum('timeout = "moderate"' in line for line in head)==2
assert len(head)==20,head
print('Gazelle: no PR-introduced diff across',len(packages),'packages; both sides show five stale pgerrcode labels and the same API attribute-order hunk.')
