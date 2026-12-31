import json,sys,glob,os
root=sys.argv[1]
relay=[json.loads(l) for l in open(glob.glob(root+"/evidence/*/relay.jsonl")[0])]
reqs=[json.loads(l) for l in open(glob.glob(root+"/evidence/*/model-requests.jsonl")[0])]
for f in sorted(glob.glob(root+"/evidence/**/ended-before-any-answer.jsonl",recursive=True)):
    r=json.loads(open(f).readline()); w=r["words"]; print("==",os.path.basename(os.path.dirname(f)))
    dels=[x for x in relay if x.get("kind")=="delivery" and w in json.dumps(x)]
    t0=dels[0]["at"] if dels else 0
    for x in dels: print("  delivery",x["at"]-t0,x["session"][:8],{k:v for k,v in x.items() if k in("subject","reply","sequence","redelivered","seq")})
    subs={x.get("reply") for x in dels}|{x.get("ack") for x in dels}
    for x in relay:
        if x.get("kind") in("answer","reply","ack","term") : 
            if any(s and s in json.dumps(x) for s in subs): print("  ",x["kind"],x["at"]-t0,x.get("data"))
    for q in reqs:
        ms=json.dumps(q.get("input",q).get("messages",""))
        if w in ms:
            last=q["input"]["messages"][-1]; c=last["content"]; t=c if isinstance(c,str) else " ".join(p.get("text","") for p in c)
            print("  request",q["at"]-t0,"aborted" if q.get("abortedAt") else "", "COMPACTION" if "compact" in t.lower()[:3000] and "summary" in t.lower() else "turn", repr(t[-90:]))
    for k in("beforeTheEnd","afterTheEnd","typed","after","afterTheRestart","final"):
        v=r.get(k); 
        if v: print("  ",k,{a:b for a,b in v.items() if a in("inTheFile","inTheConversation","wasInComposer","didThePromptCarryIt","isInTheSameRequest")})
