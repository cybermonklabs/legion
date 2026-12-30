import json,pathlib,datetime,sys
F=pathlib.Path('/legion/scratch/tmp/tester/cfinal/run-'+sys.argv[1])
def iso(x): return datetime.datetime.fromtimestamp(x/1000,datetime.timezone.utc).strftime('%H:%M:%S')
for f in sorted(F.rglob('listener-change.jsonl')):
    job=f.relative_to(F).parts[0]; _=0; rows=[json.loads(l) for l in open(f)]
    print('=====',job,json.dumps({k:v for k,v in rows[0].items() if k!='at'})[:200]); last=None
    for r in rows:
        if r['step'] in('changed','changed again','left','came back') or r['step'].startswith('told since'): print('  ',iso(r['at']),'**',r['step'],json.dumps({k:v for k,v in r.items() if k in('since','allowed','copies')}))
        h=(r.get('held') or {}).get('quiet')
        if not h: continue
        k=json.loads(h['known']) if h.get('known') else {}; e=k.get('expiry') or {}
        s=json.dumps({'lost':[(x['stream_id'][:6],x['sequence'],iso(x['due_at'])) for x in e.get('lost',[])],'open':[(x['sequence'],iso(x['stored_at'])) for x in e.get('open',[])],'told':e.get('told'),'under':(e.get('told_under') or '')[11:19],'judged':(e.get('judged') or {}).get('sequence'),'write':k.get('expiry_write'),'seen':iso(k['last_seen']) if k.get('last_seen') else None})
        t=(r.get('told') or {}).get('quiet')
        if s!=last or r['step'] in('told of the loss',): print('  ',iso(r['at']),r['step'][:26].ljust(26),'front',r.get('first'),'told',t,'ack',h['consumer']['ack_floor']['stream_seq'],s); last=s
