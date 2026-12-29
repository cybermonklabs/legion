#!/usr/bin/env python3
"""Per-spec and per-row time split from Playwright blob reports, with the Dispatch server's own
request log laid over each row.

Usage: prof.py OUT_PREFIX BLOBS_DIR ART_DIR
  BLOBS_DIR/<target>/report.jsonl            unzipped blob report of each target
  ART_DIR/*/ordinary/testlogs/packages/dispatch/<target>/test.outputs/dispatch-e2e-record/
      workers/worker-<parallelIndex>/dispatch.log   that worker's server log

Writes OUT_PREFIX.rows.tsv (one line per row attempt) and prints a per-spec table.

Client side: a row's time splits into hooks (Before/After Hooks) and its body. Inside the body
each outermost Playwright action or expect step goes in one class by its title; a test.step is
opened and its children counted instead. Body time no counted step covers is "other": work in
the test's own Node process (node-side sleeps and polls, HTTP calls made with fetch, file I/O).
Steps a row runs at the same time (Promise.all) are each counted, so classes can sum past 100%.

Server side: each "dispatch: request" line of the row's worker whose time falls inside the row's
window is the row's. srv_s sums elapsed_ms of plain HTTP requests (WebSocket upgrades, status
101, are left out: their elapsed is the socket's life); db_s sums their db_ms. Both overlap
the client's waits; they say how much of the row the server and Postgres could account for.
"""
import collections
import datetime
import glob
import json
import os
import re
import sys

CLASSES = [
    ("navigate", re.compile(r"^(Navigate|Reload|Go back|Go forward|Wait for navigation|Wait for load state|Wait for URL)")),
    ("context", re.compile(r"^(Create page|Create context|Close context|Close page|Set viewport size)")),
    ("response", re.compile(r"^Wait for (event|function|request|response)")),
    ("sleep", re.compile(r"^Wait for timeout")),
    ("api", re.compile(r"^(GET|POST|PUT|PATCH|DELETE|HEAD|Fetch|Dispose)\b")),
    ("evaluate", re.compile(r"^(Evaluate|Install clock|Fast forward|Run clock|Pause at|Set fixed time|Set system time|Add init script|Expose|Route|Unroute)")),
    ("click", re.compile(r"^(Click|Double click|Tap|Hover|Check|Uncheck|Drag)")),
    ("type", re.compile(r"^(Fill|Type|Press|Clear|Select|Set input files|Focus|Blur|Dispatch event|Keyboard|Insert text|Mouse)")),
    ("query", re.compile(r"^(Query|Get|Count|Is |Text content|Inner|Bounding box|Wait for selector|Locator|Scroll|Screenshot|Aria snapshot|All)")),
]
KEYS = ["navigate", "context", "expect", "click", "type", "evaluate", "response", "api", "query", "sleep", "other"]
ID = re.compile(r"[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}|\b[A-Z]{2,6}-\d+\b|\b\d+\b")
LOG = re.compile(r'^time=(\S+) level=\S+ msg="dispatch: request" method=(\S+) route=(\S+) .*? status=(\d+) elapsed_ms=(\d+)(?: bytes=\d+)?(?: db_ms=(\d+))?')


def classify(title, cat):
    if cat == "expect":
        return "expect"
    for name, rx in CLASSES:
        if rx.search(title):
            return name
    return "other"


def walk_entries(entries, path, out, project):
    for e in entries:
        if e.get("type") in ("describe", "file") or "entries" in e:
            walk_entries(e.get("entries", []), path + [e["title"]], out, project)
        else:
            out[e["testId"]] = dict(project=project, file=e["location"]["file"],
                                    line=e["location"]["line"], title=" > ".join(path[1:] + [e["title"]]))


def request_of(line):
    if line.startswith("{"):
        try:
            r = json.loads(line)
        except ValueError:
            return None
        if r.get("message") != "dispatch: request" or not {"time", "route", "status", "elapsed_ms"} <= r.keys():
            return None
        return r["time"], r["route"], r["status"], r["elapsed_ms"], r.get("db_ms", 0), r.get("user_agent") == "node"
    m = LOG.match(line)
    if not m:
        return None
    return m.group(1), m.group(3), int(m.group(4)), int(m.group(5)), int(m.group(6) or 0), "user_agent=node " in line


def server_log(art, target, worker):
    paths = glob.glob(os.path.join(art, "*", "ordinary", "testlogs", "packages", "dispatch", target,
                                   "test.outputs", "dispatch-e2e-record", "workers", f"worker-{worker}", "dispatch.log"))
    out = []
    for path in paths:
        for line in open(path, errors="replace"):
            request = request_of(line)
            if request is None:
                continue
            t = datetime.datetime.fromisoformat(request[0].replace("Z", "+00:00")).timestamp() * 1000
            out.append((t, *request[1:]))
    out.sort()
    return out


