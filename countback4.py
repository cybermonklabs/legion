"""countback4.py <dir with r.json, s.json, s.json.owed, out.txt> <phase> : what the database holds, counted for each row with the server's own expressions, against what production has."""
import json,subprocess,re,sys,os,csv,collections
D,phase=sys.argv[1:3]; H=os.path.dirname(os.path.abspath(__file__)); dsn=os.environ['DSN']; K=H; web=open(H+'/websearch-text.sql').read(); S=json.load(open(D+'/s.json')); R={r['n']:r for r in json.load(open(D+'/r.json'))}; owed=json.load(open(D+'/s.json.owed')); SHARE=float(os.environ.get('REACH_SCALE',1)); part=lambda x: round(x*SHARE) if SHARE!=1 else x
same={'1001':'140','1002':'24'}; far={l[1]:[part(int(x)) for x in l[6:12]] for l in csv.reader(open(K+'/postings.tsv'),delimiter='\t') if l[0]=='POSTINGS'}; docs={l.split('\t')[1]:[part(int(x)) for x in l.split('\t')[3:5]] for l in open(K+'/deep.tsv') if l.startswith('DOCS')}
q=[]
for n,s in S.items():
    r=R[n]; t="websearch_to_tsquery('english', "+web.replace('$1',"'"+s['query'].replace("'","''")+"'")+")"; ks=['issue','document','comment','ask','message'] if r['kinds']=='all' else r['kinds'].split(','); at=r['as_of']; m=re.search(r'project=([^&]+)',r['target']); pv=f"and v.project_key='{m[1]}'" if m else ''; pd=f"and coalesce(i.project_key, a.project_key)='{m[1]}'" if m else ''; vk=','.join("'"+k+"'" for k in ks if k!='document') or "'none'"
    q.append(f"""with q as (select {t} as tsq), w as (select tsq, regexp_replace(querytree(tsq), '<[0-9]*-?>', '&', 'g')::tsquery as words from q) select {n}, (select count(*) from public.search_text_versions v where v.search @@ words and v.search @@ tsq and v.kind in ({vk}) {pv} and v.started_at <= '{at}' and not exists (select from public.search_text_versions l where l.kind=v.kind and l.id=v.id and l.event_seq>v.event_seq and l.started_at <= '{at}')) + (select count(*) from public.document_search d join public.artifacts a on a.id = d.artifact_id left join public.issues i on i.key = a.issue_key where {'true' if 'document' in ks else 'false'} and d.search @@ tsq and d.created_at <= '{at}' {pd}), (select count(*) from public.search_text_versions v where v.search @@ words), (select count(*) from public.search_text_versions v where v.search @@ words and v.search @@ tsq), (select count(*) from public.document_search d where d.search @@ words), (select count(*) from public.document_search d where d.search @@ tsq), (select count(*) filter (where kind = 'comment') from public.search_text_versions v where v.search @@ words), (select count(*) filter (where kind = 'issue') from public.search_text_versions v where v.search @@ words), (select count(*) filter (where kind = 'ask') from public.search_text_versions v where v.search @@ words), (select count(*) filter (where kind = 'message') from public.search_text_versions v where v.search @@ words), (select count(*) from public.search_text_versions v where v.search @@ words and v.kind in ({vk}) and v.started_at <= '{at}'), (select count(*) from public.search_text_versions v where v.search @@ words and v.kind in ({vk}) and v.started_at <= '{at}' and not v.search @@ tsq) from w;""")
o=subprocess.run(['psql',dsn,'-qXAt','-F',' ','-v','ON_ERROR_STOP=1'],input="set statement_timeout = 0;\n"+'\n'.join(q),capture_output=True,text=True)
if o.returncode: sys.exit('PROVES NOTHING: '+o.stderr[:400])
got={l.split()[0]:list(map(int,l.split()[1:])) for l in o.stdout.splitlines()}; json.dump(got,open(f'{D}/counted-{phase}.json','w')); off=collections.defaultdict(list)
for n,g in got.items():
    w=same.get(n,n)
    if g[0]!=S[n]['found']: off['in scope unlike what was planted'].append((n,g[0],S[n]['found']))
    for i,(name,want) in enumerate((('reached',far[w][0]),('matching',far[w][1]),('documents reached',docs[w][0]),('documents matching',docs[w][1])),1):
        if g[i]<want: off[name+' below production'].append((n,g[i],want))
        elif g[i]>want: off[name+' above production'].append((n,g[i],want))
for n,g in got.items():
    w=same.get(n,n); ks=R[n]['kinds']
    for i,k in enumerate(('comment','issue','ask','message')):
        if g[5+i]<far[w][2+i]: off[f'reached {k}s below production'].append((n,g[5+i],far[w][2+i]))
    let=sum(far[w][2+i] for i,k in enumerate(('comment','issue','ask','message')) if ks=='all' or k in ks.split(','))
    if g[9]<let: off['of the row\'s kinds and past time, reached below production\'s of these kinds'].append((n,g[9],let))
    if far[w][0]>far[w][1] and g[10]<let-far[w][1]: off['tested against the whole query and refused, below production\'s least'].append((n,g[10],let-far[w][1]))
print(f'COUNTED {phase}: {len(got)} rows;','; '.join(f'{k}: {len(v)} {v[:4]}' for k,v in sorted(off.items())) or 'every count is production\'s')
if phase=='padded':
    before=json.load(open(f'{D}/counted-planted.json')); print('COUNTED in scope, changed by the padding:',[n for n in got if got[n][0]!=before[n][0]])
    L=[(g,x,a) for g,o_ in owed.items() for x,(a,b) in o_['lists'].items()]; o=subprocess.run(['psql',dsn,'-qXAt','-F',' '],input="set statement_timeout = 0;\n"+'\n'.join(f"select '{g}', '{x}', {a}, count(*) from public.search_text_versions where search @@ '{x}'::tsquery;" for g,x,a in L),capture_output=True,text=True); T=[l.split() for l in o.stdout.splitlines()]
    low=[(t[0],int(t[2]),int(t[3])) for t in T if int(t[3])<int(t[2])]; high=[(t[0],int(t[2]),int(t[3])) for t in T if int(t[3])>int(t[2])]; print(f'COUNTED words of their own: {len(T)}; in fewer texts than in production: {len(low)} {low[:6]}; in more: {len(high)} {sorted(high,key=lambda x:x[1]-x[2])[:6]}')
bad = [k for k in off if 'above' not in k]; bad += ['in scope, changed by the padding'] if phase == 'padded' and any(got[n][0] != before[n][0] for n in got) else []; bad += ['a word in fewer texts than in production'] if phase == 'padded' and low else []
if phase != 'padded': bad = [k for k in bad if 'comments below' not in k and k not in ('reached below production', 'matching below production')]  # the padding brings the comments that are still owed
print(f'COUNTED {phase} VERDICT:', 'fail: ' + '; '.join(bad) if bad else 'pass'); sys.exit(3 if bad else 0)
