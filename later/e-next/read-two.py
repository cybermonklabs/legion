import glob,json,sys
for run in sys.argv[1:]:
    for f in glob.glob(f"/legion/scratch/tmp/tester/cfinal/run-{run}/**/two-terminals-after-a-lost-server.jsonl",recursive=True):
        for l in open(f):
            r=json.loads(l); print("==",run,r["winner"],{k:r.get(k) for k in("hasWon","firstPlugin","holders","pluginAtTheEnd","stoppedForMs","tries","personTakenAfterMs","missing","refusals","namedAfterMs","standsAtTheOldSocket")})
            for s in r["stages"]: print("  ",s["name"],s["afterMs"],*[(n,[(x["pid"],[y[3:8] for y in x["listens"]],[y[3:8] for y in x["connected"]]) for x in s[n]]) for n in("first","second")])
            for n,m in r["messages"].items(): print("    ",n.ljust(13),m)
