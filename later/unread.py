import json,sys,re,datetime
d='pi/follows/native-clears-silent/'
U=None
for l in open('relay.jsonl'):
    r=json.loads(l)
    if r.get('kind')=='published':
        e=r['envelope']; print('published',datetime.datetime.utcfromtimestamp(r['at']/1000).strftime('%H:%M:%S.%f')[:12],e['payload_summary'][:60],e['topic'][-36:],e['event_id'][:8],r.get('ack',{}).get('seq'))
        if 'unread-at-the-clear' in e['payload_summary']: U=e['event_id']
print('U',U)
for n in (0,1,2):
    print('## conversation',n)
    for l in open(d+f'conversation-{n}.jsonl'):
        try: x=json.loads(l)
        except Exception: continue
        t=json.dumps(x)
        ct=x.get('customType') or x.get('type')
        dd=x.get('data') or x
        k=dd.get('kind') if isinstance(dd,dict) else None
        if U in t or k in ('native-session','follow-change') :
            print((x.get('timestamp') or '')[11:23],ct,k,json.dumps((dd.get('payload') if isinstance(dd,dict) else dd))[:420])
print('## events')
for l in open(d+'final-events.log'):
    if not l.startswith('{'): continue
    x=json.loads(l)
    if U in l: print(datetime.datetime.utcfromtimestamp(x.get('at',0)/1000).strftime('%H:%M:%S.%f')[:12],x.get('operation'),(x.get('binding') or {}).get('sessionId','')[:8],l[:300].replace('\n',' '))
