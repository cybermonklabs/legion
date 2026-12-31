import glob, json, sys
for run in sys.argv[1:]:
    for f in sorted(glob.glob(f"/legion/scratch/tmp/tester/cfinal/run-{run}/**/plugins-reloaded.jsonl", recursive=True)):
        for line in open(f):
            r = json.loads(line)
            s = lambda each: [(x["pid"], [l[-10:] for l in x["listens"]]) for x in each]
            print("==", run, r["which"], "server the same:", r["isServerTheSame"], "| plugin after", r["after"]["plugin"])
            print("   first", s(r["first"]), "before", s(r["before"]["servers"]), "after", s(r["after"]["servers"]), "changes", len(r["servers"]))
            print("   events", [(e["hook_event_name"], e.get("source")) for e in r["events"]], "refusals", [x[:120] for x in r["refusals"]])
            for x in r["screen"]: print("   screen:", x[:170])
            for x in r["log"][:22]: print("   log:", x[:210])
            c = r.get("calls") or {}
            print("   calls", c.get("count"))
            for x in (c.get("first") or [])[:14] + ["..."] + (c.get("last") or [])[-8:]: print("     ", x[11:170])
            for n, m in r["messages"].items(): print("   ", n, m["readAfterMs"], "rows", m["rows"], m["most"], m["isDone"])
