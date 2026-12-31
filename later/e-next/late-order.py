import json,sys,glob
run,rnd=sys.argv[1],int(sys.argv[2])
for f in glob.glob(f"/legion/scratch/tmp/tester/cfinal/run-{run}/**/late-quote.jsonl",recursive=True):
    r=[json.loads(l) for l in open(f)][rnd]; t=r["told"]
    when=lambda x:x.get("when") or x.get("at")
    t=sorted(t,key=when); z=when(t[0])
    print("==",run,"round",rnd)
    for x in t:
        if x["kind"]=="turn-end-rows": print(f"{when(x)-z:7d} turn-end-rows",len(x["rows"])); continue
        s={k:v for k,v in x.items() if k not in("at","when","order","kind","turnId","uuid")}
        print(f"{when(x)-z:7d} {x['kind']:22}",json.dumps(s)[:230])
