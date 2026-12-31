import glob,json,sys
for run in sys.argv[1:]:
    for f in glob.glob(f"/legion/scratch/tmp/tester/cfinal/run-{run}/**/slow-start-hook.jsonl",recursive=True):
        for l in open(f):
            r=json.loads(l); print("==",run,r["name"],{k:r.get(k) for k in("source","namedAfterMs","hookEndedAfterMs","missing","refusals")}); print("   before",r["before"][:8],"session",r["session"][:8],"events",[(e["hook_event_name"],e.get("source"),e.get("reason"),e["session_id"][:8]) for e in r["events"]])
            print("   sockets",[(s["afterMs"],[x[3:8] for x in s["listens"]]) for s in r["sockets"]])
            if r.get("load"): print("   load % of a core",[(x["afterMs"],round(x["first"]*100,1),None if x["second"] is None else round(x["second"]*100,1)) for x in r["load"]])
            for m in r["messages"]: print("     ",m["which"].ljust(22),"sent",m["sentAfterMs"],"screen",m.get("onScreenAfterMs") if "onScreen" not in m else [(x["afterMs"],x["stands"]) for x in m["onScreen"]],"read",m["readAfterMs"],"rows",m["rows"],(m["most"]["itself"],m["most"]["quotes"]),m["isDone"])
