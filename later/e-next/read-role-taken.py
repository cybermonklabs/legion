import glob
import json
import sys

B = f"/legion/scratch/tmp/tester/cfinal/run-{sys.argv[1]}/"
names = [f for n in ("role-taken", "role-after-a-clear") for f in glob.glob(B + f"**/{n}.jsonl", recursive=True)]
if not names:
    print("NO FILE of the two new role rows in", B)
for f in sorted(names):
    print("==", f.split("/")[7], f.split("/")[-2], f.split("/")[-1])
    for line in open(f):
        r = json.loads(line)
        print(" #", r.get("part") or "after a /clear")
        for k, v in r.items():
            if k in ("at", "part"):
                continue
            if k == "claims":
                print("     claims", len(v), "statuses", [c.get("status") for c in v])
                for c in v[:3] + (v[-3:] if len(v) > 3 else []):
                    print("        ", json.dumps(c)[:250])
                continue
            print("    ", k, json.dumps(v)[:360])
for f in sorted(glob.glob(B + "*/evidence/*/verdicts.jsonl")):
    d = json.loads(open(f).read().splitlines()[-1])
    print("VERDICT", f.split("/")[7], f.split("/")[-2], d.get("outcome") or d.get("status"))
    for part in (d.get("reason") or "").replace(" ## ", "\n").split("\n"):
        if part.strip() and not part.strip().startswith("at "):
            print("   ", part[:260])
