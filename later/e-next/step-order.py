import json,sys,glob
run,part=sys.argv[1:3]; want=sys.argv[3:]
for f in glob.glob(f"/legion/scratch/tmp/tester/cfinal/run-{run}/**/{part}/before-the-step.jsonl",recursive=True):
    for l in open(f):
        r=json.loads(l)
        if r["name"] not in want: continue
        t=r["told"]; ids={}
        def short(u):
            if not u: return "-"
            return ids.setdefault(u,"#%d"%(len(ids)+1))
        t0=min(x.get("when",x["at"]) for x in t)
        print("\n==",part,r["name"],"carried",r.get("isCarried"))
        for x in sorted(t,key=lambda x:x.get("when",x["at"])):
            s=json.dumps({k:v for k,v in x.items() if k not in("at","when","order","kind","turnId","uuid","rows")})
            for a in ("-ahead","-busy","-prompt"):
                pass
            import re
            who=",".join(dict.fromkeys(("THE-CARD" if not m else m) for m in re.findall(r"from-(?:agent|person)(-ahead|-busy|-prompt)?-[0-9a-f]{8}",s)))
            extra={k:x[k] for k in("place","door","isRefused","isArray","after","event","reason","index","drop","error","deny") if k in x and x[k] is not None}
            if "answer" in x: extra["drop"]=x["answer"].get("drop")
            print(f'{x.get("when",x["at"])-t0:6} {x["kind"]:22} turn={short(x.get("turnId"))} row={short(x.get("uuid"))} {who} {extra}')
            for y in x.get("rows",[]): print("         ",y.get("door"),short(y.get("uuid")),y.get("isList"),y.get("below"),y.get("text","")[:60].replace("\n"," "))
