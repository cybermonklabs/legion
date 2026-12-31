import json,glob,os,sys
R=f"/legion/scratch/tmp/tester/cfinal/run-{sys.argv[1]}/"
root=[d for d in glob.glob(R+"*") if glob.glob(d+"/evidence/*/relay.jsonl")][0]
reqs=[q for q in (json.loads(l) for l in open(glob.glob(root+"/evidence/*/model-requests.jsonl")[0])) if "input" in q]
relay=[json.loads(l) for l in open(glob.glob(root+"/evidence/*/relay.jsonl")[0])]
def txt(m):
    c=m["content"]; return c if isinstance(c,str) else " ".join(p.get("text","") or p.get("type","") for p in c)
for f in sorted(glob.glob(root+"/evidence/**/ended-in-a-later-compaction.jsonl",recursive=True)):
    r=json.loads(open(f).readline()); w=r["words"]
    dels=[x for x in relay if x["kind"]=="delivery" and w in json.dumps(x)]; subs={x["reply"] for x in dels}; t0=dels[0]["at"]
    print("==",os.path.basename(os.path.dirname(f)),"went on",r["didTheTurnGoOn"],"done in the turn",r["doneInTheTurnMs"],"carried",r["carriedMs"],"done",r["doneMs"],"most",r["mostInOneRequest"])
    print("   file/conversation: in the call",r["inTheCall"]["inTheFile"],r["inTheCall"]["inTheConversation"],"end",r["atTheEnd"]["inTheFile"],r["atTheEnd"]["inTheConversation"],"after",r["after"]["inTheFile"],r["after"]["inTheConversation"],r["after"]["isInTheSameRequest"],"final",r["final"]["inTheFile"],r["final"]["inTheConversation"])
    print("   answers",[(x["at"]-t0,x["data"]) for x in relay if x["kind"]=="reply" and x["subject"] in subs])
    for q in reqs:
        if t0-100<q["at"]<t0+75000 and q["input"].get("tools"):
            ms=q["input"]["messages"]; last=txt(ms[-1])
            print("     request",q["at"]-t0,"HAS IT" if w in json.dumps(ms) else "-","COMPACTION" if "create a detailed summary" in last else "", "aborted" if q.get("abortedAt") else "", repr(last[-50:]))
