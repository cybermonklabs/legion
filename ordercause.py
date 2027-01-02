import json,glob,re,sys
run=sys.argv[1]; tot={}
for f in sorted(glob.glob(f'/legion/scratch/tmp/tester/cfinal/run-{run}/*/**/server-stops-order.jsonl',recursive=True)):
    d=f.rsplit('/',1)[0]; job=f.split('/run-')[1].split('/')[1][7:]
    E=[json.loads(z) for z in open(d+'/final-native-journal.jsonl')]
    cards=[]; comp=[]
    for i,e in enumerate(E):
        if e.get('type')=='compaction': comp.append((i,e.get('timestamp')))
        if e.get('type')!='custom_message': continue
        c=e.get('content'); c=c if isinstance(c,str) else '\n'.join(b.get('text','') for b in (c or []) if isinstance(b,dict))
        for v in dict.fromkeys(re.findall(r'HOST-RECORDS-in-order-[0-9a-f]+-r\d\d-n\d{4}-t\d+',c)): cards.append((i,e['timestamp'],v))
    print('##',job,'compactions',len(comp))
    for o in map(json.loads,open(f)):
        seq={e['words']:e['seq'] for e in o['entries']}
        mine=[(i,t,v) for i,t,v in cards if v in seq]
        late=[]; new=(0,None,None)
        for n,(i,t,v) in enumerate(mine):
            if seq[v]<new[0]: late.append((i,t,v,new))
            else: new=(seq[v],i,t)
        handed=sorted(mine,key=lambda a:(a[1]))
        inv=sum(1 for a,b in zip(handed,handed[1:]) if a[1]<b[1] and seq[a[2]]>seq[b[2]])
        # a compaction that ends after the late one was handed over and before it was written
        explained=sum(1 for i,t,v,w in late if any(ci<i and ct>=t for ci,ct in comp))
        inround=[ct for ci,ct in comp if mine and mine[0][0]<ci<mine[-1][0]]
        print('  ',o['round'],'late',len(late),'with a compaction between',explained,'| handed over out of order',inv,'| compactions in the round',len(inround))
        k=tot.setdefault('relay' if 'relay' in job else 'native',[0,0,0,0,0,0]); k[0]+=1;k[1]+=len(late)>0;k[2]+=len(late);k[3]+=explained;k[4]+=inv;k[5]+=len(inround)
for k,v in tot.items(): print(k,dict(zip(['rounds','roundsLate','late','explained','handedOutOfOrder','compactions'],v)))
