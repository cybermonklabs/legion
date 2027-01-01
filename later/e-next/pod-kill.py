import json,sys,glob,os,re
b=sys.argv[1]
d=(glob.glob(b+'/evidence/*/*/handled/record-before-answer'))[0]
top=d.split('/')[:-3]; top='/'.join(top)
print(os.path.basename(b), 'sql storage in the pod:', 'OMP_SESSION_SQL' in open(d+'/sandbox-1.json').read(), 'uids', [p['uid'][:8] for p in json.load(open(d+'/pods.json'))])
print(' relay files', [f for f in os.listdir(top) if 'relay' in f or 'deliver' in f])
kills=[json.load(open(f))['at'] for f in sorted(glob.glob(d+'/killed-*.json'))]
m=[]
for f in glob.glob(d+'/before-kill-records.jsonl')+glob.glob(d+'/before-kill-journal.jsonl')+glob.glob(d+'/person-before-kill-records.jsonl'):
    ks=[]
    for l in open(f):
        try: r=json.loads(l)
        except Exception: continue
        def walk(x):
            if isinstance(x,dict):
                if 'kind' in x and isinstance(x.get('kind'),str) and 'payload' in x: ks.append((x['kind'],(x['payload'] or {}).get('outcome',{}) if isinstance(x['payload'],dict) else ''))
                for v in x.values(): walk(v)
            elif isinstance(x,list):
                for v in x: walk(v)
        walk(r)
    print(' ',os.path.basename(f),[k if not o else k+':'+str(o.get('kind') if isinstance(o,dict) else o) for k,o in ks][-6:])
rel=top+'/relay.jsonl'
if os.path.exists(rel):
    rows=[json.loads(l) for l in open(rel) if l.strip()]
    print('  kills at',kills)
    for r in rows:
        s=json.dumps(r)
        if 'after-append' in s or r.get('kind') in('done','ack','settled') or 'done' in s[:200]:
            print('   ',r.get('at'),s[:150])
for f in sorted(glob.glob(d+'/final-transcript.jsonl')+glob.glob(d+'/final-journal.jsonl')):
    n=0
    for l in open(f):
        if 'Reference, not a new request' in l and 'after-append' in l: n+=1
    print('  rows that quote the handled words as reference:',n)
