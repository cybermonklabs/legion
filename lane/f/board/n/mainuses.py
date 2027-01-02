"""mainuses.py <base> <main> <regex>: which files that main changed since base hold the pattern in main's text."""
import re,subprocess,sys
R='/legion/scratch/tmp/i10462/jr.git'; base,main,pat=sys.argv[1:]
def g(*a,inp=None): return subprocess.run(['git','-C',R,*a],input=inp,capture_output=True,check=True).stdout
f=g('diff-tree','-r','-z','--raw','--no-renames',base,main).decode().split('\0')
new={f[i+1]:f[i].split()[3] for i in range(0,len(f)-1,2)}
keep={p:s for p,s in new.items() if set(s)!={'0'} and re.match(r'(packages/(envoy|dispatch|contracts|pi-legion|pi-envoy|pi-dispatch|daemon|opencode-legion)|docs|scripts|bazel|\.github)/',p) and not re.search(r'\.(png|jpg|webp|ico|woff2?|gif|mp4|gz|zst)$',p)}
import os
have=subprocess.run(['git','-C',R,'cat-file','--batch-check'],input='\n'.join(keep.values()).encode(),capture_output=True,env={**os.environ,'GIT_NO_LAZY_FETCH':'1'}).stdout.decode().split('\n')
have={l.split()[0] for l in have if l and not l.endswith('missing')}
want=sorted({s for s in keep.values() if s not in have}); print(len(new),'changed,',len(keep),'looked at,',len(want),'fetched',flush=True)
for i in range(0,len(want),1500):
    g('-c','fetch.negotiationAlgorithm=noop','fetch','-q','origin','--no-tags','--no-write-fetch-head','--recurse-submodules=no','--filter=blob:none','--stdin',inp=('\n'.join(want[i:i+1500])+'\n').encode())
p=subprocess.Popen(['git','-C',R,'cat-file','--batch'],stdin=subprocess.PIPE,stdout=subprocess.PIPE)
for path,s in sorted(keep.items()):
    p.stdin.write((s+'\n').encode()); p.stdin.flush(); n=int(p.stdout.readline().split()[2]); t=p.stdout.read(n).decode(errors='replace'); p.stdout.read(1)
    for i,l in enumerate(t.split('\n'),1):
        if re.search(pat,l): print(f'{path}:{i}: {l.strip()[:220]}')
