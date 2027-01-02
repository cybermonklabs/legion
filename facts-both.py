# facts-both.py: the list with include=plan_facts against the route behind Finished, member by member, read only. Arguments: offset:count ...
import json,subprocess,sys,collections
get=lambda p: json.loads(subprocess.run(['dispatch','api','--path',p],capture_output=True,text=True,check=True).stdout)
same=diff=0; ex=[]; seen=set(); facts=collections.Counter(); order=True; onlyone=[]
for a in sys.argv[1:]:
    at,n=map(int,a.split(':')); new={}; old={}; kn=[]; ko=[]
    for o in range(at,at+n,200):
        for i in get(f'/api/v2/issues?include=plan_facts&project=INFRA&status=done&sort=-closed_at&limit=200&offset={o}')['items']: new[i['key']]=i; kn.append(i['key'])
        for r in get(f'/api/v2/projects/INFRA/plans?limit=200&offset={o}')['items']: old[r['issue']]=r; ko.append(r['issue'])
    order&=kn==ko; onlyone+=sorted(set(new)^set(old)); seen|=set(new)&set(old)
    if len(kn)!=len(set(kn)): print('the list gives an issue twice at',a)
    for k in set(new)&set(old):
        f=new[k]['plan_facts']; r=old[k]
        for m,v in f.items():
            if v==r.get(m): same+=1
            else: diff+=1; ex.append((k,m))
        facts['with a plan']+=bool(f['plans']); facts['rated']+=bool(f['ratings']); facts['with failures']+=f['failures']>0; facts['with fixes']+=f['fixes']>0; facts['with attempts']+=f['attempts']>0
        if new[k]['closed_at']!=r['closed_at']: ex.append((k,'closed_at'))
print(f"{len(seen)} issues in both; the same order {order}; in only one of them {onlyone[:6]}; members the same {same}, different {diff} {dict(collections.Counter(m for _,m in ex))} {ex[:4]}; {dict(facts)}")
