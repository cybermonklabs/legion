import glob, json, sys
KEYS = ("copies", "isReplaced", "wasRefused", "readAfterMs", "doneAfterMs", "requests", "mostInOneRequest", "isReadByItself", "isDoneByItself", "questionsBefore", "writeAskedAfterMs", "copyDuringTheQuestion", "wasReadBefore", "inTheNextRequestOfTheTurn", "releasedAfterMs", "stopped", "stopAnsweredAfterMs", "wentOnAfterMs", "toolEndedAfterMs", "startedByItself", "isTakenBack", "isNotKnown", "isRead", "isWithdrawn", "told", "rows", "cameAfterMs", "notSent", "awayMs", "meanwhileDoneMs", "afterwards", "receipts", "standing")
def short(v):
    s = json.dumps(v) if not isinstance(v, list) or len(v) < 7 else f"{len(v)} items, first {json.dumps(v[:3])}"
    return s[:230]
for run in sys.argv[1:]:
    root = f"/legion/scratch/tmp/tester/cfinal/run-{run}/"
    for name in ("unsaved-line", "server-came-back-late", "server-comes-back", "stopped-on-the-way-in", "ended-without-a-server"):
        for f in sorted(glob.glob(root + f"**/{name}.jsonl", recursive=True)):
            for l in open(f):
                s = json.loads(l)
                print("==", run, f[len(root):].split("/")[0], f.split("/")[-2], "|", s.get("how", ""), s.get("then", ""), s.get("where", ""))
                print("    " + "; ".join(f"{k} {short(s[k])}" for k in KEYS if k in s and s[k] not in (None, [], {})))
