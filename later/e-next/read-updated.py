import glob, json, sys
for run in sys.argv[1:]:
    for f in sorted(glob.glob(f"/legion/scratch/tmp/tester/cfinal/run-{run}/**/plugin-updated.jsonl", recursive=True)):
        for line in open(f):
            r = json.loads(line)
            s = lambda each: [(x["pid"], "/".join(str(x["script"]).split("/")[-4:-2]), [l[-9:] for l in x["listens"]]) for x in each]
            print("\n==", run, r["which"])
            print("   older build:", r["hasAnOlderBuild"], "| server the same:", r["isServerTheSame"], "| newer server:", r["runsTheNewer"], "| plugin loads anew:", r["loadsAnew"], "| updated before:", r["wasUpdatedBefore"], "after ms", r["updatedAfterMs"])
            for c in r["commands"]: print("   $", " ".join(c["words"]), "->", c["exitCode"], c["said"].replace("\n", " ")[:170])
            print("   before", s(r["before"]["servers"]), "after", s(r["after"]["servers"]))
            for c in r["servers"]: print("   at", c["afterMs"], s(c["now"]))
            print("   reloads", r["reloads"], "events", [(e["hook_event_name"], e.get("source")) for e in r["events"]], "refusals", [x[:130] for x in r["refusals"]])
            for x in r["notice"]: print("   screen after the update:", x[:170])
            for x in r["log"][:12]: print("   log:", x[11:230])
            print("   npm asked", [x.split("/")[-1] for x in r["asked"]][-6:])
            c = r["calls"]; print("   calls", c["count"])
            for x in c["first"][:10] + ["..."] + c["last"][-6:]: print("     ", x[11:170])
            for n, m in r["messages"].items(): print("   ", n, "| read after", m["readAfterMs"], "| rows", m["rows"], m["most"], "| settled", m["isDone"])
