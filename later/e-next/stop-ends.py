# For each message that a Stop ended: its ends in the record, in order, in each saved state of a Stop row.
import json,sys,glob,collections
for run in sys.argv[1:]:
    for p in sorted(glob.glob(f'/legion/scratch/tmp/tester/cfinal/run-{run}/tester-*/evidence/*/**/*records*.jsonl',recursive=True)):
        q=p.split('/evidence/')[1]
        if 'stop' not in q or not ('restart' in q or 'final' in q or 'returned' in q or 'upgraded' in q): continue
        by=collections.OrderedDict()
        for l in open(p):
            try: r=json.loads(l)
            except Exception: continue
            if r.get('kind')!='completion': continue
            i=r['payload']['identity']; o=r['payload']['outcome']; pe=i.get('person')
            k=(str((pe or {}).get('id') or (pe or {}).get('message_id') or i.get('eventId'))[:6], (pe or {}).get('attempt'), (pe or {}).get('mode'))
            by.setdefault(k,[]).append(o['kind'])
        hit=[f"{k[0]}#{k[1]}:{k[2]}={'>'.join(v)}" for k,v in by.items() if any(x in ('withdrawn','stop-not-known') for x in v)]
        if hit: print(run,'/'.join(q.split('/')[-3:]),' '.join(hit)[:300])
