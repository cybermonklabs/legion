import json,sys,collections
base=sys.argv[1]
U=json.load(open(sys.argv[2]))
rows=[l.rstrip('\n').split('\t') for l in open(base+'/dl/decl.tsv')]
dest={}
for r in rows:
    if len(r)==5 and r[0]!='destination': dest[r[2]]=r[0]
prod={d['name']:d for d in U if not d['test']}
test=collections.defaultdict(list)
for d in U:
    if d['test']: test[d['name']].append(d)
new=[n for n in prod if n not in dest]
def closure(name):
    seen=set(); stack=[name]; direct=collections.defaultdict(set)
    while stack:
        n=stack.pop()
        if n in seen: continue
        seen.add(n)
        for d in test.get(n,[]):
            for u in d['uses'] or []:
                b=u.split('#')[0]
                if b in test and b not in prod: 
                    stack.append(b)
                elif u in test and u not in prod: stack.append(u)
                elif '#' in u: pass
                elif u in prod: direct[u].add(n)
            # methods of test types
            if d['kind']=='type':
                for m in test:
                    if m.startswith(n+'.'): stack.append(m)
    return seen,direct
if __name__=='__main__':
    print('new decls',len(new),new[:200])
