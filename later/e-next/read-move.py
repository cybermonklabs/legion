import glob,json,sys
for run in sys.argv[1:]:
    for f in glob.glob(f"/legion/scratch/tmp/tester/cfinal/run-{run}/**/while-the-link-moves.jsonl",recursive=True):
        for l in open(f):
            r=json.loads(l); print("==",run,"held" if r["isHeld"] else "nothing held","movedAfterMs",r["movedAfterMs"],"early read",r["wasReadWithoutAResume"]); print("   sockets",[(s["afterMs"],len(s["listens"])) for s in r["sockets"]])
            if r["move"]: print("   move",{k:v for k,v in r["move"].items() if k!="listens"},len(r["move"]["listens"]))
            for m in r["messages"]: print("   ",m["words"].replace("HOST-RECORDS-","")[:26].ljust(26),"sent",m["afterMs"],"copies",m.get("copiesAfterMs"),"read",m["readAfterMs"],(m["most"]["itself"],m["most"]["quotes"]),m["conversations"],m["isDone"],m.get("refusal","")[:80])
