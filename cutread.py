import json,sys,re
e=sys.argv[1]
def rows(f):
    out=[]
    for z in open(f'{e}/{f}'):
        z=z.strip()
        if z:
            try: out.append(json.loads(z))
            except Exception: out.append({'raw':z[:200]})
    return out
print('RECORDS before base')
for o in rows('before-base-2-records.jsonl'):
    print('  ',json.dumps({k:v for k,v in o.items() if k not in('sessionId','journalId','format','required')})[:420])
a=rows('before-base-2-transcript.jsonl'); b=rows('final-transcript.jsonl')
print('TRANSCRIPT last rows before base', len(a), 'final', len(b))
def show(o):
    t=json.dumps(o)
    m=o.get('message') or {}
    c=m.get('content') if isinstance(m,dict) else ''
    return ' | '.join(str(x) for x in (o.get('timestamp','')[11:23],o.get('type'),o.get('subtype') or o.get('operation') or '',('meta' if o.get('isMeta') else ''),(json.dumps(c) if c else json.dumps({k:v for k,v in o.items() if k in('content','attachment','prompt')}))[:330]))
for o in a[-9:]: print('  ',show(o))
print('ADDED after the return')
for o in b[len(a):len(a)+16]: print('  ',show(o))
