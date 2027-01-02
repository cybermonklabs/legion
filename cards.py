# Every Envoy card of each saved conversation by its message id: where it stands and how often. Twice in one conversation, or in both, is named.
import json,glob,re,sys,collections
run=sys.argv[1]
for b in sorted(glob.glob(f'/legion/scratch/tmp/tester/cfinal/run-{run}/tester-pi-*')):
    print('##',b.rsplit('/',1)[1]); P=collections.defaultdict(lambda: collections.Counter()); W={}; S={}
    for f in sorted(set(glob.glob(b+'/evidence/*/pi/**/*journal*.jsonl',recursive=True))):
        sid=None; rows=[json.loads(z) for z in open(f) if z.strip()]
        for e in rows:
            if e.get('type')=='session': sid=e.get('id')
        name=f.rsplit('/',1)[1]; where=f"{f.split('/')[-2]}/{name}"; S[where]=(sid,len(rows))
        for e in rows:
            if e.get('type')!='custom_message': continue
            c=e.get('content'); t=c if isinstance(c,str) else ''.join(x.get('text','') for x in c or [] if isinstance(x,dict))
            for card in re.split(r'(?m)^envoy:$',t)[1:]:
                m=re.search(r'(?m)^  id: (\S+)',card); i=m.group(1) if m else '?'
                P[i][where]+=1; w=re.search(r'HOST-RECORDS-([a-z-]+)',card); W[i]=w.group(1).strip('-') if w else card.strip()[:60].replace('\n',' ')
    for k,v in S.items(): print('  conversation file',k,v)
    for i,c in P.items():
        ids={S[w][0] for w in c}; most=max(c.values())
        print('  ',i[:13],W[i][:44].ljust(44),dict(c),'<< TWICE IN ONE' if most>1 else '','<< IN TWO CONVERSATIONS' if len(ids)>1 else '')
