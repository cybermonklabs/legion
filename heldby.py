# For each receipt/heartbeat refused with a long wait: what the session did until that verb went out again.
import json,glob,re,datetime
iso=lambda s: datetime.datetime.fromisoformat(s.replace('Z','+00:00')).timestamp()*1000
for f in sorted(glob.glob('/legion/scratch/tmp/tester/cfinal/run-53296102678/**/native-answers.jsonl',recursive=True)):
    d=f.rsplit('/',1)[0]; job=re.search(r'tester-pi-([\w-]+)',f).group(1); A=[json.loads(z) for z in open(f)]
    ans={a.get('id'):a for a in reversed(A) if a['what']=='answer'}; H={}; lg={}
    for z in open(d+'/final-native-journal.jsonl'):
        e=json.loads(z)
        if e.get('type')=='custom_message':
            for w in re.findall(r'-(r\d\d-n\d{4})-t\d+',json.dumps(e.get('content'))): H.setdefault(w,iso(e['timestamp']))
    for q in map(json.loads,open(d+'/server-stops-order.jsonl')):
        for e in q['copies'] or q['entries']: lg.setdefault(re.search(r'-(r\d\d-n\d{4})-',e['words']).group(1),e['at'])
    G=sorted(H.values())
    for a in A:
        if a['what'] not in('call-receipt','call-heartbeat'): continue
        r=ans.get(a.get('id'))
        if not r or not r['waits'] or max(r['waits'])<2500: continue
        t=r['at']; nxt=min((x['at'] for x in A if x['what']==a['what'] and x['at']>t),default=None); e=nxt or t+max(r['waits'])
        mails=[x for x in A if x['what']=='call-mail' and t<=x['at']<=e]; given=[g for g in G if t<=g<=e]
        pts=[t]+given+[e]; gaps=[(pts[i+1]-pts[i],pts[i],pts[i+1]) for i in range(len(pts)-1)]; big=max(gaps)
        wait=sum(1 for w in lg if lg[w]<=big[1] and H.get(w,9e15)>=big[2]-1)
        mw=max((max(ans[x['id']]['waits'] or [0]) for x in A if x['what']=='call-mail' and x.get('id') in ans and t-12000<=ans[x['id']]['at']<=e),default=0)
        print(f"{job:12s} {a['what'][5:]:9s} named {max(r['waits'])/1000:5.1f} until its next {(e-t)/1000:5.1f}s: mail calls {len(mails):2d}, handed over {len(given):4d}, longest gap {big[0]/1000:5.1f}s at +{(big[1]-t)/1000:.1f} with {wait} in the mailbox; a mail refusal then named {mw/1000:.1f}")
