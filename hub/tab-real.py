import json, os, sys
R = sys.argv[1]
skip = {"registrations", "requests", "notices", "mode", "reason", "switch"}
def load(d, label):
    p = os.path.join(R, d, label + ".out")
    if not os.path.exists(p): return None
    for line in open(p):
        if line.startswith("tester-real-report "):
            return json.loads(line[len("tester-real-report "):])
    return {"error": open(p).read()[-400:]}
labels = sorted({f[:-4] for d in ("head", "main") if os.path.isdir(os.path.join(R, d)) for f in os.listdir(os.path.join(R, d)) if f.endswith(".out")})
for label in labels:
    h, m = load("head", label), load("main", label)
    keys = sorted({k for x in (h, m) if x for k in x} - skip)
    diff = [k for k in keys if (h or {}).get(k) != (m or {}).get(k)]
    print(f"== {label}: differing keys {diff}")
    for k in keys:
        hv, mv = json.dumps((h or {}).get(k)), json.dumps((m or {}).get(k))
        mark = "" if hv == mv else "  <-- DIFF"
        print(f"  {k}: head {hv[:300]} | main {mv[:300]}{mark}")
