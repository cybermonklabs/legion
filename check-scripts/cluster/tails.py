# tails.py <dir>: percentiles, slow changes, the same change old against new, and where the slow ones fall
import json,sys,glob,os
d=sys.argv[1]
load=lambda b,r,k="changes": json.load(open(f"{d}/{k}-{b}-{r}.json"))["stream"]
pct=lambda v,p: sorted(v)[min(len(v)-1,int(len(v)*p))]
def walks(s):
    t=sorted(int(x.split(" ",1)[0]) for x in s["requests"] if "/api/v2/issues?" in x and "key=" not in x and "ancestor=" not in x and "limit=0" not in x)
    out=[]
    for x in t:
        if out and x-out[-1][1]<3000: out[-1][1]=x
        else: out.append([x,x])
    return out
allv={"before":[],"after":[]}
for k,rounds in (("changes",(1,2)),("long",(1,))):
  for r in rounds:
    if not os.path.exists(f"{d}/{k}-after-{r}.json"): continue
    m={}
    for b in ("before","after"):
        s=load(b,r,k); ms=sorted(s["marks"],key=lambda x:x["at"]); v=[x["ms"] for x in ms]; m[b]=ms
        if k=="changes": allv[b]+=v
        print(k,r,b,"n",len(v),"p50",pct(v,.5),"p90",pct(v,.9),"p95",pct(v,.95),"max",max(v),">2s",sum(x>2000 for x in v))
    at=lambda b:{round(x["at"]/1000):x for x in m[b]}
    a,b=at("before"),at("after"); diff=sorted(((b[t]["ms"]-a[t]["ms"],t,b[t]["kind"],a[t]["ms"],b[t]["ms"]) for t in a if t in b and a[t]["kind"]==b[t]["kind"]),reverse=True)
    print("  same change, new minus old, largest:",diff[:6],"pairs",len(diff),"later by >1 s:",sum(x[0]>1000 for x in diff),"earlier by >1 s:",sum(x[0]<-1000 for x in diff))
    w=walks(load("after",r,k)); print("  whole reads of the new build, ms:",w)
    for name,ms in m.items():
        slow=[x for x in ms if x["ms"]>3000]; inside=[x for x in slow if any(x["at"]+x["ms"]>=s0 and x["at"]<=e0+1000 for s0,e0 in (w if name=="after" else []))]
        print("  slower than 3 s in",name,":",[(round(x["at"]/1000),x["kind"],x["ms"]) for x in slow],"| during a whole read:",len(inside) if name=="after" else "-")
for b,v in allv.items():
    if v: print("both rounds",b,"n",len(v),"p50",pct(v,.5),"p90",pct(v,.9),"p95",pct(v,.95),"max",max(v),">2s",sum(x>2000 for x in v))
