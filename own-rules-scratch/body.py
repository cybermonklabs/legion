import sys,re,glob,os
P='/legion/scratch/tmp/own-rules/an/packages/envoy/internal/dispatch/pmdoc/'
args=[a.lstrip('!') for a in sys.argv[1:]]; prodtoo=any(a.startswith('!') for a in sys.argv[1:])
want={}
for g in sorted(glob.glob(P+'*.go')):
    if not prodtoo and not g.endswith('_test.go'): continue
    T=open(g).read()
    L=None
    for a in args:
        r=a.split('.')
        pat=r'(?m)^func \(\w+ \*?%s(\[.*\])?\) %s\b'%(r[0],r[1]) if len(r)==2 else r'(?m)^(func|var|type|const) %s\b'%a
        for m in re.finditer(pat,T):
            s=m.start(); e=T.find('\n}',s); nl=T.find('\n',s); line=T[s:nl]
            if not (line.endswith('{') or line.endswith('(')): end=nl
            else:
                k=re.compile(r'\n[})`]').search(T,s); end=T.find('\n',k.end()) 
            want[a]=(want.get(a) or '')+f'## {os.path.basename(g)} {T.count(chr(10),0,s)+1}\n{T[s:end]}\n'
for a in args: print(want.get(a) or f'## {a}: none')
