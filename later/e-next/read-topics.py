import glob, json, re, sys
for run in sys.argv[1:]:
    root = f"/legion/scratch/tmp/tester/cfinal/run-{run}/"
    for f in sorted(glob.glob(root + "**/topics-asked-by-name.jsonl", recursive=True)):
        s = {}
        for l in open(f): s.update(json.loads(l))
        print("==", run, f[len(root):].split("/")[0], "ended after ms", s.get("endedAfterMs"))
        for key in [k for k in s if k.startswith("posts-")]:
            lost = [p["plan"] + " " + p["kind"] for p in s[key] if p["isExpected"] is True and p["rows"] == 0]
            late = [p["plan"] + " " + p["kind"] for p in s[key] if p["isExpected"] is False and p["rows"] > 0]
            twice = [p["plan"] + " " + p["kind"] for p in s[key] if p["rows"] > 1]
            print("  ", key, len(s[key]), "posts | came as expected", sum(1 for p in s[key] if p["isExpected"] is not None and (p["rows"] > 0) == p["isExpected"]), "| lost", lost, "| late", late, "| more than one row", twice)
        for key in [k for k in s if k.startswith("page-")]:
            print("  ", key, "listed:", [p for p, row in s[key].items() if row is not None])
    for f in sorted(glob.glob(root + "**/asked-while-a-person-ends.jsonl", recursive=True)):
        orders = {}
        for l in open(f):
            r = json.loads(l); orders.setdefault(r["order"], {}).update(r)
        for order, s in orders.items():
            short = lambda ts: None if ts is None else [t.split("issue.")[-1] for t in ts if "issue." in t]
            print("==", run, f[len(root):].split("/")[0], order, {k: s.get(k) for k in ("isDecided", "endedAfterMs", "rows", "rowsAfterARestart")}, "held", short(s.get("followsWhileHeld")), "after", short(s.get("follows")), "restart", short(s.get("followsAfterARestart")))
            print("     registrations", [(c.get("held"), [t.split("issue.")[-1] for t in c["topics"] if "issue." in t]) for c in s.get("registrations", [])][-3:])
