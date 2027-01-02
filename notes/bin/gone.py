import subprocess,sys,re
g=['git','--git-dir='+sys.argv[1]]; a,n,t,mine=sys.argv[2:6]; S='packages/envoy'
d=subprocess.run(g+['diff','-U0',a,n,'--',S+'/internal/dispatch/store',S+'/cmd/dispatch'],stdout=subprocess.PIPE).stdout.decode(errors='replace')
name=r'(?:func (?:\([^)]*\) )?|var |const |type )([A-Za-z_]\w*)'
rem=set(re.findall(r'(?m)^-'+name,d)); add=set(re.findall(r'(?m)^\+'+name,d)); gone=rem-add
m=subprocess.run(g+['diff','-U0',a,mine,'--',S],stdout=subprocess.PIPE).stdout.decode(errors='replace')
f='';hits=set()
for l in m.splitlines():
    if l.startswith('+++ '): f=l[6:]; continue
    if l.startswith('+') and f.endswith('.go'):
        for w in re.findall(r'[A-Za-z_]\w*',l):
            if w in gone: hits.add((w,f.split('/')[-1]))
print(len(gone),'names gone on main; used in my lines:',sorted(hits))