def main():
    prefix, blobs, art = sys.argv[1:4]
    rows = []
    unmatched = collections.Counter()
    for rp in sorted(glob.glob(os.path.join(blobs, "*", "report.jsonl"))):
        target = rp.split("/")[-2]
        tests, steps, begins, results = {}, {}, {}, []
        children = collections.defaultdict(list)
        for line in open(rp):
            ev = json.loads(line)
            m, p = ev["method"], ev.get("params", {})
            if m == "onProject":
                proj = p["project"]
                for s in proj["suites"]:
                    walk_entries([s], [], tests, proj["name"])
            elif m == "onTestBegin":
                r = p["result"]
                begins[r["id"]] = (r["startTime"], r.get("parallelIndex", r.get("workerIndex")), r.get("retry", 0))
            elif m == "onStepBegin":
                s = p["step"]
                steps[s["id"]] = dict(res=p["resultId"], parent=s.get("parentStepId"), title=s["title"],
                                      sub=s.get("subtitle") or (s.get("params") or {}).get("url") or "",
                                      cat=s.get("category"), dur=0)
            elif m == "onStepEnd":
                s = p["step"]
                if s["id"] in steps:
                    steps[s["id"]]["dur"] = s.get("duration", 0) or 0
            elif m == "onTestEnd":
                results.append((p["test"]["testId"], p["result"]["id"], p["result"]["duration"], p["result"]["status"]))
        for sid, s in steps.items():
            children[(s["res"], s["parent"])].append(s)
        logs = {}

        def count(rid, parent, acc, nav):
            for s in children.get((rid, parent), []):
                if s["cat"] in ("test.step", "hook", "fixture") or s["title"] in ("Before Hooks", "After Hooks"):
                    count(rid, s_id(s), acc, nav)
                    continue
                c = classify(s["title"], s["cat"])
                acc[c] += s["dur"]
                if c == "navigate":
                    nav.append(ID.sub(":id", s["sub"])[:80])

        ids = {id(s): sid for sid, s in steps.items()}

        def s_id(s):
            return ids[id(s)]

        for tid, rid, dur, status in results:
            t = tests.get(tid, dict(project="?", file="?", line=0, title=tid))
            start, worker, retry = begins.get(rid, (0, None, 0))
            top = children.get((rid, None), [])
            hooks = sum(s["dur"] for s in top if s["title"] in ("Before Hooks", "After Hooks"))
            acc, nav = collections.Counter(), []
            for s in top:
                if s["title"] in ("Before Hooks", "After Hooks"):
                    sub_acc = collections.Counter()
                    count(rid, s_id(s), sub_acc, nav)
                    continue
                if s["cat"] == "test.step":
                    count(rid, s_id(s), acc, nav)
                else:
                    c = classify(s["title"], s["cat"])
                    acc[c] += s["dur"]
                    if c == "navigate":
                        nav.append(ID.sub(":id", s["sub"])[:80])
            acc["other"] += max(0, dur - hooks - sum(acc.values()))
            srv = db = reqs = seed = seedn = 0
            if worker is not None:
                if worker not in logs:
                    logs[worker] = server_log(art, target, worker)
                for (when, route, code, el, dbm, node) in logs[worker]:
                    if start <= when <= start + dur and code != 101:
                        srv += el
                        db += dbm
                        reqs += 1
                        if node:
                            seed += el
                            seedn += 1
                if not logs[worker]:
                    unmatched[target] += 1
            rows.append(dict(target=target, project=t["project"], file=t["file"], line=t["line"], title=t["title"],
                             status=status, retry=retry, dur=dur, hooks=hooks, acc=acc, nav=nav, srv=srv, db=db, reqs=reqs, seed=seed, seedn=seedn))

    with open(prefix + ".rows.tsv", "w") as f:
        f.write("\t".join(["target", "project", "file", "line", "status", "retry", "dur_s", "hooks_s"] + [k + "_s" for k in KEYS]
                          + ["srv_s", "db_s", "reqs", "seed_srv_s", "seed_reqs", "navs", "nav_urls", "title"]) + "\n")
        for r in rows:
            f.write("\t".join([r["target"], r["project"], r["file"], str(r["line"]), r["status"], str(r["retry"]),
                               f"{r['dur']/1000:.1f}", f"{r['hooks']/1000:.1f}"]
                              + [f"{r['acc'][k]/1000:.1f}" for k in KEYS]
                              + [f"{r['srv']/1000:.1f}", f"{r['db']/1000:.1f}", str(r["reqs"]), f"{r['seed']/1000:.1f}", str(r["seedn"]), str(len(r["nav"])),
                                 " ".join(r["nav"])[:400], r["title"]]) + "\n")

    by = collections.defaultdict(lambda: dict(n=0, run=0, dur=0, hooks=0, acc=collections.Counter(), navs=0, srv=0, db=0, seed=0, seedn=0,
                                              proj=collections.Counter()))
    for r in rows:
        b = by[r["file"]]
        b["n"] += 1
        b["run"] += r["status"] != "skipped"
        b["dur"] += r["dur"]
        b["hooks"] += r["hooks"]
        b["acc"].update(r["acc"])
        b["navs"] += len(r["nav"])
        b["srv"] += r["srv"]
        b["db"] += r["db"]
        b["seed"] += r["seed"]
        b["seedn"] += r["seedn"]
        b["proj"][r["project"]] += r["dur"]
    total = sum(r["dur"] for r in rows)
    print(f"rows {len(rows)}, row-seconds {total/1000:.0f}; targets with no server log: {dict(unmatched)}")
    print("spec\trows\tran\trow-s\thooks%\t" + "\t".join(k + "%" for k in KEYS) + "\tsrv%\tdb%\tseed_srv%\tseed_reqs\tnavs\tprojects")
    for fn, b in sorted(by.items(), key=lambda kv: -kv[1]["dur"])[:30]:
        d = b["dur"] or 1
        parts = [100 * b["acc"][k] / d for k in KEYS]
        projs = ",".join(f"{p}:{v/1000:.0f}" for p, v in b["proj"].most_common())
        print(f"{fn}\t{b['n']}\t{b['run']}\t{b['dur']/1000:.0f}\t{100*b['hooks']/d:.0f}\t" + "\t".join(f"{x:.0f}" for x in parts)
              + f"\t{100*b['srv']/d:.0f}\t{100*b['db']/d:.0f}\t{100*b['seed']/d:.0f}\t{b['seedn']}\t{b['navs']}\t{projs}")


if __name__ == "__main__":
    main()
