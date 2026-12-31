import json,sys,os,glob
F="/legion/scratch/tmp/tester/cfinal/run-"
for run in sys.argv[1:]:
    for ev in glob.glob(F+run+"/**/server-away-after-a-clear.jsonl",recursive=True):
        base=os.path.dirname(ev)
        seen={}
        for l in open(ev):
            e=json.loads(l); seen[(e["moved"],e["awayMs"])]=e
        dirs=[d for d in glob.glob(base+"/*-away-for-*-seconds")]
        for (moved,away),e in seen.items():
            print("==",run,moved,away,"next",e["sessions"]["next"][:8])
            words=e["words"]
            for d in dirs:
                for r in sorted(glob.glob(d+"/**/*records.jsonl",recursive=True)):
                    rows=[json.loads(x) for x in open(r) if x.strip()]
                    text=open(r).read()
                    kinds={}
                    ids={}
                    for row in rows:
                        p=((row.get("payload") or {}).get("identity") or {}).get("person") or {}
                        if row.get("kind")=="completion" and p.get("id"):
                            ids.setdefault(p["id"],[]).append((row.get("recordedAt") or row.get("at"),(row["payload"].get("outcome") or {}).get("kind")))
                    hit={n:(w in text) for n,w in words.items()}
                    if os.path.basename(d).startswith(moved+"-away-for-"+str(int(round(away/1000-1.3)))): print("  ",r[len(d)+1:],"rows",len(rows),"person completions",len(ids),[v for v in ids.values()][:4],hit if any(hit.values()) else "")
