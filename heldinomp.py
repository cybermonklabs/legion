# Each message's hand-over (its entry's time) against its real place: the newest time among the rows before it.
import json,sys,re,glob,datetime
iso=lambda s: datetime.datetime.fromisoformat(s.replace('Z','+00:00')).timestamp()
run=sys.argv[1]
for b in sorted(glob.glob(f'/legion/scratch/tmp/tester/cfinal/run-{run}/tester-pi-*')):
    f=glob.glob(b+'/**/final-native-journal.jsonl',recursive=True)[0]; newest=0; comp=[]; held=[]; n=0
    for z in open(f):
        if not z.strip(): continue
        e=json.loads(z)
        if 'timestamp' not in e: continue
        t=iso(e['timestamp']); m=re.findall(r'-(r\d\d-n\d{4})-t',json.dumps(e.get('content') or '')) if e.get('type')=='custom_message' else []
        if e.get('type')=='compaction': comp.append(t)
        if m:
            n+=len(set(m)); w=newest-t
            if w>2: held.append((w,m[0],t))
        newest=max(newest,t)
    line=f"{b.split('tester-pi-')[1]:14s} messages {n} compactions {len(comp)} held over 2 s in the program: {len(held)}"
    if held:
        first=min(held,key=lambda h:h[2]); near=min(comp,key=lambda c:abs(c-first[2])) if comp else 0
        line+=f" | longest {max(h[0] for h in held):.1f} s | first {first[1]} handed {first[2]-near:+.2f} s from a compaction | {[ (h[1][4:],round(h[0],1)) for h in held][:16]}"
    print(line[:620])
