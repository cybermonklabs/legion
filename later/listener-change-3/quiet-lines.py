import json,pathlib,re,datetime
F=pathlib.Path('/legion/scratch/tmp/tester/cfinal/run-52800081070')
def ms(t): return datetime.datetime.fromisoformat(t[:23]+'+00:00')
for job in ('released-handed-on','released-handed-on-3copies','released-direct','released-direct-3copies'):
    f=next((F/f'tester-{job}').rglob('listener-change.jsonl')); d=f.parent
    rows=[json.loads(l) for l in open(f)]
    q=[json.loads(l) for l in open(d/'quiet'/'final-journal.jsonl')]
    sid=q[0].get('id'); told=[x['timestamp'] for x in q if x.get('content') and 'may be missing' in str(x['content'])]
    print('=====',job,'quiet',sid,'told',[t[11:23] for t in told],'mail',[(x['timestamp'][11:19],str(x.get('content'))[:60].replace('\n',' ')) for x in q if x.get('type')=='custom_message' and 'may be missing' not in str(x['content'])][:4])
    for r in rows:
        h=(r.get('held') or {}).get('quiet')
        if h and r['step'] in('round 9','round 10','the end of the new connections','told of the loss','after more answers'): print('  ',r['step'],json.dumps(h)[:900])
    n=0
    for l in open(d/'listener-lines.jsonl'):
        if sid and sid in l:
            o=json.loads(l); t=o.get('line') or l
            m=re.search(r'\\?"time\\?":\\?"([^"\\]+)',l); at=m.group(1)[11:23] if m else ''
            msg=re.search(r'\\?"msg\\?":\\?"(.{0,170})',l); 
            if at>'17:30:30' and n<60 and job=='released-handed-on': print('   ',at,(msg.group(1) if msg else l[:200])); n+=1
