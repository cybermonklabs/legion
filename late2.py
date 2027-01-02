# For each slow stop: how many messages came later than 2 s from their first try, and the stretch of sending that they cover.
import json,glob,re,sys,datetime,statistics as st,collections
iso=lambda s: datetime.datetime.fromisoformat(s.replace('Z','+00:00')).timestamp()*1000
run=sys.argv[1]; G=collections.defaultdict(list)
for b in sorted(glob.glob(f'/legion/scratch/tmp/tester/cfinal/run-{run}/tester-pi-*-stops-[0-9]')):
    d=glob.glob(b+'/**/server-stops-order.jsonl',recursive=True)[0].rsplit('/',1)[0]; newest=0; H={}
    for z in open(d+'/final-native-journal.jsonl'):
        e=json.loads(z); newest=max(newest,iso(e['timestamp'])) if 'timestamp' in e else newest
        if e.get('type')!='custom_message': continue
        for r,n in re.findall(r'-(r\d\d)-n(\d{4})-t',json.dumps(e.get('content'))): H.setdefault((r,n),newest)
    sig={o['round']:o['signal'] for o in map(json.loads,open(d+'/server-stops-rounds.jsonl'))}
    for q in map(json.loads,open(d+'/server-stops-order.jsonl')):
        r=q['round']; L=[]
        for s in q['sends']:
            t=H.get((r,f"{s['number']:04d}"))
            if t is not None and t-s['firstTry']>2000: L.append(s['firstTry'])
        kind=('mailbox' if 'mail-' in b else 'log',sig[r]); G[kind].append((len(L),(max(L)-min(L)+600)/1000 if L else 0,len(q['sends'])))
for k,v in sorted(G.items()):
    s=[x[1] for x in v]; print(k,'stops',len(v),'| messages later than 2 s: median',st.median(x[0] for x in v),'max',max(x[0] for x in v),'of',v[0][2],'| stretch of sending: median %.1f s, longest %.1f s'%(st.median(s),max(s)),'| share of an hour: median %.2f %%, longest %.2f %%'%(st.median(s)/36,max(s)/36))
