import sys,json,glob
def press(p):
    if p is None: return "none"
    a=p["answer"]; return f"{a.get('outcome') or a.get('unanswered','?')[:150]} after {p['answeredAfterMs']} ms"
def turns(ts,ids): return " ".join(f"{t['afterMs']}:{'on ' if t['running'] else 'off'}{ids.get(t.get('turnId'),(t.get('turnId') or '')[:4])}" for t in ts)
def runs(rs): return " ".join("start" if r["starts"] else "end(%s%s%s)"%(r["stopReason"],",goes-on" if r["goesOn"] else "",",job" if r["waitsForAJob"] else "") for r in rs)
for run in sys.argv[1:]:
    for f in sorted(glob.glob(f"run-{run}/tester-*/**/stop-meets-a-card-that-works-on.jsonl",recursive=True)):
        print("==",run,f.split("/")[1])
        for l in open(f):
            r=json.loads(l); ids={r["turnId"]:"BUSY",r.get("shown"):"CARD"}
            print(f"{r['storage']} {r['from']} job={r.get('jobRuns')} queued+{r.get('queuedMore')} | 1st Stop: {press(r['first'])} | busy cut {r['busyTurnCutAfterMs']} | card's turn {r['cardTurnAfterMs']} | shown {'same id' if r['shown']==r['turnId'] else 'new id' if r['shown'] else None} | 2nd Stop: {press(r['second'])} | cut {r['cardTurnCutAfterMs']}")
            print("   turns",turns(r["turns"],ids),"| requests",[(q["afterMs"],q["abortedAfterMs"]) for q in r["requests"]],"|",runs(r.get("runs",[])))
    for f in sorted(glob.glob(f"run-{run}/tester-*/**/stop-while-a-job-runs.jsonl",recursive=True)):
        print("==",run,f.split("/")[1])
        for l in open(f):
            r=json.loads(l); ids={r["turnId"]:"BUSY",r.get("shown"):"JOB"}; wt=r["whileItWaits"]
            print(f"{r['storage']} waits: running={wt['running']} [{runs(wt['runs'])}] Stop there: {press(r['ofTheWait'])} | 1st Stop: {press(r['first'])} | busy cut {r['busyTurnCutAfterMs']} | [{runs(r['runsOfTheStop'])}] | job ended {r['hasJobEnded']} | its turn {r['jobTurnAfterMs']} shown {bool(r['shown'])} | 2nd Stop: {press(r['second'])} | cut {r['jobTurnCutAfterMs']}")
            print("   turns",turns(r["turns"],ids))
    for f in sorted(glob.glob(f"run-{run}/tester-*/evidence/**/verdicts.jsonl",recursive=True)):
        for l in open(f):
            r=json.loads(l)
            if r.get("name","").startswith(("meets-a-card","while-a-job")) or "stop" in str(r.get("case","")): print("verdict",f.split("/")[1],r.get("name"),r.get("verdict"),str(r.get("reason"))[:330])
