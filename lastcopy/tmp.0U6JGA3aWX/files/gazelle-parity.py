from pathlib import Path
import os, subprocess, sys

root=Path(__file__).parent
workspace=root/'gazelle-head.47JqWO'
binary='/work/.cache/bazel/_bazel_legion/09d598d4109fb25302a2985efec6eb3a/execroot/_main/bazel-out/k8-fastbuild/bin/gazelle'
packages=['packages/envoy/internal/dispatch/'+x for x in ('api','blockwire','docs','graphstore','model','pmdoc','tables')]+['packages/envoy/cmd/dispatch-modules','packages/pi-legion']
assert all((workspace/p/'BUILD.bazel').is_file() for p in packages)
command=[binary,'-mode=diff','-r=false',*packages]
print('gazelle -mode=diff -r=false '+' '.join(packages),flush=True)
result=subprocess.run(command,cwd=root,env={**os.environ,'BUILD_WORKSPACE_DIRECTORY':str(workspace)},text=True,capture_output=True)
(root/f'gazelle-head.{sys.argv[1] if len(sys.argv)>1 else "raw"}.diff').write_text(result.stdout)
print(result.stdout,end='');print(result.stderr,end='');print('Gazelle exit:',result.returncode)
raise SystemExit(result.returncode)
