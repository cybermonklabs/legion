import sys,collections
def own(f):
    d=collections.defaultdict(list);p=None
    for l in open(f,errors="replace"):
        if l.startswith("diff --git"): p=l.split(" b/")[-1].strip()
        elif l[:1] in "+-" and not l.startswith(("+++","---")): d[p].append(l)
    return d
a,b=own(sys.argv[1]),own(sys.argv[2])
for p in sorted(set(a)|set(b)):
    if a.get(p)!=b.get(p): print(p)
