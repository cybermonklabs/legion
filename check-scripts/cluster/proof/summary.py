import json,sys,re,statistics as st,collections
def sort_of(x):
    path,_,q=x.partition("?")
    if path=="/api/v2/issues":
        if "ancestor=" in q: return "below a parent"
        if "key=" in q: return "named rows"
        if "limit=0" in q: return "count of done issues"
        if "page_token=" in q or "open=true" in q: return "whole list"
        return "other issue list"
    if path=="/api/v1/issues": return "whole list"
    return re.sub(r"[A-Z]+-\d+","{key}",path)
for f in sys.argv[1:]:
    if '*' in f: continue
    d=json.load(open(f))["stream"]; m=sorted(d["marks"],key=lambda x:x["at"]); end=max(x["at"] for x in m)
    good=[x["ms"] for x in m if x["ms"]>=0]
    def part(a,b): return [x["ms"] for x in m if a<=x["at"]<b and x["ms"]>=0]
    print(f"{f}: n {len(m)} missed {len(m)-len(good)} median {st.median(good):.0f} p90 {sorted(good)[int(len(good)*.9)]} max {max(good)}")
    print("  median per 30 s:",[round(st.median(part(t,t+30000))) for t in range(0,int(end),30000) if part(t,t+30000)], "max per 30 s:",[max(part(t,t+30000)) for t in range(0,int(end),30000) if part(t,t+30000)])
    r=[(int(x.split(" ",1)[0]),x.split(" ",1)[1]) for x in d["requests"]]
    c=collections.Counter(sort_of(u) for _,u in r); print("  starts",len(r),dict(c.most_common()))
    print("  starts per 30 s:",[sum(1 for t,_ in r if a<=t<a+30000) for a in range(0,int(end)+1,30000)], "errors",len(d["errors"]))
