import re,subprocess,sys
G,C,M=sys.argv[1:]; S='packages/envoy/internal/dispatch/store'
run=lambda *a: subprocess.run(['git','--git-dir='+G,*a],capture_output=True).stdout.decode(errors='replace')
gl=f':(glob){S}/*.go'
tagged={l.split(':',1)[1] for l in run('grep','-lE',r'^//go:build .*testhooks',C,'--',gl).split()}
T,P={},set()
for l in run('grep','-E',r'^(func|var|const|type) ',C,'--',gl).split('\n'):
    if not l: continue
    _,p,x=l.split(':',2); m=re.match(r'(?:func (?:\([^)]*\) )?|var |const |type )([A-Za-z_]\w*)',x)
    if m: (T.setdefault(m.group(1),p) if p in tagged else P.add(m.group(1)))
only={n:p for n,p in T.items() if n not in P}; cur=None; n=0
for l in run('diff','-U0',M,C,'--',gl).split('\n'):
    if l.startswith('+++ b/'): cur=l[6:]; continue
    if l.startswith('+') and cur not in tagged and not l[1:].strip().startswith('//'):
        for w in set(re.findall(r'\b[A-Za-z_]\w*\b',re.sub(r'"[^"]*"|`[^`]*`','',l[1:]))):
            if w in only and len(w)>3: n+=1; print(cur.rsplit('/',1)[1],w,'<-',only[w].rsplit('/',1)[1],'|',l[1:].strip()[:110])
print(len(tagged),'tagged files;',len(only),'names only there;',n,'uses in my untagged lines')
