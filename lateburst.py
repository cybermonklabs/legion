import json,glob,re,sys,datetime
iso=lambda s: datetime.datetime.fromisoformat(s.replace('Z','+00:00')).timestamp()*1000
hm=lambda t: datetime.datetime.fromtimestamp(t/1000,datetime.timezone.utc).strftime('%H:%M:%S.%f')[:-3]
run=sys.argv[1]
for job in sys.argv[2:]:
    b=f'/legion/scratch/tmp/tester/cfinal/run-{run}/tester-pi-{job}'; d=glob.glob(b+'/**/server-stops-order.jsonl',recursive=True)[0].rsplit('/',1)[0]
    R=[json.loads(z) for z in open(d+'/server-stops-order.jsonl')]; rows=[json.loads(z) for z in open(d+'/final-native-journal.jsonl') if z.strip()]
    comp=[(i,iso(e['timestamp']),e.get('tokensBefore')) for i,e in enumerate(rows) if e.get('type')=='compaction']
    print('##',job,'compactions',[(i,hm(t),k) for i,t,k in comp])
    for q in R:
        place={e['words']:e['seq'] for e in q['entries']}; newest=0; late=[]; order=[]
        for i,e in enumerate(rows):
            if e.get('type')!='custom_message': continue
            for w in re.findall(r'HOST-RECORDS-[\w-]*-r\d\d-n\d{4}-t\d+x?',json.dumps(e.get('content'))):
                if w in place and w not in [o[1] for o in order]: order.append((i,w,iso(e['timestamp']),str((e.get('details') or {}).get('handOver'))))
        for i,w,t,h in order:
            s=place[w]
            if s<newest: late.append((i,w[-16:],s,hm(t),h))
            else: newest=s
        if late: print(q['round'],'stop',hm(q['stoppedAt']) if q.get('stoppedAt') else {k:q[k] for k in q if k.endswith('At')},'late',len(late),late[0],late[-1],'rows before/after:',[(i,w[-16:],hm(t),h) for i,w,t,h in order if late[0][0]-3<=i<late[0][0] or late[-1][0]<i<=late[-1][0]+3])
