import json,sys,datetime
d=sys.argv[1]
names=['handled-before-the-turn','kept-first','kept-second','after-it','of-the-person-after-the-stop','a-person-asks','HOST-RECORDS-MODEL-ACK','HOST-RECORDS-SIDE']
iso=lambda ms: datetime.datetime.utcfromtimestamp(ms/1000).strftime('%H:%M:%S.%f')[:-3]
for k,line in enumerate(open(d+'/final-native-transcript.jsonl')):
    r=json.loads(line); hit=[n for n in names if n in line]
    a=r.get('attachment') or {}
    m=r.get('message') or {}
    c=m.get('content'); c=c if isinstance(c,str) else json.dumps(c)
    print('T',k,(r.get('timestamp') or '')[11:23],r.get('type'),r.get('subtype') or '',a.get('type') or '',r.get('operation') or '',hit,(c or '')[:110].replace('\n',' ') if not hit else '')
print()
for line in open(d+'/final-records.jsonl'):
    r=json.loads(line); t=json.dumps(r); hit=[n for n in names if n in t]
    at=r.get('at') or r.get('time') or 0
    print('R',iso(at) if isinstance(at,(int,float)) and at>1e12 else at,r.get('kind'),hit,((r.get('payload') or {}).get('state') or (r.get('payload') or {}).get('outcome') or ''),t[-160:] if hit else '')
