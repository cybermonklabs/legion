import json,sys,datetime
W=sys.argv[1]
def t(x):
    v=x.get('timestamp') or x.get('recordedAt') or x.get('at') or ''
    return datetime.datetime.fromtimestamp(v/1000,datetime.timezone.utc).strftime('%H:%M:%S.%f')[:12] if isinstance(v,(int,float)) else str(v)[11:23]
for f in sys.argv[2:]:
    print('==',f)
    for n,l in enumerate(open(f)):
        if W not in l: continue
        try: x=json.loads(l)
        except Exception: print(n,'unparsed',l[:200]); continue
        b=json.dumps(x.get('message') or x.get('payload') or x.get('content') or x)
        i=b.find(W)
        print(n,t(x),x.get('type') or x.get('kind'),x.get('subtype') or '',(x.get('sessionId') or '')[:8],'|',b[max(0,i-420):i+230])
