#!/usr/bin/env python3
# BrowserRows' seed-phase script for CI run 50040966273, kept as written: the reference e2e/tools/lane-cost.ts --requests ports (seed phase, seed calls, duplicate seed groups).
"""Per spec: the time each row spends before its first navigation (after Before Hooks), which is
where the API seeding runs, the share of rows whose seed (the server routes its own Node process
called, with counts) and first navigation match another row's in the same spec and project, and
the uncovered gaps (time inside the row that no Playwright step covers) of 5 s or more.

Usage: setup.py BLOBS_DIR ART_DIR SPEC [SPEC ...]
"""
import collections
import glob
import json
import os
import re
import sys

from prof import ID, server_log, walk_entries

blobs, art = sys.argv[1:3]
specs = set(sys.argv[3:])
agg = collections.defaultdict(lambda: dict(rows=0, dur=0, pre=0, gaps=0, gapn=0, keys=collections.Counter()))
LOGNODE = {}
for rp in sorted(glob.glob(os.path.join(blobs, "*", "report.jsonl"))):
    target = rp.split("/")[-2]
    tests, steps, begins, ends = {}, {}, {}, []
    for line in open(rp):
        ev = json.loads(line)
        m, p = ev["method"], ev.get("params", {})
        if m == "onProject":
            for s in p["project"]["suites"]:
                walk_entries([s], [], tests, p["project"]["name"])
        elif m == "onTestBegin":
            r = p["result"]
            begins[r["id"]] = (r["startTime"], r.get("parallelIndex"))
        elif m == "onStepBegin":
            s = p["step"]
            steps[s["id"]] = dict(res=p["resultId"], parent=s.get("parentStepId"), start=s["startTime"], title=s["title"],
                                  sub=s.get("subtitle") or "", dur=0)
        elif m == "onStepEnd":
            s = p["step"]
            if s["id"] in steps:
                steps[s["id"]]["dur"] = s.get("duration", 0) or 0
        elif m == "onTestEnd":
            ends.append((p["test"]["testId"], p["result"]["id"], p["result"]["duration"]))
    by = collections.defaultdict(list)
    for s in steps.values():
        by[s["res"]].append(s)
    logs = {}
    for tid, rid, dur in ends:
        t = tests.get(tid)
        if not t or t["file"] not in specs or dur < 500:
            continue
        start, worker = begins[rid]
        ss = sorted(by[rid], key=lambda s: s["start"])
        hooks_end = max((s["start"] + s["dur"] for s in ss if s["parent"] is None and s["title"] == "Before Hooks"), default=start)
        nav = next((s for s in ss if s["title"] in ("Navigate", "Reload") and s["start"] >= hooks_end), None)
        pre = (nav["start"] - hooks_end) if nav else 0
        last, gaps = start, []
        for s in ss:
            if s["start"] > last:
                gaps.append(s["start"] - last)
            last = max(last, s["start"] + s["dur"])
        if start + dur > last:
            gaps.append(start + dur - last)
        if worker not in logs:
            logs[worker] = server_log(art, target, worker)
        seed = collections.Counter()
        for when, route, code, el, dbm, node in logs[worker]:
            if node and start <= when <= (nav["start"] if nav else start + dur):
                seed[route] += 1
        key = (t["project"], tuple(sorted(seed.items())), ID.sub(":id", nav["sub"]) if nav else "")
        a = agg[t["file"]]
        a["rows"] += 1
        a["dur"] += dur
        a["pre"] += pre
        big = [g for g in gaps if g >= 5000]
        a["gaps"] += sum(big)
        a["gapn"] += len(big)
        a["keys"][key] += 1
print("spec\trows\trow_s\tpre_nav_s\tpre_nav%\tgaps>=5s_s\tgaps>=5s_n\trows_sharing_seed+first_nav\tlargest_group")
for f, a in sorted(agg.items(), key=lambda kv: -kv[1]["dur"]):
    shared = sum(n for n in a["keys"].values() if n > 1)
    top = a["keys"].most_common(1)[0]
    print(f"{f}\t{a['rows']}\t{a['dur']/1000:.0f}\t{a['pre']/1000:.0f}\t{100*a['pre']/max(a['dur'],1):.0f}\t{a['gaps']/1000:.0f}\t{a['gapn']}\t{shared}\t{top[1]} x {top[0][0]} {sum(c for _, c in top[0][1])} seed calls, {top[0][2][:60]}")
