import glob, json, sys
for run in sys.argv[1:]:
    for f in sorted(glob.glob(f"/legion/scratch/tmp/tester/cfinal/run-{run}/**/closed-in-a-delivery.jsonl", recursive=True)):
        for line in open(f):
            r = json.loads(line)
            t = lambda c: {k: c[k] for k in ("tookMs", "stopsAfterMs", "endsAfterMs", "isRegistered")}
            print("==", run, r["kind"], r["mode"], "underWay", r["wasUnderWay"])
            print("   idle", t(r["idle"])); print("   busy", t(r["busy"]))
            print("   recorded", r["recorded"], "shown after the start", r["shownAfterTheStart"])
            print("   at the close", json.dumps(r["atTheClose"])[:330]); print("   in the end  ", json.dumps(r["message"])[:420])
