import glob
import json
import sys



def fnv(text, basis):
    h = basis
    for c in text:
        h = ((h ^ ord(c)) * 0x01000193) & 0xFFFFFFFF
    return h


def socket_of(session):
    return f"ce-{fnv(session, 0x811C9DC5):08x}{fnv(session, 0xCBF29CE4):08x}.sock"


B = f"/legion/scratch/tmp/tester/cfinal/run-{sys.argv[1]}/"
for f in sorted(glob.glob(B + "**/server-away-after-a-clear.jsonl", recursive=True)):
    for line in open(f):
        r = json.loads(line)
        if "afterARestart" not in r:
            continue
        print("==", r.get("moved"), r["awayMs"], "tookMailBetween", r.get("tookMailBetween"))
        for k in ("switches", "cameByItself", "isStarted", "sessions", "servers", "registry", "notSent", "takesMailAfterMs", "cameAfterMs"):
            print("  ", k, json.dumps(r.get(k))[:900])
        print("   socket names by session:", {n: socket_of(s) for n, s in r["sessions"].items()})
        for at in ("inTheSession", "afterARestart"):
            for name, each in (r.get(at) or {}).items():
                print("  ", at, name, json.dumps(each)[:300])
for f in glob.glob(B + "*/evidence/*/verdicts.jsonl"):
    d = json.loads(open(f).read().splitlines()[-1])
    for part in (d.get("reason") or "").split("\n"):
        if part.strip() and not part.strip().startswith("at "):
            print("VERDICT", part[:230])
