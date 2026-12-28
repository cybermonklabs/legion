from pathlib import Path
import os, subprocess, sys, tempfile

repo=Path.cwd()
other=sys.argv[1]

def git(args, cwd=repo, **kwargs):
    return subprocess.check_output(['git',*args],cwd=cwd,**kwargs)

base=git(['merge-base','HEAD',other]).decode().strip()
paths=sorted({p for cmd in (['diff','--name-only','-z','HEAD','--'],['ls-files','--others','--exclude-standard','-z']) for p in git(cmd).decode().split('\0') if p})
assert paths and 'packages/envoy/internal/dispatch/model/model.go' in paths
print('Actual merge base:',base, 'touched paths:',len(paths),flush=True)
with tempfile.TemporaryDirectory(dir=Path(__file__).parent) as repo_tmp:
    tmp=Path(repo_tmp)
    git(['init','-q'],tmp)
    def synth(ref, parents=()):
        git(['read-tree','--empty'],tmp)
        entries={}
        if ref:
            for row in git(['ls-tree','-z',ref,'--',*paths]).split(b'\0'):
                if row:
                    meta, filename=row.split(b'\t'); mode, kind, oid=meta.split()
                    assert kind==b'blob'
                    entries[filename.decode()] = mode.decode(), git(['cat-file','blob',oid.decode()])
        else:
            for name in paths:
                file=repo/name
                if file.is_file(): entries[name] = ('100755' if file.stat().st_mode&0o100 else '100644'), file.read_bytes()
        for name,(mode,content) in entries.items():
            oid=git(['hash-object','-w','--stdin'],tmp,input=content).decode().strip()
            git(['update-index','--add','--cacheinfo',mode,oid,name],tmp)
        tree=git(['write-tree'],tmp).decode().strip()
        return git(['-c','user.name=merge probe','-c','user.email=merge-probe@example.invalid','commit-tree',tree,*parents,'-m','load exact file versions'],tmp).decode().strip()
    b=synth(base); ours=synth(None, ['-p',b]); theirs=synth(other,['-p',b]); live=synth('HEAD',['-p',b]);
    for name, state in [('Before migration',live),('With migration',ours)]:
        diff=subprocess.run(['git','merge-tree','--write-tree','--name-only',state,theirs],cwd=tmp,text=True,capture_output=True)
        print(name+':',diff.returncode,diff.stdout,diff.stderr,sep='\n')
        assert diff.returncode in (0,1), diff.stderr
