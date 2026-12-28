import json, os, sys, zipfile, collections
root = sys.argv[1]
rows = []
zips = 0
for d, _, files in os.walk(root):
    for f in files:
        p = os.path.join(d, f)
        if f == "outputs.zip":
            zips += 1
            z = zipfile.ZipFile(p)
            names = [n for n in z.namelist() if "casecap/go-" in n and n.endswith(".jsonl")]
            if not names:
                print("NO RECORD in", p)
            for n in names:
                lines = z.read(n).decode().splitlines()
                complete = bool(lines) and lines[-1] == '{"complete":true}'
                if not complete:
                    print("NO FOOTER", p, n)
                for line in lines:
                    r = json.loads(line)
                    if "case" in r:
                        w = r.get("wait", 0)
                        rows.append((p.replace(root, ""), r["case"], r["status"], r["seconds"], w, r["seconds"] - w))
print("zips", zips, "case rows", len(rows))
if zips == 0:
    print("UNKNOWN: no outputs.zip under", root)
waited = [r for r in rows if r[4] > 0]
print("rows with wait", len(waited))
by = collections.defaultdict(list)
for r in rows:
    by[r[1]].append(r)
print("max own", max((r[5] for r in rows), default=None), "max gross", max((r[3] for r in rows), default=None))
for r in sorted(rows, key=lambda r: -r[5])[:15]:
    print("own %7.2f gross %7.2f wait %7.2f %s %s %s" % (r[5], r[3], r[4], r[2], r[1], r[0]))
print("over 60 own:", sum(1 for r in rows if r[5] > 60), "over 60 gross:", sum(1 for r in rows if r[3] > 60))
