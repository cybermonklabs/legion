import re,subprocess,collections,pathlib
W=pathlib.Path('/legion/scratch/tmp/i10462/c-obs/packages/pi-legion')
fs=[p for p in (W/'scripts').rglob('*.ts') if 'node_modules' not in str(p)]
T={p:p.read_text() for p in fs}
c=collections.Counter()
for t in T.values(): c.update(set(re.findall(r'\w+',t)))
tot=collections.Counter()
for t in T.values(): tot.update(re.findall(r'\w+',t))
for p,t in T.items():
    if p.parent.name!='skill-scenarios': continue
    for m in re.finditer(r'^export (?:async )?(?:function|const|class|type|interface) (\w+)',t,re.M):
        if c[m[1]]==1: print('only in its file',p.name,m[1],tot[m[1]])
    for m in re.finditer(r'^(?:async )?(?:function|const|type|interface) (\w+)',t,re.M):
        if len(re.findall(r'\b'+m[1]+r'\b',t))==1: print('unused',p.name,m[1])
