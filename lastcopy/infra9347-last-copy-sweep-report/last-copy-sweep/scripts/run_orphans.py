"""Run find_base.py then blobcheck.py for each orphan label, one after the other.

Usage: run_orphans.py SCRATCH TIPS MAIN_SHA SINCE LABEL ...
Inputs: /work/infra9347/last-copy-sweep/out/orphan2-in.tsv (rows per label) and
out/controls.tsv (3 control rows added to every blobcheck input).
Outputs in SCRATCH: rows-<label>.tsv, base-<label>.json, check-<label>-in.tsv, check-<label>-out.tsv.
"""
import json
import subprocess
import sys
import os
import time

scratch, tips, main_sha, since = sys.argv[1:5]
OUT = "/work/infra9347/last-copy-sweep/out"
SCR = "/work/infra9347/last-copy-sweep/scripts"
controls = open(f"{OUT}/controls.tsv").read()
in_tsv = os.environ.get("ORPHAN_IN", f"{OUT}/orphan2-in.tsv")
for label in sys.argv[5:]:
    t0 = time.time()
    r = subprocess.run([sys.executable, "-I", f"{SCR}/find_base.py", scratch, label, in_tsv, main_sha,
                        since, f"{scratch}/rows-{label}.tsv", f"{scratch}/base-{label}.json"],
                       capture_output=True, text=True)
    print(label, "find_base exit", r.returncode, r.stdout.strip()[-400:], r.stderr.strip()[-400:], f"{time.time()-t0:.0f}s", flush=True)
    if r.returncode:
        continue
    base = json.load(open(f"{scratch}/base-{label}.json"))["base"]
    with open(f"{scratch}/check-{label}-in.tsv", "w") as o:
        o.write(open(f"{scratch}/rows-{label}.tsv").read())
        o.write(controls)
    t1 = time.time()
    r = subprocess.run([sys.executable, "-I", f"{SCR}/blobcheck.py", tips, f"{scratch}/check-{label}-in.tsv",
                        f"{scratch}/check-{label}-out.tsv", base], capture_output=True, text=True)
    print(label, "blobcheck exit", r.returncode, r.stdout.strip()[-400:], r.stderr.strip()[-400:], f"{time.time()-t1:.0f}s", flush=True)
