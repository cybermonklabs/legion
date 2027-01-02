import sys,collections,re
sys.argv=['x','.','uses.json']
exec(open('classify.py').read().split("if __name__")[0])
new=[n for n in prod if n not in dest]
byfile={}
for r in rows:
    if len(r)==5: byfile.setdefault(r[1],collections.Counter())[r[0]]+=1
for n in new:
    f=prod[n]['file']
    c=byfile.get(f)
    dest[n]=(c.most_common(1)[0][0]+'?') if c else 'new?'
tests=[d for d in U if d['test'] and re.match(r'Test[A-Z_0-9]',d['name']) and d['kind']=='func']
print(len(tests),'tests;',len(new),'new decls')
print([ (n,prod[n]['file'],dest[n]) for n in new])
fn=lambda n: prod[n]['kind']=='func'
cnt=collections.Counter()
info={}
for d in tests:
    seen,direct=closure(d['name'])
    by=collections.defaultdict(set)
    for u in direct:
        if fn(u): by[dest[u].rstrip('?')].add(u)
    info[d['name']]=(d,by,seen,direct)
    key=('rules' if any(by[k] for k in ('doctree','docplaces','blockmatch','typedblocks','excerpt','text')) else '')+(' yjs' if by['yjs'] else '')+(' goes' if by['goes'] else '')
    cnt[key]+=1
print(cnt)
g=collections.Counter()
for n,(d,by,_,_) in info.items():
    for u in by['goes']: g[u]+=1
print(g.most_common(150))
T={'Parse','parseUnstamped','NewWriteBudget','Render','ParseRendering'}
out=open('tests.tsv','w')
sub=collections.Counter()
perfile=collections.defaultdict(list)
for n,(d,by,seen,direct) in sorted(info.items(),key=lambda x:(x[1][0]['file'],x[0])):
    goes=by['goes']; rest=goes-T
    own={k:v for k,v in by.items() if k not in('goes','new')}
    own2=set().union(*[v for k,v in own.items() if k!='doctree']) if own else set()
    cls='unaffected' if not goes else ('tool-only' if not rest else 'more')
    if goes and not own: cls='goes-only'
    elif goes and not own2: cls+='-doctree'
    sub[cls]+=1
    perfile[d['file']].append((n,cls))
    out.write('\t'.join([d['file'],n,cls,' '.join(sorted(goes)),' '.join(sorted(own2)),' '.join(sorted(by['doctree']))])+'\n')
out.close()
print(sub)
for f,l in perfile.items():
    print(f,dict(collections.Counter(c for _,c in l)))
