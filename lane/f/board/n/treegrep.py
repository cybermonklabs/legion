"""treegrep.py <commit> <regex> <path prefix>...: grep the texts of a commit under the prefixes; fetches what the repository lacks."""
import os,re,subprocess,sys
R='/legion/scratch/tmp/i10462/jr.git'; c,pat,*pre=sys.argv[1:]
def g(*a,inp=None,**e): return subprocess.run(['git','-C',R,*a],input=inp,capture_output=True,check=True,env={**os.environ,**e}).stdout
t={}
for l in g('ls-tree','-r','-z',c,'--',*pre).decode().split('\0'):
    if l:
        m,p=l.split('\t',1)
        if m.split()[1]=='blob' and re.search(r'\.(go|ts|tsx|js|mjs|sh|py|md|mdx|yaml|yml|json|jsonl|txt|tsv|sql|bzl|bazel)$',p): t[p]=m.split()[2]
have={l.split()[0] for l in g('cat-file','--batch-check',inp='\n'.join(t.values()).encode(),GIT_NO_LAZY_FETCH='1').decode().split('\n') if l and not l.endswith('missing')}
want=sorted({s for s in t.values() if s not in have}); print(len(t),'texts,',len(want),'to fetch',flush=True)
for i in range(0,len(want),2000):
    g('-c','fetch.negotiationAlgorithm=noop','fetch','-q','origin','--no-tags','--no-write-fetch-head','--recurse-submodules=no','--filter=blob:none','--stdin',inp=('\n'.join(want[i:i+2000])+'\n').encode())
p=subprocess.Popen(['git','-C',R,'cat-file','--batch'],stdin=subprocess.PIPE,stdout=subprocess.PIPE); rx=re.compile(pat)
for path,s in sorted(t.items()):
    p.stdin.write((s+'\n').encode()); p.stdin.flush(); n=int(p.stdout.readline().split()[2]); x=p.stdout.read(n).decode(errors='replace'); p.stdout.read(1)
    if not rx.search(x): continue
    for i,l in enumerate(x.split('\n'),1):
        if rx.search(l): print(f'{path}:{i}: {l.strip()[:200]}')
print('END')
