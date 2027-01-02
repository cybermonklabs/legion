import json,glob,sys,datetime,re,collections
iso=lambda s: datetime.datetime.strptime(re.sub(r'(\.\d{1,6})\d*Z$',r'\1Z',s if '.' in s else s[:-1]+'.0Z'),'%Y-%m-%dT%H:%M:%S.%fZ').replace(tzinfo=datetime.timezone.utc).timestamp()*1000
run=sys.argv[1]; C=collections.Counter()
for base in sorted(glob.glob(f'/legion/scratch/tmp/tester/cfinal/run-{run}/tester-pi-*')):
    O=list(map(json.loads,open(glob.glob(base+'/**/server-stops-rounds.jsonl',recursive=True)[0]))); seen=set()
    L=[]
    for z in open(glob.glob(base+'/evidence/*/services/logs/fanout.log')[0],errors='replace'):
        try: e=json.loads(z)
        except Exception: continue
        L.append((iso(e['time']),e.get('msg',''),str(e.get('error',''))))
    for o in O:
        if o['round'] in seen: continue
        seen.add(o['round']); t0=o['signalledAt']
        hit=[(t-t0)/1000 for t,m,x in L if 9.5e3<=t-t0<=25e3 and ('a row has no answer' in m or 'cannot look at its place' in m)]
        kinds=sorted({m[:60] for t,m,x in L if 9.5e3<=t-t0<=25e3 and ('no answer' in m or 'cannot look' in m)})
        C[o['signal'],bool(hit)]+=1
        if hit: print(base.split('tester-pi-')[1],o['round'],o['signal'],'late end of a question at',[round(h,1) for h in hit][:4],kinds)
print(dict(C))
