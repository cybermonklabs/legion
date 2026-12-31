import glob,json,sys
for run in sys.argv[1:]:
    for f in glob.glob(f"/legion/scratch/tmp/tester/cfinal/run-{run}/**/asleep-after-a-clear.jsonl",recursive=True):
        for l in open(f):
            r=json.loads(l); print("==",run,{k:r.get(k) for k in("sessions","wasStill","asleepForMs","namedAtTheStop","missing","refusals")})
            print("   messages",{k:(v["readAfterMs"],v["rows"],v["most"]["itself"],v["isDone"]) for k,v in r["messages"].items()})
            for w in("before","atTheStop","after"): print("   ",w,[(s["listens"],s["sessionId"][:8]) for s in r["sockets"][w]])
