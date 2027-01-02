import json,sys,re
n=0
for z in open(sys.argv[1]):
    n+=1; e=json.loads(z); t=e.get('type'); ts=(e.get('timestamp') or '')[11:23]; s=json.dumps(e)
    names=re.findall(r'-(r\d\d-n\d\d)x',s); seen=[]; [seen.append(a) for a in names if a not in seen]
    m=e.get('message') or {}; role=m.get('role','')
    x=''
    if t=='compaction': x=f"tokensBefore={e.get('tokensBefore')} firstKept={str(e.get('firstKeptEntryId'))[:8]}"
    elif t=='custom_message': x=e.get('customType','')
    elif t=='custom': x=e.get('customType','')
    elif role=='assistant': x=f"usage={(m.get('usage') or {}).get('input')}/{(m.get('usage') or {}).get('totalTokens')} stop={m.get('stopReason')}"
    print(n,ts,t,role,x,' '.join(seen)[:150],len(s),str(e.get('id'))[:8])
