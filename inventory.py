import re,sys,subprocess,collections,json
repo=sys.argv[1]; table=sys.argv[2]
rows=[]
for l in open(table):
    m=re.match(r'\| `([A-Z]+) (/[^`]*)` \| (.*) \|\s*$',l)
    if m: rows.append((m[1],m[2],m[3].strip()))
def norm(p): return re.sub(r'\{[^}]*\}','{}',p.split('?')[0]).rstrip('/')
by=collections.defaultdict(list)
for me,p,b in rows: by[norm(p)].append((me,p,b))
pats=[(re.compile('^'+re.escape(k).replace(r'\{\}','[^/]+')+'$'),k) for k in by]
files=subprocess.run(['git','-C',repo,'ls-files','packages/daemon'],capture_output=True,text=True,check=True).stdout.split()
helpers={'issueDocumentsPath':'/issues/{}/artifacts','issueEventsPath':'/issues/{}/events','issueCommentsPath':'/issues/{}/comments','issueResultsPath':'/issues/{}/results','documentReviewsPath':'/artifacts/{}/reviews','stepTasksPath':'/issues/{}/step-tasks'}
out=[]; unk=[]
for f in files:
    if not f.endswith('.go'): continue
    if not f.endswith('_test.go') and '/testdata/' not in f and 'test' not in f.rsplit('/',1)[0]: continue
    for n,l in enumerate(open(repo+'/'+f,errors='replace'),1):
        found=[]
        for m in re.finditer(r'/api/v2(/[^\s`]*(?:"\s*\+\s*[^"]+?\s*\+\s*"[^"`]*)*(?:"\s*\+\s*[\w.\[\]()]+)?)',l):
            s=m[1]; s=re.sub(r'"\s*\+\s*[^"]+?\s*\+\s*"','{}',s); s=re.sub(r'"\s*\+\s*[\w.\[\]()]+$','{}',s); s=re.split(r'["`?,]',s)[0]; s=re.sub(r'%[sdqv]','{}',s); found.append(s.rstrip('/'))
        for h,p in helpers.items():
            if h+'(' in l and 'func '+h not in l: found.append(p)
        for s in found:
            s2=re.sub(r'\{[^}]*\}','{}',s)
            hit=by.get(s2) or [x for r,k in pats if r.match(s2) for x in by[k]]
            me=re.search(r'Method(\w+)|"(GET|POST|PUT|PATCH|DELETE) ',l); me=(me[1] or me[2]).upper() if me else None
            if not hit: unk.append((s2,f,n)); continue
            sel=[x for x in hit if x[0]==me] if me else hit
            out.append((s2,me,tuple(sorted({b for _,_,b in (sel or hit)})),f,n,l.strip()))
json.dump(out,open(sys.argv[3],'w'))
g=collections.defaultdict(list)
for o in out:
    if all(b.startswith('**stays') for b in o[2]): continue
    g[(o[0],o[1],o[2])].append(o)
tot=0; fs=set()
for (p,me,b),v in sorted(g.items(),key=lambda x:-len(x[1])):
    tot+=len(v); fs|={x[3] for x in v}
    print(len(v),len({x[3] for x in v}),me,p,'=>',' | '.join(b)[:150])
print('TOTAL',tot,'lines',len(fs),'files; unknown',len(unk)); 
for u,c in collections.Counter(u[0] for u in unk).most_common(40): print('  ?',c,u)
