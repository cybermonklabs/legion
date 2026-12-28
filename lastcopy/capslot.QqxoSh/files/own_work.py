import collections
import glob
import json
import math
import os
import sys
import zipfile

root = sys.argv[1]
rows = collections.defaultdict(list)
missing = []


def read_records(z, label):
    records = [n for n in z.namelist() if n.startswith("casecap/go-") and n.endswith(".jsonl")]
    if not records:
        missing.append(label + " (no casecap record)")
    for name in records:
        lines = z.read(name).decode().splitlines()
        complete = bool(lines) and lines[-1] == '{"complete":true}'
        if not complete:
            missing.append(label + " (no completion footer)")
        for line in lines:
            row = json.loads(line)
            if "case" in row:
                wait = row.get("wait", 0.0)
                rows[row["case"]].append((row["seconds"], wait, row["seconds"] - wait, row["status"], label, complete))


for run in sorted(glob.glob(os.path.join(root, "dispatch_multiprocess_test-[0-9]"))):
    archives = sorted(glob.glob(os.path.join(run, "**", "outputs.zip"), recursive=True))
    if not archives:
        missing.append(run)
    for archive in archives:
        with zipfile.ZipFile(archive) as z:
            read_records(z, os.path.relpath(archive, root))

print("case\tn\tmax_seconds\tmax_wait\tmax_own\tmedian_own\tcandidate_cap")
for case in sorted(rows):
    obs = rows[case]
    own = [o[2] for o in obs]
    biggest = max(own)
    cap = 60 if biggest <= 30 else min(300, math.ceil(2 * biggest))
    print(f"{case}\t{len(obs)}\t{max(o[0] for o in obs):.1f}\t{max(o[1] for o in obs):.1f}\t{biggest:.1f}\t{sorted(own)[len(own)//2]:.1f}\t{cap}")
for m in missing:
    print("MISSING", m, file=sys.stderr)
