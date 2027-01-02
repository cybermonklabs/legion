import glob,os,re
P='an/packages/envoy/internal/dispatch/pmdoc/'
def m(p):
    L=open(p).read().split('\n'); r={}
    for i,l in enumerate(L):
        x=re.match(r'(func|type|const|var) (\([^)]*\) )?(\w+)',l)
        if x:
            j=i
            while j>0 and L[j-1].startswith('//'): j-=1
            r[(x.group(2) or '')+x.group(3)]=L[j:i]
    return r
new={}
for p in glob.glob(P+'*_test.go'): new.update({k:(os.path.basename(p),v) for k,v in m(p).items()})
for p in sorted(glob.glob('orig/*_test.go')):
    for k,v in m(p).items():
        if v and k in new and new[k][1]!=v: print(os.path.basename(p),k,'| was:',v[0][:80],'| now:',(new[k][1] or ['-'])[0][:80])
        if v and k not in new: print('GONE',os.path.basename(p),k,v[0][:100])
old={k for p in glob.glob('orig/*_test.go') for k in m(p)}
for k,(f,v) in new.items():
    if k not in old and v: print('NEW WITH COMMENT',f,k,v[0][:100])
for p in glob.glob(P+'*_test.go'):
    s=open(p).read()
    for x in re.finditer(r'(\w+) := (recorded\w*\(t, .*\))\n\t+return \1\n',s): print('INLINE',os.path.basename(p),x.group(0)[:100])
