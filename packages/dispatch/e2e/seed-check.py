import base64, json, os, re, shutil, sys
from urllib.parse import parse_qs, urlsplit
import xml.etree.ElementTree as ET

ROWS = ["stub/status-marks", "stub-phone/status-marks", "stub/unknown-directive"]
STATE = re.compile(r"^PUT //stub/api/v1/me/issues/([A-Z]+-\d+)/state(?: |$)")
ASK = re.compile(r"^GET //stub(/api/v1/asks/[0-9a-f-]{36})$")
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


def body(entry):
    content = entry["response"]["content"]
    text = content.get("text", "")
    return base64.b64decode(text).decode() if content.get("encoding") == "base64" else text


def reads(entries):
    single, batched = {}, {}
    for e in entries:
        url = urlsplit(e["request"]["url"])
        if e["request"]["method"] != "GET":
            continue
        if url.path == "/api/v1/reference-reads":
            page = json.loads(body(e))
            if [m["read"] for m in page["items"]] != parse_qs(url.query)["read"]:
                refuse(f"a batch does not answer what it was asked: {path(e)[:200]}")
            for m in page["items"]:
                batched.setdefault(m["read"], []).append((e["response"]["status"], m["status"], m["body"]))
        elif re.fullmatch(r"/api/v1/asks/[0-9a-f-]{36}", path(e)):
            single.setdefault(path(e), []).append((e["response"]["status"], 200, json.loads(body(e))))
    return single, batched


def asks(new):
    for row in ROWS[:2]:
        scene = json.load(open(files(new, row, ".scene.json")[0]))
        single, batched = reads(json.load(open(files(new, row, ".har")[0]))["log"]["entries"])
        for urgency, ask in scene["asks"].items():
            read = f"/api/v1/asks/{ask}"
            answers = [("alone", a) for a in single.get(read, [])] + [("batched", a) for a in batched.get(read, [])]
            print(f"  {row} {urgency} {scene['asked'][urgency]}: alone {len(single.get(read, []))}, batched {len(batched.get(read, []))}")
            if not batched.get(read):
                refuse(f"{row}: {urgency}'s ask is in no batch")
            for form, (outer, inner, got) in answers:
                ask_body = got.get("ask", got)
                facts = (outer, inner, ask_body.get("id"), ask_body.get("issue_key"), ask_body.get("urgency"), bool(ask_body.get("question")))
                if facts != (200, 200, ask, scene["asked"][urgency], urgency, True):
                    refuse(f"{row}: {urgency}'s {form} answer is {facts}")
            if len({json.dumps(a, sort_keys=True) for _, (_, _, a) in answers}) > 1:
                refuse(f"{row}: {urgency}'s answers differ")


def strip(new, copy):
    shutil.copytree(new, copy)
    for row in ROWS:
        file = files(copy, row, ".har")[0]
        har = json.load(open(file))
        single, batched = reads(har["log"]["entries"])
        gone = set(single) & set(batched)
        before = len(har["log"]["entries"])
        har["log"]["entries"] = [e for e in har["log"]["entries"] if not (e["request"]["method"] == "GET" and path(e) in gone)]
        json.dump(har, open(file, "w"))
        print(f"  {row}: {before - len(har['log']['entries'])} lone reads of {len(gone)} asks taken out; kept alone: {sorted(set(single) - gone)}")


def served_alone(log, copy):
    by = {}
    for line in open(log) if os.path.exists(log) else []:
        l = json.loads(line)
        by.setdefault(f"{l['project']}/{l['family']}", []).append(l["read"])
    for row in ROWS:
        single, _ = reads(json.load(open(files(copy, row, ".har")[0]))["log"]["entries"])
        got = by.get(row, [])
        print(f"  served from a batch, {row}: {len(got)} reads, {sorted(set(got))}")
        direct = set(got) & set(single)
        if direct:
            refuse(f"{row}: a read with its own recorded answer was served from a batch: {sorted(direct)}")
    return by


def answered(log, copy, by):
    got = {}
    for line in open(log) if os.path.exists(log) else []:
        l = json.loads(line)
        got.setdefault(f"{l['project']}/{l['family']}", []).append(l)
    direct_answers = {}
    for row in ROWS:
        single, batched = reads(json.load(open(files(copy, row, ".har")[0]))["log"]["entries"])
        complete, cut = {}, 0
        for a in got.get(row, []):
            if a["status"] != 200:
                refuse(f"{row}: {a['read']} answered {a['status']}")
            if a["body"] is None:
                cut += 1
                continue
            held = [b for _, _, b in single.get(a["read"], batched.get(a["read"], []))]
            if json.loads(a["body"]) not in held:
                refuse(f"{row}: {a['read']} answered a body the recording does not hold")
            complete[a["read"]] = complete.get(a["read"], 0) + 1
        direct = {r: n for r, n in complete.items() if r in single}
        eligible = {
            r for r, members in batched.items()
            if all((o, i) == (200, 200) for o, i, _ in members) and len({json.dumps(b, sort_keys=True) for _, _, b in members}) == 1
        }
        direct_answers[row] = {r: n for r, n in direct.items() if r in eligible and r not in by.get(row, [])}
        print(f"  order witnesses, {row}: {direct_answers[row]}")
        print(f"  lone answers, {row}: {sum(complete.values())} complete, {cut} whose page left first; from the read's own recorded answer {direct}; from a batch {({r: n for r, n in complete.items() if r not in single})}")
        missing = set(by.get(row, [])) - set(complete)
        if missing:
            refuse(f"{row}: no complete answer was seen for {sorted(missing)}, served from a batch")
    return direct_answers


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


def held(folder, log, clean, old=None, only=STATE, may_pass=False):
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
            if not may_pass:
                refuse(f"{name[:60]} passed on the old recording")
            continue
        if any("answers none of these requests" not in f for f in fails):
            refuse(f"{name[:60]} failed for another reason: {text[:600]}")
        if not requests or any(not only.match(r) for r in requests):
            refuse(f"{name[:60]} missed something other than {only.pattern}")
        sent[name[:90]] = sorted({only.match(r)[1] for r in requests if only.match(r)})
    if may_pass:
        print("  rows that failed:", len(sent))
        status_rows = [name for name in sent if "every status mark" in name]
        if len(status_rows) != 2:
            refuse(f"{len(status_rows)} status rows failed on a lone read, 2 expected")
    elif not clean:
        print("  issues marked by the pages:", sorted({i for v in sent.values() for i in v}))
        print("  issues the seed marks:", {row: sorted(opened(old, row)) for row in ROWS})


mode, args = sys.argv[1], sys.argv[2:]
print("---", mode)
if mode == "recordings":
    recordings(*args)
    asks(args[0])
elif mode == "strip":
    strip(*args)
elif mode == "held-new":
    held(args[0], args[1], True)
    direct = answered(args[4], args[3], served_alone(args[2], args[3]))
    if not any(direct.values()):
        refuse("no read held in both forms was sent and answered from its own recorded answer, so this phase shows no order")
elif mode == "held-alone":
    held(args[0], args[1], True)
    by = served_alone(args[2], args[3])
    answered(args[4], args[3], by)
    if any(not by.get(row) for row in ROWS[:2]):
        refuse("a status row was served nothing from a batch, so this phase proves nothing for it")
elif mode == "alone-off":
    held(args[0], args[1], False, only=ASK, may_pass=True)
elif mode == "held-old":
    held(args[0], args[1], False, args[2])
else:
    sys.exit(64)
print("---", mode, "refused" if bad else "ok")
sys.exit(1 if bad else 0)
