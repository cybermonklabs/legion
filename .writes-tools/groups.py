import re,sys,glob,os
src=open('browser-groups.bzl').read()
ns={}; exec(src.replace('load(','_load('),{'_load':lambda *a,**k:None},ns)
def h(s):
    v=0
    for c in s: v=(31*v+ord(c))&0xffffffff
    return v-(1<<32) if v>>31 else v
real,stub,split=ns['BROWSER_REAL_GROUPS'],ns['BROWSER_STUB_GROUPS'],ns['BROWSER_SPLIT_SPECS']
of={}
for i,g in enumerate(real):
    for s in g['specs']: of[s]=1001+i
for i,g in enumerate(stub):
    for s in g['specs']: of[s]=3001+i
for s in sys.argv[1:]:
    if s in split: print(s,[str(n) for n in split[s]['shards']]); continue
    n=of.get(s) or ((3001+h(s)%len(stub)) if s.endswith('.stub.e2e.ts') else 1001+h(s)%len(real))
    print(s,n,'' if s in of else 'unlisted')
