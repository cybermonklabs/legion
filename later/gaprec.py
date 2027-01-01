import json,sys,re
for l in open(sys.argv[1]):
    try: x=json.loads(l)
    except Exception: continue
    ts=(x.get('timestamp') or '')[11:23]
    d=x.get('data')
    recs=[x] if 'recordedAt' in x else (d.get('records') or []) if isinstance(d,dict) else []
    hit=False
    for r in recs:
        t=json.dumps(r.get('payload'))
        if 'gap' in t.lower() or 'missing' in t: hit=True; print(ts or r.get('recordedAt'),'REC',r['kind'],re.sub(r'Messages to this session since[^"]*','<the line>',t)[:520])
    if not recs and 'may be missing' in l: print(ts,x.get('type'),x.get('customType'),(x.get('id') or ''),re.sub(r'\s+',' ',json.dumps(x.get('content') or (x.get('message') or {}).get('content') or x.get('data')))[:260], json.dumps(x.get('details'))[:260])
