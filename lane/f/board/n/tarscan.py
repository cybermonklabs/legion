import sys,tarfile,re
pat=re.compile(rb'legion/observations|LegionObservation|legion/daemon|/observations\b')
for p in sys.argv[1:]:
    n=0; hit={}
    with tarfile.open(p,'r|gz') as t:
        for m in t:
            if not m.isfile() or m.size>40_000_000: continue
            b=t.extractfile(m).read(); n+=1
            for x in set(pat.findall(b)): hit.setdefault(x.decode(),[]).append(m.name.split('/',1)[1])
    print(p.rsplit('/',1)[1],n,'files')
    for k,v in sorted(hit.items()): print('  ',k,len(v),v[:12])
