from pathlib import Path
import os, subprocess

root=Path(__file__).parent
base=root/'packages/envoy'
workspace=root/'gazelle-head.47JqWO'
repo='/work/src/legion'
head='45df7ee44dcac84ed95cdea7641fe92711d70247'
parent='6ac1341446a047250606ddaf6729e42c0ccca2f7'

def git(*args):
    return subprocess.check_output(['git',*args],cwd=repo)

assert git('rev-parse',head).decode().strip()==head
assert list(workspace.iterdir())==[]
(workspace/'packages').mkdir()
subprocess.run(['cp','-al',str(base),str(workspace/'packages/envoy')],check=True)
changed=[]
for record in git('diff','--no-renames','--name-status',parent,head,'--','packages/envoy').decode().splitlines():
    status, relative=record.split('\t')
    target=workspace/relative
    target.unlink(missing_ok=True)  # Drop this workspace's hardlink, never write to the base inode.
    if status!='D': changed.append(relative)
bootstrap=['BUILD.bazel','MODULE.bazel','go.work','go.work.sum','packages/pi-legion/BUILD.bazel']
for path in bootstrap+changed:
    content=git('show',f'{head}:{path}')
    target=workspace/path
    target.parent.mkdir(parents=True,exist_ok=True)
    with target.open('xb') as stream:
        stream.write(content)
# The limited archive previously extracted model/blockwire's BUILD with no Go files.
# Every touched file is replaced above; no paths outside this workspace are changed.
print(f'Gazelle inputs at {head}: {len(changed)} changed Envoy files on the exact base tree',flush=True)