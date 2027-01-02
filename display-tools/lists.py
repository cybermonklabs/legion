import json,os,collections,sys
d=os.environ["TMPDIR"]+"/disp/edit/packages/envoy/internal/dispatch/doctext/testdata/display/"
rows=json.load(open(d+"places.json")); go=json.load(open(sys.argv[1]))
c=collections.Counter(); shown=collections.Counter(); most=int(sys.argv[2]) if len(sys.argv)>2 else 6
only=sys.argv[3] if len(sys.argv)>3 else None
def cover(b,rs): return [i for r in rs for i in range(r["start"],r["end"]) if b[i:i+1].strip()]
for r,g in zip(rows,go):
    assert r["name"]==g["name"]
    m=r["markdown"]
    for w,(p,n) in (r.get("repeat") or {}).items(): m=m.replace(w,p*n)
    b=m.encode(); bom=3 if b.startswith(b"\xef\xbb\xbf") else 0
    P=r["places"]
    for k in P:
        if k in ("links","marks","addresses"): c[(k,"no Go list")]+=1; continue
        if k not in g: c[(k,"not asked")]+=1; continue
        e,w=P[k],g[k]
        if k=="comments": w=[{**x,"start":x["start"]+bom,"end":x["end"]+bom} for x in w]; same=e==w
        elif k=="prose": same=sorted(cover(b,e))==sorted(cover(b,w))
        elif k=="blocks":
            ws=[x["start"] for x in w]; same=len(ws)==len(e) and all(x==y or (i==0) for i,(x,y) in enumerate(zip(e,ws)))
        elif k=="code":
            t=lambda x:{**x,"end":x["end"]-(1 if x["block"] and b[x["end"]-1:x["end"]]==b"\n" else 0)}
            same=[t(x) for x in e]==[t(x) for x in w]
        else: same=e==w
        c[(k,"same" if same else "DIFFERENT")]+=1
        if not same and shown[k]<most and (only in (None,k)):
            shown[k]+=1; print(f"{k} | {r['name'][:90]} | {r['mode']} | {json.dumps(m)[:260]}\n   ed {json.dumps(e)[:330]}\n   go {json.dumps(w)[:330]}")
for k,n in sorted(c.items()): print(*k,n)
