import json,sys,glob
for p in sorted(glob.glob(sys.argv[1]+'/**/stop-takes-a-card-back.jsonl',recursive=True)):
    print('##',p.split('/')[1])
    for l in open(p):
        r=json.loads(l); print({k:r.get(k) for k in ('storage','dies','isHanded')},'waits',(r.get('waits') or {}).get('refusedTakes'),'stop',json.dumps(r.get('stopped') or r.get('answer') or '')[:160],'| rest',json.dumps({k:v for k,v in r.items() if k not in ('words','agents','storage','dies','isHanded','waits','ofTheAgent','id','at','stopped','before')})[:700])
