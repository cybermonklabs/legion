import glob
import json
import sys

B = f"/legion/scratch/tmp/tester/cfinal/run-{sys.argv[1]}/"
names = [f for n in ("role-moves", "legion-role-stays", "role-claim-cut") for f in glob.glob(B + f"**/{n}.jsonl", recursive=True)]
for f in sorted(names):
    print("==", f.split("/")[7], f.split("/")[-2])
    for line in open(f):
        r = json.loads(line)
        print(" #", r.get("part") or r.get("cut") or "")
        for k, v in r.items():
            if k in ("at", "older", "newer", "given", "part", "cut", "asked"):
                continue
            s = json.dumps(v)
            if k == "claimsAfterTheKill":
                s = f"{len(v)} claims, last {v[-2:]}"
            print("    ", k, s[:360])
for f in sorted(glob.glob(B + "*/evidence/*/verdicts.jsonl")):
    d = json.loads(open(f).read().splitlines()[-1])
    print("VERDICT", f.split("/")[7], d.get("outcome") or d.get("status"))
    for part in (d.get("reason") or "").replace(" ## ", "\n").split("\n"):
        if part.strip() and not part.strip().startswith("at "):
            print("   ", part[:210])
