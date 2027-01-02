import re,sys,pathlib,collections
root=pathlib.Path(sys.argv[1])/'packages/daemon'; show=sys.argv[2:] 
fam=collections.defaultdict(list)
for p in root.rglob('*_test.go'):
    for i,l in enumerate(p.read_text().split('\n'),1):
        for m in re.finditer(r'"/api/v2/(issues|artifacts|asks|comments|projects|agents|results|messages)/("\s*\+\s*[^"]+?\+\s*"|%s|[A-Z]+-\d+)/([a-z-]+)([^"]*)"',l):
            fam[(m[1],m[3])].append((p.name,i,l.strip()))
if not show:
    for k,v in sorted(fam.items(),key=lambda x:-len(x[1])): print(k,len(v),len({a for a,_,_ in v}))
else:
    for a,b,c in fam[tuple(show[0].split('/'))]: print(a.replace('_test.go',''),b,c[:190])
