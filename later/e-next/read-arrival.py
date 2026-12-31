import json,sys,os,glob
F="/legion/scratch/tmp/tester/cfinal/run-"
for run in sys.argv[1:]:
    for ev in glob.glob(F+run+"/**/server-away-after-a-clear.jsonl",recursive=True):
        root=ev
        rel=None
        while root!="/" and rel is None:
            root=os.path.dirname(root)
            c=glob.glob(root+"/**/relay.jsonl",recursive=True)
            if c: rel=c[0]
        rows=[json.loads(l) for l in open(rel) if '"http-get"' not in l]
        first={}
        for l in open(ev):
            e=json.loads(l); first.setdefault((e["moved"],e["awayMs"]),e)
        for (moved,away),e in first.items():
            w=e["words"]["meanwhile"]
            ds=[r for r in rows if r.get("kind")=="delivery" and w in json.dumps(r.get("data",""))]
            sent=[r["at"] for r in rows if r.get("kind")=="http" and w in json.dumps(r.get("request",""))+json.dumps(r.get("body",""))]
            t0=sent[0] if sent else None
            print("==",run,moved,away,"cameAfterMs",e["cameAfterMs"]," post at",t0)
            for d in ds:
                rep=[(r["at"]-t0,str(r["data"])[:40]) for r in rows if r.get("kind")=="reply" and r["subject"]==d["reply"]]
                print("   delivery +",d["at"]-t0 if t0 else d["at"],"to",d["session"][:8],"replies",rep)
            hb=[(r["at"]-t0,r["path"][:60],[ (r.get("request") or {}).get("capabilities")]) for r in rows if t0 and r.get("kind")=="http" and "regist" in r.get("path","") and 0<r["at"]-t0<30000]
            print("   registrations",hb[:6])
