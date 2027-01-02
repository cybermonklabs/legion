import sys,re,json
f,role,lo,hi=sys.argv[1],sys.argv[2],int(sys.argv[3]),int(sys.argv[4]); who='?';k=0;rows=[]
for l in open(f,errors='replace'):
    m=re.search(r'plain_cases_test.go:\d+: (.*) logged:',l)
    if m: k+=1; who='%d'%k
    m=re.search(r'\{"time".*',l)
    if not m: continue
    try: d=json.loads(m.group(0))
    except Exception: continue
    s=d.get('stream_seq')
    if s is None or not lo<=int(s)<=hi: continue
    if role not in l: continue
    name=d.get('msg') or d.get('message')
    drop={'time','severity','message','program','replica','lifetime_id','lifetime_start','event','line','ts','machine_id','instance','level','msg','stream_seq','stream'}
    rows.append((d['time'][11:23],who,int(s),name[:60],' '.join(f'{a}={str(b)[:70]}' for a,b in d.items() if a not in drop)[:260]))
rows.sort()
for r in rows[:int(sys.argv[5]) if len(sys.argv)>5 else 40]: print(*r)
print(len(rows))
