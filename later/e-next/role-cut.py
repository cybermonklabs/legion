import json,sys,glob,os
for d in sorted(glob.glob(sys.argv[1]+"/**/role-claim-cut.jsonl",recursive=True)):
    d=os.path.dirname(d); print("==",d.split("/")[-1])
    ev=[json.loads(l) for l in open(d+"/final-events.log") if l.startswith("{")]
    g=[json.loads(l) for l in open(d+"/listener-gate.jsonl")]
    claim=[x["at"] for x in g if x["path"]=="/v1/roles/set" and x.get("role") and x.get("status")==200]
    t0=claim[0] if claim else 0
    rows=[(x["at"],"  listener "+x["method"]+" "+x["path"][:26]+" "+str(x.get("status"))+(" HELD" if x.get("held") or x.get("answerHeld") else "")) for x in g]
    pids={}
    for x in ev:
        p=pids.setdefault(x.get("pid"),len(pids)+1)
        extra={k:v for k,v in x.items() if k not in("at","operation","pid","binding","identity")}
        i=x.get("identity") or {}
        rows.append((x["at"],f"p{p} {x['operation']} {json.dumps(extra)[:150]} {str(i.get('dedupeKey'))[:44] if i else ''}"))
    for at,s in sorted(rows):
        if -400<=at-t0<=int(sys.argv[2]): print(f"{at-t0:7d} {s}")
