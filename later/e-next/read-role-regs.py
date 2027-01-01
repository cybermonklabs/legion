import json,sys
for d in sys.argv[1:]:
    x=d+'/evidence/handled-loaded-role-resume/codex/handled/loaded-role-resume/'
    print('==',d); t0=None
    for l in open(x+'fork-topics.jsonl'):
        e=json.loads(l); t0=t0 or e['at']
        r=e.get('registrations')
        if not r: continue
        f=lambda z:f"{z['session'][9:13]} status {z.get('status')} by {str(z.get('client_instance_id'))[:6]} topics {len((z.get('interests') or {}).get('topics') or [])} {'ROLE' if 'notifications.role' in json.dumps(z.get('interests')) else ''}"
        print(f"{(e['at']-t0)/1000:7.2f} {e['step'][:42]:42} record={str((e.get('sessionRecord') or {}).get('session_id'))[9:13]} {(e.get('sessionRecord') or {}).get('source')} handoff={e.get('handoff','')[9:13]} | leaving {f(r['left'])} | resumed {f(r['resumed'])}")
