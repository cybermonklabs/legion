import glob, json, sys
for run in sys.argv[1:]:
    for f in sorted(glob.glob(f"/legion/scratch/tmp/tester/cfinal/run-{run}/**/terminals-that-exchange-sessions.jsonl", recursive=True)):
        for line in open(f):
            r = json.loads(line); print("==", run, sorted(r))
            print("   sockets", [(x["afterMs"], {k: [s[-8:-5] for s in v] for k, v in x["listens"].items()}) for x in r["sockets"]])
            print("   plugins", [(x["afterMs"], "".join("Y" if v else "-" for v in x["hasPlugin"].values())) for x in r["plugins"]])
            for k in ("shareBefore", "shareAfter", "shares", "refusals"): print("  ", k, (json.dumps(r.get(k))[:300] if k != "shares" else [(x["afterMs"], round(100*x["first"],1), round(100*x["second"],1)) for x in r[k]]))
            for m in (r["messages"] if isinstance(r["messages"], list) else [dict(name=n, **m) for n, m in r["messages"].items()]): print("    ", json.dumps(m)[:330])
