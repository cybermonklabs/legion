import json,re,sys,collections
real,model=sys.argv[1:3]
KNOWN={'last_seen','holder_epoch','claimed_at','host'}
S={s['name']:s['steps'] for s in json.load(open(sys.argv[3]))}
def load(p):
    o={}
    for l in open(p,errors='replace'):
        i=l.find('REPLAY {'); l=l[i+7:] if i>=0 else l
        if l.startswith('{') and '"scenario"' in l and '"step"' in l: d=json.loads(l); o[d['scenario'],d['step']]=d
    return o
R,M=load(real),load(model); assert len(R)==len(M)>0,(len(R),len(M)); c=collections.Counter(); ex={}
VOL={'updated_at','machine_id','claim_revision','stream_id','delivery','port','title','registered_at','created_at'}
def own(s,ts): return [t for t in ts if not t.startswith('notifications.agent.') or t=='notifications.agent.'+s]
cov=collections.Counter()
for k in sorted(R):
    st=S[k[0]][k[1]]; op=st['method']+' '+re.sub(r'(interests|roles)/(?!subscribe|unsubscribe|set|release)[^/?]+',r'\1/*',st['path'].split('?')[0])
    a,b=[json.loads(x[k]['body']) if x[k]['body'] and x[k]['body'].strip().startswith(('{','[')) else {'_text':x[k]['body']} for x in (R,M)]
    cov[op,R[k]['status']]+=1
    for f in ('removed','handed_back','warnings'):
        if a.get(f): cov[op,f]+=1
    if R[k]['status']!=M[k]['status']: c[op,'STATUS']+=1; ex.setdefault((op,'STATUS'),(k,st,a,b))
    for f in sorted(a.keys()|b.keys()):
        if f in VOL: continue
        x,y=a.get(f),b.get(f)
        if f=='topics' and x is not None and y is not None: y=own(a.get('session_id',''),y); x=own(a.get('session_id',''),x)
        if f=='warnings':
            x=[w for w in (x or []) if 'known-session' not in w and 'private stream subject' not in w]; y=y or []
            if op.endswith('/subscribe'): x=y=[]
        if x!=y: c[op,f]+=1; ex.setdefault((op,f),(k,st.get('body') or st['path'],x,y))
    for s in R[k]['rows'].keys()|M[k]['rows'].keys():
        x,y=R[k]['rows'].get(s),M[k]['rows'].get(s)
        if x is not None: x=own(s,x)
        if y is not None: y=own(s,y)
        if x!=y: c[op,'rows']+=1; ex.setdefault((op,'rows'),(k,st.get('body'),x,y))
print('COVERAGE'); [print('  ',k,v) for k,v in sorted(cov.items(),key=str)]
new={k:v for k,v in c.items() if k[1] not in KNOWN}
print('NOT COMPARED (times, epochs, host names)',sum(v for k,v in c.items() if k[1] in KNOWN))
print('DIFFERENCES',sum(new.values())); [print('  ',k,v,'\n        ',json.dumps(ex[k])[:750]) for k,v in new.items()]
sys.exit(1 if new else 0)
