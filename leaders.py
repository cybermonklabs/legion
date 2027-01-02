import json,glob,re,sys,datetime
run=sys.argv[1]
def ts(s): return datetime.datetime.strptime(s+'+0000','%Y/%m/%d %H:%M:%S.%f%z').timestamp()*1000
def iso(s): return datetime.datetime.fromisoformat(s.replace('Z','+00:00')).timestamp()*1000
hm=lambda a: datetime.datetime.fromtimestamp(a/1000,datetime.timezone.utc).strftime('%H:%M:%S')
for b in sorted(glob.glob(f'/legion/scratch/tmp/tester/cfinal/run-{run}/tester-pi-*')):
    fs=glob.glob(b+'/**/server-stops-order.jsonl',recursive=True)
    if not fs or 'relay' in b: continue
    d=fs[0].rsplit('/',1)[0]; lead=[]; meta=[]
    for g in glob.glob(b+'/evidence/*/services/logs/*.log'):
        n=g.rsplit('/',1)[1][:-4]
        if not re.fullmatch(r'(nats|native)\d',n): continue
        who=('envoy-' if n.startswith('nats') else 'native-')+n[-1]
        for z in open(g,errors='replace'):
            m=re.match(r'\[\d+\] (\S+ \S+) \[\w+\] .*new stream leader for \'(.*?) > (.*?)\'$',z.rstrip())
            if m: lead.append((ts(m.group(1)),m.group(3),who))
            m=re.match(r'\[\d+\] (\S+ \S+) \[\w+\] .*new metadata leader: (\S+?)/',z)
            if m: meta.append((ts(m.group(1)),m.group(2)))
    lead.sort(); meta.sort(); G=[]
    for z in open(d+'/final-native-journal.jsonl'):
        e=json.loads(z)
        if e.get('type')=='custom_message' and 'in-order' in json.dumps(e.get('content')): G.append(iso(e['timestamp']))
    G.sort(); print('##',b.split('tester-pi-')[1])
    Q={o['round']:o for o in map(json.loads,open(fs[0]))}
    for o in map(json.loads,open(d+'/server-stops-rounds.jsonl')):
        if o.get('isAtTheEnd'): continue
        q=Q[o['round']]; E=q['entries']
        g=[v for v in G if v>=E[0]['at']][:len(E)]
        gap,frm=max((y-x,x) for x,y in zip(g,g[1:]))
        st=q['copies'] or E
        # the stop: the record's own time is the round's end; take the stop from the count written before it
        n=o.get('storedBefore',o.get('writtenBefore')); stop=(E if 'storedBefore' in o else st)[n-1]['at']
        now={}
        for t,s,w in lead:
            if t<=stop: now[s]=w
        L=sorted(s.replace('KV_envoy_','').replace('ENVOY_','') for s,w in now.items() if w==o['leader'])
        ml=[w for t,w in meta if t<=stop and w.split('-')[0]==o['leader'].split('-')[0]]
        anew=[(t,s,w) for t,s,w in lead if stop<t<stop+40000 and now.get(s)==o['leader']]
        late=max([t-stop for t,s,w in anew],default=0)
        worst=max(v-e['at'] for v,e in zip(g,E))
        print('  ',o['round'],o['signal'],o['leader'],hm(stop),f'silent {gap/1000:5.1f}s worst wait {worst/1000:5.1f}s | it led:',','.join(L),'+meta' if ml and ml[-1]==o['leader'] else '',f'| all led again after {late/1000:.1f}s')
