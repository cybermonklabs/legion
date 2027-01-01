import json,sys,glob,os
for run in sys.argv[1:]:
    for d in sorted(glob.glob(f'run-{run}/tester-*/evidence/handled-loaded-role-resume')):
        x=d+'/codex/handled/loaded-role-resume/'
        print('==',run,d.split('/')[1][7:])
        t0=None; ev=[]
        for l in open(d+'/relay.jsonl'):
            e=json.loads(l)
            if e.get('kind')=='http-get' and '/v1/roles/' in e.get('path',''):
                try: r=json.loads(e['response'])
                except Exception: r={}
                ev.append((e['at'],'claim',{k:(r.get(k)[:13] if isinstance(r.get(k),str) else r.get(k)) for k in ('holder','client_instance_id','claim_revision','claimed_at','previous_session_id')}))
        for l in open(x+'fork-topics.jsonl'):
            e=json.loads(l); ev.append((e['at'],e['step'],{k:str(e[k])[:13] for k in ('before','thread','source','child') if k in e}))
        if os.path.exists(x+'role-resume.jsonl'):
            for l in open(x+'role-resume.jsonl'):
                e=json.loads(l); s=e.get('session') or {}
                ev.append((e['at'],e['step'],{'owner':e.get('owner'),'session':(s or {}).get('session_id','')[:13] if isinstance(s,dict) else None}))
        for l in open(x+'served-by.jsonl'):
            e=json.loads(l); ev.append((e['at'],'served',{'thread':e['thread'][:13],'plugin':[(p.get('pid'),p.get('started')) for p in (e.get('plugins') or [])]}))
        ev.sort(key=lambda z:z[0]); t0=ev[0][0]
        for a,s,v in ev[:26]: print(f'{(a-t0)/1000:8.2f}',s,json.dumps(v)[:230])
