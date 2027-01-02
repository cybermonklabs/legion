import re,sys,glob,os
root=sys.argv[1]; near=int(sys.argv[2])
old=re.compile(r'v1\\?/(?:comments|messages|broadcasts|issues\\?/[^/\s]+\\?/(?:comments|messages|subscribers)|agents\\?/[^/\s]+\\?/(?:messages|comments)|artifacts\\?/[^/\s]+\\?/(?:comments|versions|rebuild|subscribers)|asks\\?/[^/\s]+\\?/instructed)')
write=re.compile(r'\b(POST|PATCH|PUT|DELETE|post\(|patch\(|put\(|postData|watchWrites|answerTo|posted\()')
n=0
for p in sorted(glob.glob(root+'/**/*.ts*',recursive=True)):
    if '__recordings__' in p or 'node_modules' in p: continue
    L=open(p,encoding='utf8').read().split('\n')
    for i,l in enumerate(L):
        if not old.search(l): continue
        n+=1
        ctx=L[max(0,i-near):i+near+1]
        hit=[c.strip()[:90] for c in ctx if write.search(c)]
        if hit: print(f"{p[len(root)+1:]}:{i+1}: {l.strip()[:110]}\n      near: {' | '.join(hit)[:200]}")
print(n,'lines name an old address')
