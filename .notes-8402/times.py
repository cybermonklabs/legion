import re,sys
T={}
for f in sys.argv[1:]:
    for l in open(f,errors='replace'):
        m=re.match(r'TIME (\S+) +text +(\d+) KB elements +(\d+) (read |write) request (\d+) KB together (\d) processor s (.*)',l)
        if not m:
            if l.startswith('TIME') or 'panic' in l or '_test.go' in l: print(f,l[:160].strip())
            continue
        kb=int(m[2]); b=1024 if kb>200 else 128 if kb>66 else 64 if kb>34 else 32
        v=m[7].split(); n=[float(x) for x in v if re.match(r'^[\d.]+$',x)]
        T.setdefault((b,m[4].strip(),m[1]),{})[(f,m[6])]=(max(n) if n else 0,int(m[5]),int(m[3]),' '.join(x for x in v if not re.match(r'^[\d.]+$',x))[:30])
cols=sorted({c for v in T.values() for c in v})
print('KB op kind | requestKB elements |',' | '.join(f'{f[6:9]} x{n}' for f,n in cols))
for k in sorted(T,key=lambda k:(-k[0],k[1],-max(x[0] for x in T[k].values()))):
    v=T[k]; a=next(iter(v.values()))
    print(*k,'|',a[1],a[2],'|',' | '.join((f'{v[c][0]:.2f}{v[c][3]}' if c in v else '-') for c in cols))
