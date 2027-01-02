import json,glob,sys,re
d=sys.argv[1]
W='HOST-RECORDS-unread-at-the-clear-3b3983f2'
N='has handled message'
req=glob.glob(d+'/**/model-requests.jsonl',recursive=True)[0]
n=0
for line in open(req):
    r=json.loads(line); n+=1
    s=json.dumps(r.get('input',r))
    if W in s or N in s:
        msgs=(r.get('input') or {}).get('messages',[])
        where=[]
        for i,m in enumerate(msgs):
            t=json.dumps(m)
            if W in t: where.append((i,m.get('role'),'message',t.count(W)))
            if N in t: where.append((i,m.get('role'),'line',t.count(N)))
        print(n,r.get('at'),len(msgs),where)
for f in ('final-left-transcript.jsonl',):
    p=glob.glob(d+'/**/'+f,recursive=True)[0]
    for k,line in enumerate(open(p)):
        if W in line or N in line:
            r=json.loads(line); a=r.get('attachment') or {}
            print(k,r.get('timestamp'),r.get('type'),a.get('type'),'held' if a.get('heldContent') else '', 'content' if a.get('content') else '', 'MSG' if W in line else '', 'LINE' if N in line else '', (re.search(r'event_id: \S+|message: \S+|id: [0-9a-f-]{36}',line) or [''])[0])
rel=glob.glob(d+'/**/relay.jsonl',recursive=True)[0]
for line in open(rel):
    if W in line and '52086d74' in line: print('the id is of this message'); break
