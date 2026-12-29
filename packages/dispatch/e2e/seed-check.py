import json, os, re, sys
import xml.etree.ElementTree as ET

ROWS = ["stub/status-marks", "stub-phone/status-marks", "stub/unknown-directive"]
STATE = re.compile(r"^PUT //stub/api/v1/me/issues/([A-Z]+-\d+)/state(?: |$)")
REQUEST = re.compile(r"^\s*((?:GET|PUT|POST|PATCH|DELETE) //?\S*.*)$")
bad = []


def refuse(text):
    bad.append(text)
    print("REFUSED:", text)


def files(root, row, ext):
    folder = os.path.join(root, row)
    return sorted(os.path.join(folder, n) for n in os.listdir(folder) if n.endswith(ext))


def path(entry):
    return re.sub(r"^https?://[^/]+", "", entry["request"]["url"])


def opened(root, row):
    scene = json.load(open(files(root, row, ".scene.json")[0]))
    if "issue" in scene:
        return {scene["issue"]}
    return {scene["source"], scene["settled"], scene["popover"]["long"], *scene["asked"].values()}


def facts(root, row):
    entries = json.load(open(files(root, row, ".har")[0]))["log"]["entries"]
    heads, last, states, marks, after = {}, {}, [], [], []
    for e in entries:
        p, text = path(e), e["response"]["content"].get("text", "")
        m = re.match(r"/api/v1/issues/([A-Z]+-\d+)/events\?(.*)$", p)
        if m and "order=desc" in m[2] and "limit=1" in m[2].split("&"):
            heads[m[1]] = json.loads(text)[0]["seq"]
        if m and "after=" in m[2]:
            after.append(p)
        m = re.match(r"/api/v1/issues/([A-Z]+-\d+)$", p)
        if m and e["request"]["method"] == "GET" and e["response"]["status"] == 200:
            last.setdefault(m[1], set()).add(json.loads(text)["last_seq"])
        if p == "/api/v1/me/state" and e["request"]["method"] == "GET":
            states.append(json.loads(text))
        if e["request"]["method"] != "GET":
            marks.append(e["request"]["method"] + " " + p)
    keys = sorted({e["request"]["method"] + " " + path(e) for e in entries})
    return {"entries": len(entries), "heads": heads, "last": last, "states": states, "writes": marks, "after": after, "keys": keys}


def recordings(new, old):
    found = sorted(os.path.relpath(os.path.join(d, n), new) for d, _, ns in os.walk(new) for n in ns)
    want = sorted(os.path.relpath(p, old) for row in ROWS for ext in (".har", ".scene.json") for p in files(old, row, ext))
    print("files written:", len(found))
    if found != want:
        refuse(f"the files differ: only new {sorted(set(found) - set(want))}, only old {sorted(set(want) - set(found))}")
        return
    for row in ROWS:
        now, was = facts(new, row), facts(old, row)
        pages = opened(new, row)
        print(row, "entries", was["entries"], "->", now["entries"], "heads", now["heads"], "writes", now["writes"], "after", now["after"])
        if set(now["heads"]) != pages:
            refuse(f"{row}: head reads for {sorted(now['heads'])}, seed marks {sorted(pages)}")
        if not now["states"]:
            refuse(f"{row}: no /me/state answer")
        for state in now["states"]:
            held = {k: v.get("last_read_seq") for k, v in state.items()}
            if held != now["heads"]:
                refuse(f"{row}: /me/state holds {held}, heads are {now['heads']}")
        for key, head in now["heads"].items():
            if now["last"].get(key, {head}) != {head}:
                refuse(f"{row}: {key} last_seq {now['last'][key]}, head {head}")
        if any("/state" in w for w in now["writes"]):
            refuse(f"{row}: a read mark is in the recording")
        if any(s for s in was["states"]):
            refuse(f"{row}: the old recording already holds a state: {was['states'][0]}")
        print("  reads only in new:", sorted(set(now["keys"]) - set(was["keys"])))
        print("  reads only in old:", sorted(set(was["keys"]) - set(now["keys"])))


def cases(folder):
    out = []
    for case in ET.parse(os.path.join(folder, "junit.xml")).getroot().iter("testcase"):
        fails = [(f.get("message") or "") + "\n" + (f.text or "") for f in list(case.findall("failure")) + list(case.findall("error"))]
        out.append((case.get("name", ""), fails, case.find("skipped") is not None, float(case.get("time") or 0)))
    return out


def holds(log):
    lines = [json.loads(l) for l in open(log)] if os.path.exists(log) else []
    by = {}
    for l in lines:
        by.setdefault(f"{l['project']}/{l['family']}", []).append((l["url"], l["held"]))
    for row in ROWS:
        got = by.get(row, [])
        print(f"  held {row}: {len(got)} issue pages, shortest {min([h for _, h in got] or [0])} ms, issues {sorted({re.match(r'/issues/([^/?]+)', u)[1] for u, _ in got})}")
        if not got or min(h for _, h in got) < 3000:
            refuse(f"{row}: no hold of 3 s was logged")
    return by


def held(folder, log, clean, old=None):
    status = open(os.path.join(folder, "exit")).read().strip()
    rows = cases(folder)
    print(os.path.basename(folder), "exit", status, "cases", len(rows))
    holds(log)
    if len(rows) != 3 or any(skipped for _, _, skipped, _ in rows):
        refuse(f"{len(rows)} cases, 3 expected, none skipped")
    if (status == "0") != clean:
        refuse(f"exit {status}")
    sent = {}
    for name, fails, _, seconds in rows:
        text = "\n".join(fails)
        requests = sorted({m[1].strip() for m in map(REQUEST.match, text.splitlines()) if m})
        print(f"  {'fail' if fails else 'pass'} {seconds:.1f} s {name[:90]}")
        for r in requests:
            print("     ", r[:150])
        if clean:
            if fails:
                refuse(f"{name[:60]} failed: {text[:600]}")
            continue
        if not fails:
            refuse(f"{name[:60]} passed on the old recording")
            continue
        if any("answers none of these requests" not in f for f in fails):
            refuse(f"{name[:60]} failed for another reason: {text[:600]}")
        if not requests or any(not STATE.match(r) for r in requests):
            refuse(f"{name[:60]} missed something other than an issue's read mark")
        sent[name[:90]] = sorted({STATE.match(r)[1] for r in requests if STATE.match(r)})
    if not clean:
        print("  issues marked by the pages:", sorted({i for v in sent.values() for i in v}))
        print("  issues the seed marks:", {row: sorted(opened(old, row)) for row in ROWS})


mode, args = sys.argv[1], sys.argv[2:]
print("---", mode)
if mode == "recordings":
    recordings(*args)
elif mode == "held-new":
    held(args[0], args[1], True)
elif mode == "held-old":
    held(args[0], args[1], False, args[2])
else:
    sys.exit(64)
print("---", mode, "refused" if bad else "ok")
sys.exit(1 if bad else 0)
