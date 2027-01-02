import json,glob,sys,re
run,job,rnd=sys.argv[1:4]
d=glob.glob(f'/legion/scratch/tmp/tester/cfinal/run-{run}/{job}/**/server-stops-order.jsonl',recursive=True)[0].rsplit('/',1)[0]
q=[json.loads(z) for z in open(d+'/server-stops-order.jsonl')]; q=[o for o in q if o['round']==rnd][0]
seq={e['words']:e for e in q['entries']}; cop={e['words']:e for e in q['copies']}
rows=[]
for i,z in enumerate(open(d+'/final-native-journal.jsonl')):
    e=json.loads(z); m=e.get('message') or {}
    c=e.get('content',m.get('content','')) ; c=c if isinstance(c,str) else '\n'.join(b.get('text','') for b in (c or []) if isinstance(b,dict))
    kind=e.get('type')+('/'+str(m.get('role')) if m else '')+('/'+str(e.get('customType')) if e.get('customType') else '')
    w=re.findall(r'HOST-RECORDS-in-order-[0-9a-f]+-'+rnd+r'-n\d{4}-t\d+',c) if kind.startswith(('custom_message','message/user')) else []
    rows.append((i,e.get('timestamp'),kind,w,e))
order=[(i,t,k,v) for i,t,k,w,e in rows for v in dict.fromkeys(w)]
new=0; late=[]
for n,(i,t,k,v) in enumerate(order):
    s=seq[v]['seq']
    if s<new: late.append(n)
    else: new=s
print('late at positions',late,'of',len(order))
import datetime
ms=lambda a: datetime.datetime.utcfromtimestamp(a/1000).strftime('%H:%M:%S.%f')[:-3]
if late:
    a=max(0,late[0]-26); b=min(len(order),late[-1]+6)
    for n in range(a,b):
        i,t,k,v=order[n]
        print('*' if n in late else ' ',n,'line',i,(t or '')[11:23],k.replace('custom_message/envoy-message','card'),v[-9:],'seq',seq[v]['seq'],'logged',ms(seq[v]['at']),'copied',ms(cop[v]['at']) if v in cop else '-')
