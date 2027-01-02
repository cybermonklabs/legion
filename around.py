# One round second by second: live copies, mailbox copies, hand-overs, calls, answers.
import json,glob,re,sys,datetime
run,job,rnd=sys.argv[1:4]; stop=sys.argv[4]; to=float(sys.argv[5])
iso=lambda s: datetime.datetime.fromisoformat(s.replace('Z','+00:00')).timestamp()*1000
b=glob.glob(f'/legion/scratch/tmp/tester/cfinal/run-{run}/tester-pi-{job}')[0]
f=glob.glob(b+'/**/server-stops-order.jsonl',recursive=True)[0]; d=f.rsplit('/',1)[0]
S=iso('2027-01-02T'+stop+'+00:00'); R={}
q=[o for o in map(json.loads,open(f)) if o['round']==rnd][0]
num=lambda w: int(re.search(r'-n(\d{4})',w).group(1))
def add(t,k,v):
    s=int((t-S)//1000)
    if -2<=(t-S)/1000<=to: R.setdefault(s,{}).setdefault(k,[]).append(v)
for e in q['entries']: add(e['at'],'log',num(e['words']))
for e in q['copies']: add(e['at'],'box',num(e['words']))
seen=set()
for z in open(d+'/final-native-journal.jsonl'):
    e=json.loads(z)
    if e.get('type')=='compaction': add(iso(e['timestamp']),'COMPACTION',0)
    if e.get('type')!='custom_message': continue
    for w in re.findall(r'HOST-RECORDS-in-order-[0-9a-f]+-'+rnd+r'-n\d{4}-t\d+',json.dumps(e.get('content'))):
        if w not in seen: seen.add(w); add(iso(e['timestamp']),'given',num(w))
A=[json.loads(z) for z in open(d+'/native-answers.jsonl')]
ans={a.get('id'):a for a in reversed(A) if a['what']=='answer'}
for a in A:
    if a['what']=='live' and '-'+rnd+'-' in a['words']: add(a['at'],'live',num(a['words']))
    if a['what'].startswith('call-'):
        r=ans.get(a.get('id')); s=a['said']
        v=f"{a['what'][5:]}@{(a['at']-S)/1000:.1f}->"+(f"{(r['at']-a['at'])/1000:.2f}s {r['bytes']}B{' WAIT '+str(r['waits']) if r['waits'] else ''}"+(' '+json.dumps(r['said'])[:140] if r['waits'] or 'refusal' in r['said'] else '') if r else 'NONE')
        add(a['at'],'calls',v)
    if a['what']=='watcher': add(a['at'],'watcher',f"{a['server']} {a['type']}")
def rng(v):
    v=sorted(set(v)); return f'{v[0]}..{v[-1]}({len(v)})' if len(v)>1 else str(v[0])
for s in sorted(R):
    o=R[s]; print(f'{s:+4d}s',' '.join(f'{k} {rng(o[k])}' for k in('log','box','live','given') if k in o),'COMPACTION' if 'COMPACTION' in o else '','| '+'; '.join(o.get('calls',[]))[:int(sys.argv[6]) if len(sys.argv)>6 else 420] if 'calls' in o else '')
