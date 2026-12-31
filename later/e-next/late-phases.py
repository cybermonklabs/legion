import json,sys,glob,collections
def phase(told,at_order):
    # state of the turn when the append of this card was asked / answered
    st="idle"
    for t in told:
        if t["order"]>=at_order: break
        k=t["kind"]
        if k=="mod-submit-asked": st="submitted, no turn yet"
        elif k=="mod-submit-answered" and st=="submitted, no turn yet": pass
        elif k=="mod-turn-start": st="turn started, no step yet"
        elif k=="mod-step-begins": st="step runs"
        elif k=="mod-turn-complete": st="turn.complete, not ended"
        elif k=="mod-turn-ended": st="idle after the turn" 
    return st
for run in sys.argv[1:]:
    for f in sorted(glob.glob(f"/legion/scratch/tmp/tester/cfinal/run-{run}/**/rounds.jsonl",recursive=True)):
        rows=[json.loads(l) for l in open(f)]
        asked=collections.Counter(); ans=collections.Counter(); stands=collections.Counter(); drops=collections.Counter(); sent=collections.Counter(); miss=0
        for r in rows:
            told=r["told"]; miss+=len(r["missing"])
            for t in told:
                if t["kind"]=="mod-append-asked": asked[phase(told,t["order"])]+=1
                if t["kind"]=="mod-append-answered": ans[phase(told,t["order"])+(" waits" if t.get("waits") else "")+(" DENY" if t.get("deny") else "")]+=1
                if t["kind"]=="mod-row-stands": stands[(t.get("isArray"),str(t.get("after"))[:60],str(t.get("error"))[:60])]+=1
                if t["kind"]=="mod-submit-answered": drops["drop: "+str(t["answer"].get("drop"))]+=1
                if t["kind"]=="mod-submit-threw": drops["threw "+t["error"][:60]]+=1
                if t["kind"]=="mod-sent": sent[t["event"]]+=1
        print("==",run,f.split("/")[-2],"rounds",len(rows),"missing",miss)
        print(" append asked in:",dict(asked)); print(" append answered in:",dict(ans)); print(" rowStands:",dict(stands)); print(" submit:",dict(drops)); print(" sent:",dict(sent))
