import glob
import json
import os
import sys

root = sys.argv[1]
for run in sorted(glob.glob(os.path.join(root, "*-[0-9]"))):
    name = os.path.basename(run)
    bep = os.path.join(run, "ordinary", "bep.json")
    if not os.path.exists(bep):
        out = os.path.join(run, "run.out")
        tail = open(out).read().splitlines()[-3:] if os.path.exists(out) else ["no run.out"]
        print(f"{name}\tNO-BEP\t{' | '.join(tail)}")
        continue
    commit = json.load(open(os.path.join(run, "run-record.json")))["test_run"]["commit"][:12]
    for line in open(bep):
        e = json.loads(line)
        if "testResult" in e:
            r = e["testResult"]
            print(f"{name}\t{commit}\t{r.get('status')}\t{r.get('testAttemptDurationMillis')}\t{r.get('executionInfo', {}).get('strategy')}\tcached={r.get('cachedLocally', False)}")
    for log in glob.glob(os.path.join(run, "ordinary", "testlogs", "**", "test.log"), recursive=True):
        lines = open(log, errors="replace").read().splitlines()
        caps = [l for l in lines if "case cap" in l or "took " in l and "; cap " in l]
        for l in caps[:20]:
            print("   ", l[:300])
        if "clock" in name:
            print("    last:", lines[-1] if lines else "")
