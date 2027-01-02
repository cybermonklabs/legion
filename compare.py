import json, sys, os, re
from collections import Counter
old, new = sys.argv[1], sys.argv[2]
def reads(p):
    d = json.load(open(p))
    c = Counter()
    for e in d["log"]["entries"]:
        u = re.sub(r"[0-9a-f]{8}-[0-9a-f-]{27}", "<id>", e["request"]["url"])
        u = re.sub(r"(-)[A-Za-z0-9_-]{8}(\.(js|css|woff2))", r"\1<hash>\2", u)
        c[f'{e["request"]["method"]} {u} {e["response"]["status"]}'] += 1
    return c
for root, _, files in os.walk(new):
    for f in sorted(files):
        p = os.path.join(root, f); r = os.path.relpath(p, new); o = os.path.join(old, r)
        print("==", r, "old" if os.path.exists(o) else "NEW FILE", os.path.getsize(p), os.path.getsize(o) if os.path.exists(o) else "-")
        if not os.path.exists(o) or not f.endswith(".har"): continue
        a, b = reads(o), reads(p)
        for k in sorted(set(a) | set(b)):
            if a[k] != b[k]: print(f"   {a[k]} -> {b[k]}  {k}")
