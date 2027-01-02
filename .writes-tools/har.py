import json,glob,sys,collections
c=collections.Counter(); w=collections.defaultdict(set)
for p in glob.glob(sys.argv[1]+'/**/*.har',recursive=True):
    for e in json.load(open(p,encoding='utf8'))['log']['entries']:
        r=e['request']; m=r['method']
        if m in('GET','HEAD'): continue
        u=r['url'].split('/api/',1)[-1].split('?')[0]
        c[m]+=1; w[m+' /api/'+u].add(p.split('__recordings__/')[1])
print(len(glob.glob(sys.argv[1]+'/**/*.har',recursive=True)),'recordings',dict(c))
for k in sorted(w): print(k,len(w[k]),sorted(w[k])[0][:110])
