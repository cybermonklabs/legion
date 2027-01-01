import json,glob,sys
for run in sys.argv[1:]:
    e=glob.glob(f'run-{run}/tester-dies-with-a-message/evidence/*')[0]
    last=None; n=0; t0=None
    print('=====',run)
    for l in open(e+'/relay.jsonl',errors='replace'):
        try:o=json.loads(l)
        except Exception: continue
        at=o.get('at'); t0=t0 or at
        k=o.get('kind')
        if k=='reply': continue
        b={x:y for x,y in o.items() if x not in('at','kind','data','headers')}
        s=json.dumps(b)
        import re
        s=re.sub(r'"(last_seen|lastSeen|at|now|updated_at|message_id|id|event_id)": ?[^,}]+','',s); s2=s[:900]
        key=(k,s[:400] if k!='http' else str(o.get('status')))
        if key==last: n+=1; continue
        if n: print('   … same',n,'times'); n=0
        last=key; print(at-t0,k,s2)
    if n: print('   … same',n,'times, last at',at-t0)
