"""shrink.py <fault or none> <start> <property> <seed> <samples> <workers>: find a trace of the planted fault, write it as a script, and shorten it.
A step goes when the shorter script still passes on the form and still breaks the property on the fault's copy. Runs in the model's directory."""
import json, os, re, shutil, subprocess, sys, tempfile, concurrent.futures as cf
fault, START, prop, seed, samples, workers = sys.argv[1:4] + [sys.argv[4]] + [int(x) for x in sys.argv[5:7]]
Q, HERE = "/tmp/quint", os.getcwd()
def tree(planted):
    d = tempfile.mkdtemp(dir="/tmp/x")
    for f in os.listdir(HERE):
        if f.endswith(".qnt") and "_test" not in f and "_checks" not in f: shutil.copy(f, d)
    if planted:
        p = f"{d}/way_a_fault.qnt"; s = open(p).read(); t = s.replace('FAULT = "none"', f'FAULT = "{fault}"'); assert s != t; open(p, "w").write(t)
    return d
def plain(v):
    if isinstance(v, dict):
        if "#bigint" in v: return int(v["#bigint"])
        if "#map" in v: return {json.dumps(plain(k)): plain(x) for k, x in v["#map"]}
        if "#set" in v: return ("set", [plain(x) for x in v["#set"]])
        if "#tup" in v: return ("tup", [plain(x) for x in v["#tup"]])
        return {k: plain(x) for k, x in v.items()}
    if isinstance(v, list): return [plain(x) for x in v]
    return v
def lit(v):
    if isinstance(v, bool): return str(v).lower()
    if isinstance(v, int): return str(v)
    if isinstance(v, str): return json.dumps(v)
    if isinstance(v, tuple): return ("Set" if v[0] == "set" else "") + "(" + ", ".join(map(lit, v[1])) + ")"
    if isinstance(v, list): return "[" + ", ".join(map(lit, v)) + "]"
    return "{ " + ", ".join(f"{k}: {lit(x)}" for k, x in v.items()) + " }"
ARGS = dict(publish="t", follow="s ts", rewrite="s", rehash="s", damage="s", loseIndex="s", sessRead="s", rowBack="s k", logRestore="k", unreadable="k",
    logCut="k", pause="r", resume="r", readIds="r", takeover="r", followTail="r", writeKeys="r", writeM="r", writePlace="r", barrier="r", writeRow="r s",
    rowLandsNoNumber="r s", reconnectAt="r late", readList="r stale", handle="r s b", resend="r s", resolve="r s", check="r s", missingRowGap="r s",
    push="w", take="w", dropTaken="w", storeRest="w", storeApply="w answered missed noNum", qConnectAt="e late", qRead="stale", qJudge="s a", qSend="x",
    qForward="x", qDeliver="x", heartbeat="s", hbAnswer="s", hbStop="s", noteBid="s", signIn="s")
def trace():
    d = tree(fault != "none")
    open(f"{d}/hunt.qnt", "w").write(f'module hunt {{\n  import wayA.* from "./way_a"\n  action init = {START}\n  action step = systemStep\n  val P: bool = {prop}\n}}\n')
    out = subprocess.run([Q, "run", "hunt.qnt", "--backend=rust", "--n-threads=1", f"--max-samples={samples}", "--max-steps=60", f"--seed={seed}",
        "--invariant=P", "--mbt", "--out-itf=t.json", "--verbosity=1"], cwd=d, capture_output=True, text=True)
    if not os.path.exists(f"{d}/t.json"): sys.exit("no trace: " + out.stdout[-300:] + out.stderr[-300:])
    raw = json.load(open(f"{d}/t.json"))["states"]; steps = []
    for a, b in zip(raw, raw[1:]):
        name = b["mbt::actionTaken"]; picks = {k: plain(v["value"]) for k, v in b["mbt::nondetPicks"].items() if v.get("tag") == "Some"}
        if name == "tick": steps.append(f"tick({plain(b['env'])['now'] - plain(a['env'])['now']})"); continue
        steps.append(name + (f"({', '.join(lit(picks[k]) for k in ARGS[name].split())})" if name in ARGS else ""))
    print("TRACE", len(steps), " ".join(re.sub(r"\(.*", "", s) for s in steps), flush=True)
    return steps
def judge(job):
    n, planted, scripts = job
    d = tree(planted)
    body = "\n".join(f"  run c{i}Test = {START}" + "".join(f"\n    .then({s})" for s in c) + f"\n    .expect({prop})" for i, c in scripts)
    open(f"{d}/shrink_test.qnt", "w").write(f'module shrink_test {{\n  import wayA.* from "./way_a"\n  import wayARuns.* from "./way_a_runs"\n{body}\n}}\n')
    out = subprocess.run([Q, "test", "shrink_test.qnt", "--backend=rust", "--max-samples=1", "--verbosity=3"], cwd=d, capture_output=True, text=True)
    text = re.sub(r"\x1b\[[0-9;]*m", "", out.stdout + out.stderr); shutil.rmtree(d); res = {}
    for i, _ in scripts:
        if re.search(rf"ok c{i}Test\b", text): res[i] = "pass"
        else:
            m = re.search(rf"\d+\) c{i}Test:?\n(.*?)(?=\n\s*\d+\) c\d+Test:?\n|\Z)", text, re.S)
            res[i] = "broken" if m and "QNT508" in m[1] else "stuck" if m else "?"
    if "?" in res.values(): print("UNREAD", text[:600].replace("\n", " | "), flush=True)
    return planted, res
def good(cands):
    """Which candidates pass on the form and break the property on the fault's copy."""
    each = max(1, -(-len(cands) * 2 // workers)); jobs = []
    for planted in ((False,) if fault == "none" else (False, True)):
        for k in range(0, len(cands), each): jobs.append((len(jobs), planted, list(enumerate(cands))[k:k + each]))
    got = {False: {}, True: {}}
    with cf.ThreadPoolExecutor(workers) as ex:
        for planted, res in ex.map(judge, jobs): got[planted].update(res)
    if fault == "none": return [got[False].get(i) == "broken" for i in range(len(cands))], got
    return [got[False].get(i) == "pass" and got[True].get(i) == "broken" for i in range(len(cands))], got
steps = trace()
ok, got = good([steps])
print("WHOLE", got, flush=True)
if not ok[0]: print("SCRIPT-RAW", json.dumps(steps)); sys.exit("the whole script does not do it")
size = max(1, len(steps) // 2); rounds = 0
while rounds < 40:
    rounds += 1
    cuts = [(i, min(i + size, len(steps))) for i in range(0, len(steps), max(1, size // 2))]
    cands = [steps[:a] + steps[b:] for a, b in cuts]
    ok, _ = good(cands)
    can = [c for c, o in zip(cuts, ok) if o]
    if can:
        tries, drop, sets = [], set(), []
        for a, b in can: drop |= set(range(a, b)); sets.append(set(drop))
        ok2, _ = good([[s for i, s in enumerate(steps) if i not in d] for d in sets])
        best = max((d for d, o in zip(sets, ok2) if o), key=len, default=set(range(*can[0])))
        steps = [s for i, s in enumerate(steps) if i not in best]
        print("ROUND", rounds, "size", size, "left", len(steps), flush=True)
        size = min(size, max(1, len(steps) // 2))
    elif size == 1: break
    else: size = size // 2
print("SCRIPT", fault, START, prop, json.dumps(steps), flush=True)
