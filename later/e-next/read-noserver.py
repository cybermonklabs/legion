import json,sys,glob
F="/legion/scratch/tmp/tester/cfinal/run-"
for run in sys.argv[1:]:
    for f in sorted(glob.glob(F+run+"/**/server-away-after-a-clear.jsonl",recursive=True)):
        last={}
        for l in open(f):
            e=json.loads(l); last[(e["moved"],e["awayMs"])]=e
        for (m,a),e in last.items():
            print("==",run,m,"away",a)
            for k in ("serverCameAfterTheSwitchMs","cameByItself","isOneServer","states","notSent","serverHasItAfterMs","partsMetAfterMs","takesMailAfterMs","cameAfterMs"): print("  ",k,json.dumps(e.get(k)))
            print("   switches",[(s["event"],s["why"],s["session"][:8]) for s in e["switches"]])
            for w in ("inTheSession","afterARestart"):
                for n,v in (e.get(w) or {}).items(): print("  ",w,n,"read",v["isRead"],"most",list(v["most"].values()),"completions",v.get("completions"),"told",v["told"],"withdrawn",v["isWithdrawn"])
