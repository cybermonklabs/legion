"""Size every direct child of the given roots with `du -sB1`, name-agnostic.

Output TSV: root, entry, bytes (or UNKNOWN with the reason), mtime of entry.
"""
import os
import subprocess
import sys
import time
from concurrent.futures import ThreadPoolExecutor

out_path = sys.argv[1]
roots = sys.argv[2:]


def size(p):
    try:
        r = subprocess.run(["du", "-sB1", p], capture_output=True, text=True, timeout=1200)
    except subprocess.TimeoutExpired:
        return "UNKNOWN(du timeout)"
    val = r.stdout.split("\t")[0] if r.stdout else ""
    if r.returncode != 0:
        return f"LOWERBOUND({val}; du exit {r.returncode}: {r.stderr.strip().splitlines()[-1][:120] if r.stderr.strip() else ''})"
    return val


jobs = []
for root in roots:
    try:
        names = sorted(os.listdir(root))
    except OSError as e:
        jobs.append((root, None, f"UNKNOWN({e!r})"))
        continue
    for n in names:
        jobs.append((root, n, None))

with ThreadPoolExecutor(max_workers=8) as ex:
    futs = []
    for root, n, err in jobs:
        if n is None:
            futs.append((root, n, None, err))
            continue
        p = os.path.join(root, n)
        futs.append((root, n, ex.submit(size, p), None))
    rows = []
    for root, n, fut, err in futs:
        if fut is None:
            rows.append((root, "", err, ""))
            continue
        p = os.path.join(root, n)
        try:
            mt = time.strftime("%Y-%m-%dT%H:%M:%SZ", time.gmtime(os.lstat(p).st_mtime))
        except OSError as e:
            mt = f"UNKNOWN({e!r})"
        rows.append((root, n, fut.result(), mt))

with open(out_path, "w") as f:
    for r in rows:
        f.write("\t".join(r) + "\n")
print(f"sized {len(rows)} entries")
