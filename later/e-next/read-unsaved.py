import glob
import json
import sys

B = f"/legion/scratch/tmp/tester/cfinal/run-{sys.argv[1]}/"
SHOW = [
    "copies", "copiesWhileItWasOpen", "cameBeforeTheServer", "backAfterMs", "save", "refusedSaves", "stopAnsweredAfterMs", "letGoAfterTheStopMs", "wasRefused", "isReplaced",
    "wasReadBeforeTheStop", "stoppedAfterMs", "isTakenBack", "isNotKnown", "told", "isReadByItself",
    "startedByItself", "isRead", "isWithdrawn", "requests", "mostInOneRequest", "inTheLastRequest", "timesInTheLastRequest", "doneAfterMs", "next",
]
names = glob.glob(B + "**/unsaved-line.jsonl", recursive=True) + glob.glob(B + "**/stopped-on-the-way-in.jsonl", recursive=True)
for f in sorted(names):
    for line in open(f):
        r = json.loads(line)
        print("==", f.split("/")[-2])
        for k in SHOW:
            if k in r:
                print("  ", k, json.dumps(r[k])[:330])
        print("   stopped", json.dumps(r.get("stopped"))[:200])
        print("   rows", len(r.get("rows") or []), [str(x)[37:110] for x in (r.get("rows") or [])])
        print("   lines", [(x["afterMs"], x["kind"], x["door"]) for x in r.get("lines") or []])
for f in glob.glob(B + "**/server-came-back-late.jsonl", recursive=True):
    r = json.loads(open(f).read().splitlines()[-1])
    print("== a late server")
    for k in ("cameByItself", "notSent", "awayMs", "wasRefused", "isReplaced", "cameAfterMs"):
        print("  ", k, json.dumps(r.get(k))[:400])
    for at in ("whileItWasAway", "inTheSession", "afterARestart"):
        for name, each in r[at].items():
            print("  ", at, name, json.dumps(each)[:420])
for f in glob.glob(B + "**/ended-without-a-server.jsonl", recursive=True):
    print("== ended without a server", open(f).read()[:900])
for f in glob.glob(B + "*/evidence/*/verdicts.jsonl"):
    d = json.loads(open(f).read().splitlines()[-1])
    for part in (d.get("reason") or "").replace(" ## ", "\n").split("\n"):
        if part.strip() and not part.strip().startswith("at "):
            print("VERDICT", part[:190])
