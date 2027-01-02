import json,os,re
d=os.environ["TMPDIR"]+"/disp/edit/packages/envoy/internal/dispatch/doctext/testdata/display/"
rows=json.load(open(d+"places.json")); go=json.load(open("go3.json")); n=bad=0
for r,g in zip(rows,go):
    if "code" not in r["places"] or "drawn" not in g: continue
    m=r["markdown"]
    for w,(p,k) in (r.get("repeat") or {}).items(): m=m.replace(w,p*k)
    b=m.encode(); n+=1
    ours={i for x in r["places"]["code"] for i in range(x["start"],x["end"])}
    drawn={i for x in g["drawn"] for i in range(x["start"],x["end"]) if b[i:i+1].strip()}
    missing=sorted(drawn-ours)
    extra=sorted(i for i in ours-drawn if re.match(rb"[A-Za-z0-9]",b[i:i+1]))
    x=bytes(b[i] for i in extra)[:60]
    if missing or len(x)>12: bad+=1; print(r["name"][:80],r["mode"],"| drawn and not ours:",bytes(b[i] for i in missing)[:50],"| ours and not drawn:",x)
print(n,"rows,",bad,"to look at")
for r,g in zip(rows,go):
    if "balancing would draw code is the run" in r["name"] or "display read does: lone carriage ret" in r["name"]: print(r["name"][-60:],"ed",r["places"].get("code"),"go tree",g.get("drawn"),"scanner",g.get("code"))
