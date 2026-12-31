import glob
import json
import sys

B = f"/legion/scratch/tmp/tester/cfinal/run-{sys.argv[1]}/"
for f in sorted(glob.glob(B + "**/stop-meets-a-card.jsonl", recursive=True)):
    for line in open(f):
        r = json.loads(line)
        print("==", r["storage"], r["then"])
        for k in ("refusedTakes", "queuedMore", "rowsBefore", "saidBefore", "kindsBefore", "isOnItsWay", "isSentAgain", "withoutTheNotice", "rowsAtTheKill", "requestsAtTheEnd", "kindsAfterTheStop", "kindsAtTheEnd", "stopped", "toldAfterMs", "afterTheStop", "second", "afterASecondStop", "isCopyDone", "afterARestart", "outcome", "tries", "row"):
            print("  ", k, json.dumps(r.get(k))[:420])
for f in glob.glob(B + "*/evidence/*/verdicts.jsonl"):
    d = json.loads(open(f).read().splitlines()[-1])
    for part in (d.get("reason") or "").split("\n"):
        if part.strip() and not part.strip().startswith("at "):
            print("VERDICT", part[:230])
