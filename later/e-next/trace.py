import json,glob,os,sys
R=sys.argv[1]; rows=sys.argv[2] if len(sys.argv)>2 else 'ended-before-any-answer.jsonl'
base=f'tester/cfinal/run-{R}'
for f in sorted(glob.glob(base+'/**/'+rows,recursive=True)):
    d=os.path.dirname(f); o=json.loads(open(f).readline()); w=o['words']
    root=d
    while not os.path.exists(root+'/relay.jsonl'): root=os.path.dirname(root)
    rel=[json.loads(l) for l in open(root+'/relay.jsonl')]
    dl=[r for r in rel if r['kind']=='delivery' and w in json.dumps(r)]
    t0=dl[0]['at']; print('=====',os.path.basename(d),'delivered',t0)
    for r in rel:
        if r['kind']=='reply' and r.get('subject')==dl[0].get('reply'): print('   relay reply',r['at']-t0,r['data'])
    ev=sorted(glob.glob(d+'/*events.jsonl'),key=os.path.getmtime)
    seen=set()
    name=[e for e in ev if 'after-the-esc' in e or 'compacted' in e or 'still-compacts' in e]
    for e in name[-1:]:
        for l in open(e):
            x=json.loads(l)
            if x.get('operation')!='mod-event' or x['at']<t0-50: continue
            y={k:v for k,v in x.items() if k in('turnId','uuids','uuid','door','stopReason','done','words','end','row','answer','from','kinds')}
            if 'turnId' in y: y['turnId']=y['turnId'][:6]
            if 'from' in y: y['from']=[z.strip()[:90] for z in (y['from'] or [])][:5]
            print('  ',x['at']-t0,x['kind'],json.dumps(y)[:900])
