import glob, json, sys
for run in sys.argv[1:]:
    for f in sorted(glob.glob(f"/legion/scratch/tmp/tester/cfinal/run-{run}/**/two-terminals-after-a-lost-server.jsonl", recursive=True)):
        for line in open(f):
            r = json.loads(line)
            o = r.get("openedAgain")
            if o is None:
                continue
            s = o["sockets"]
            old = s.get("left", r["socket"])
            print("==", run, r["winner"], "stood at the old socket before:", old in s["before"], "| first gave it up:", old not in s["first"], "| third has it:", old in s["third"], "| sockets", {k: [x[-10:-5] for x in v] for k, v in s.items() if isinstance(v, list)})
            for name, m in o["messages"].items():
                print("     opened again", name, json.dumps(m))
            for name, m in r["messages"].items():
                print("     after the /clear", name, json.dumps({k: m[k] for k in ("rows", "screens", "readAfterMs", "isDone")}))
