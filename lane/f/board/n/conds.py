import os,re
W='/legion/scratch/tmp/i10462/c-board/packages/envoy/'; A=W+'internal/dispatch/api/apicode/'
decl={}
for f in os.listdir(A):
    if not f.endswith('.go') or f.endswith('_test.go'): continue
    s=open(A+f).read()
    for m in re.finditer(r'^(?:var |const |\t)([A-Z]\w+)\s+(?:Condition\s*)?=',s,re.M): decl[m[1]]=f
cnt={k:0 for k in decl}; tok=re.compile(r'\b[A-Z]\w+\b')
for root in ('internal/dispatch','cmd/dispatch','dispatchwire','cmd/listener','internal/listener'):
    for r,ds,fs in os.walk(W+root):
        for f in fs:
            if not f.endswith('.go'): continue
            s=open(os.path.join(r,f),errors='replace').read(); inA=r.rstrip('/')+'/'==A
            if not inA and 'apicode' not in s: continue
            for t in tok.findall(s):
                if t in cnt: cnt[t]+=1
for k,v in sorted(cnt.items()):
    if v<2: print(k,decl[k],v)
print(len(decl))
