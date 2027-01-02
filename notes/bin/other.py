"""usage: other.py <base log> <log>...: how much slower each log's other server work is than the base log's, and its key fill"""
import re,sys,json,statistics as st
from collections import defaultdict
def dur(v):
    if isinstance(v,(int,float)): return v/1e9
    t=0
    for n,u in re.findall(r'([\d.]+)(h|ms|µs|us|ns|m|s)',str(v)): t+=float(n)*{'h':3600,'m':60,'s':1,'ms':1e-3,'µs':1e-6,'us':1e-6,'ns':1e-9}[u]
    return t
def read(p):
    w=defaultdict(list); fill=[]; last=None
    for l in open(p,errors='replace'):
        i=l.find('{"time":')
        if i<0: continue
        try: j=json.loads(l[i:])
        except Exception: continue
        m=j.get('message',''); 
        if m=='dispatch: key fill':
            from datetime import datetime
            t=datetime.fromisoformat(j['time'][:26]); 
            if last and 0<(t-last).total_seconds()<5: fill.append((t-last).total_seconds())
            last=t; continue
        if 'key fill' in m: continue
        for k in ('took','took_ms','duration','elapsed'):
            if k in j:
                v=j[k]/1000 if k=='took_ms' else dur(j[k])
                w[(m,str(j.get('index') or j.get('step') or j.get('job') or j.get('name') or ''))].append(v)
    return {k:st.median(v) for k,v in w.items()},st.median(fill) if fill else None
b,bf=read(sys.argv[1]); print('base fill step',bf,'other kinds of work',len(b))
for p in sys.argv[2:]:
    o,f=read(p); c=[k for k in o if k in b and b[k]>0.001]; r=sorted(o[k]/b[k] for k in c)
    print(p.split('/')[-1][-26:],'fill step ratio',round(f/bf,2) if f else None,'| other work: kinds',len(c),'median ratio',round(st.median(r),2) if r else None,'quartiles',[round(r[len(r)//4],2),round(r[3*len(r)//4],2)] if r else None)
