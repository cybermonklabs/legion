import subprocess,re,collections,os,sys
W='/legion/scratch/tmp/i10462/c-board'; B='ec0103ec5a13'
d=subprocess.run(['git','-C',W,'diff','-U0',B,'--','packages/envoy/*.go'],capture_output=True,text=True).stdout
WORD=re.compile(r'[A-Za-z_]\w*'); cand=set()
for l in d.split('\n'):
    if l.startswith('-') and not l.startswith('---'): cand|=set(WORD.findall(re.sub(r'//.*','',l)))
cand={c for c in cand if len(c)>3 and not re.match(r'(Test|Benchmark|Fuzz)[A-Z]',c)}
TOP=re.compile(r'^(?:func (?:\([^)]*\) )?(\w+)|type (\w+)|(?:var|const) (\w+))',re.M); GRP=re.compile(r'^(?:const|var|type) \(\n(.*?)^\)',re.M|re.S)
decl=collections.defaultdict(list); code=collections.Counter(); test=collections.Counter()
for r,ds,fs in os.walk(W+'/packages/envoy'):
    ds[:]=[x for x in ds if x not in('node_modules','web','.git')]
    for f in fs:
        if not f.endswith('.go'): continue
        p=os.path.join(r,f); s=open(p,errors='replace').read(); rel=p[len(W)+1:]
        t=rel.endswith('_test.go') or '/apitest/' in rel or 'testhooks' in s[:200] or 'test/' in rel
        for m in TOP.findall(s):
            n=next(x for x in m if x)
            if n in cand: decl[n].append((rel,t))
        for b in GRP.findall(s):
            for n in re.findall(r'^\t(\w+)\b(?! *:)',b,re.M):
                if n in cand: decl[n].append((rel,t))
        c=collections.Counter(w for w in WORD.findall(re.sub(r'//[^\n]*','',s)) if w in cand)
        (test if t else code).update(c)
for n in sorted(decl):
    k=len(decl[n]); tot=code[n]+test[n]
    prod=any(not t for _,t in decl[n])
    if tot<=k: print('UNUSED',n,decl[n][0][0])
    elif prod and code[n]<=sum(1 for _,t in decl[n] if not t): print('TESTONLY',n,test[n],decl[n][0][0])
