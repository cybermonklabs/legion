import json,csv,collections,re
goes={}
for r in csv.reader(open('dl/decl.tsv'),delimiter='\t'):
    if len(r)>3 and r[0]!='destination': goes.setdefault(r[2],set()).add((r[0],r[3]))
seams={'FindQuote','NewQuoteFinder','QuoteFinder','EditQuoteFinder','ContainingTextblock','TextblockAt','SearchSnippet'}
rows=collections.OrderedDict(); un=set()
for f in ('hooks','plain'):
    for c in json.load(open(f'r2/res/callers-{f}.json')):
        n=c['name']
        if '/pmdoc/' in c['file'] : continue
        d=goes.get(n)
        base=n.split('.')[0]
        if d is None: un.add(n); dest={'?'}
        else: dest={x for x,_ in d}
        if 'goes' in dest or n in seams or base in seams or dest=={'?'}:
            k=(n,c['kind'],c['file']); e=rows.setdefault(k,{'funcs':set(),'dest':','.join(sorted(dest))}); e['funcs'].add((c.get('func') or '',c['line']))
prod=collections.defaultdict(lambda: collections.defaultdict(set)); test=collections.defaultdict(set)
for (n,k,f),e in rows.items():
    if f.endswith('_test.go') or '/apitest/' in f or 'test/' in f: test[(n,k,e['dest'])].add(f)
    else: prod[(n,k,e['dest'])][f]|={x for x,_ in e['funcs']}
json.dump([{'name':n,'kind':k,'dest':d,'files':{f:sorted(v) for f,v in fs.items()}} for (n,k,d),fs in sorted(prod.items())],open('prodcallers.json','w'))
print(len(prod),'names called by shipped code;',len(set(test)-set(prod)),'by tests alone; unknown',sorted(un))
for (n,k,d),fs in sorted(prod.items()):
    print(n,k,d,'|',' ; '.join(f.replace('packages/envoy/','').replace('internal/dispatch/','')+':'+','.join(sorted(v)) for f,v in sorted(fs.items())))
print('TESTS ALONE', sorted(x[0]+'('+x[2]+')' for x in set(test)-set(prod)))
