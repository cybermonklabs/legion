import sys,re,datetime
def secs(t):
    h,m,s=t.split(':'); return int(h)*3600+int(m)*60+float(s)
for run in sys.argv[1:]:
    d=f"{run}/out/press"
    gaps=[];p=None
    for line in open(f"{d}/postgres/pg-activity-0.tsv"):
        f=line.rstrip('\n').split('\t')
        if len(f)<13 or f[3]!='dispatch-e2e-pg-activity' or f[12]!='sampler': continue
        s=secs(f[0].split('T')[1].rstrip('Z'))
        if p is not None and s-p>0.06: gaps.append((p,s))
        p=s
    n=0;hit=0
    for line in open(f"{d}/server.log"):
        if 'msg="dispatch: request"' not in line or 'user_agent=inbox-open-press' not in line or 'route=/ws/' in line: continue
        m=dict(re.findall(r'(\w+)=(\S+)',line))
        if int(m.get('db_ms',0))<150: continue
        end=secs(m['time'].split('T')[1].rstrip('Z')); start=end-int(m['elapsed_ms'])/1000
        ov=sum(max(0,min(end,b)-max(start,a)) for a,b in gaps)
        n+=1; hit+= ov>=0.5*(end-start)
        print(f"{run} {m['route']} {m['time'][11:23]} elapsed {m['elapsed_ms']} db {m['db_ms']} sampler-gap-overlap {ov*1000:.0f} ms")
    tot=sum(b-a for a,b in gaps)
    print(f"{run}: {n} stalls, {hit} with >=half their time inside sampler gaps; gaps>60ms total {tot:.1f}s in {len(gaps)} gaps")
