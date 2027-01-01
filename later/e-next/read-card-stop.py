import json,sys,glob,os,re
F="/legion/scratch/tmp/tester/cfinal/"
def text(c):
    if isinstance(c,str): return c
    return " ".join(p.get("text","") if p.get("type")=="text" else "<"+str(p.get("type"))+">" for p in c if isinstance(p,dict))
def frame(x):
    d=x.get("data",x.get("frame"))
    try: d=json.loads(d) if isinstance(d,str) else d
    except Exception: pass
    if not isinstance(d,dict): return str(d)[:80]
    keep={k:d[k] for k in ("type","kind","state","running","turn_id","turnId","outcome","withdrawn","event") if k in d}
    return json.dumps(keep)[:150]
for run in sys.argv[1:]:
  for top in sorted(glob.glob(F+f"run-{run}/tester-*/evidence/*meets-a-card*")):
    print("=====",run,top.split("/")[-3])
    R=[json.loads(l) for l in open(top+"/relay.jsonl") if l.strip()]
    M=[json.loads(l) for l in open(top+"/model-requests.jsonl") if l.strip()]
    for p in glob.glob(top+"/**/stop-meets-a-card.jsonl",recursive=True):
      for l in open(p):
        s=json.loads(l); w=s["words"]
        sess=next((x.get("session") for x in R if x.get("kind")=="delivery" and w in str(x.get("data"))),None)
        stops=[x for x in R if x.get("kind")=="http" and str(x.get("path","")).endswith("interrupts") and sess and sess in x["path"]]
        card=next((x["at"] for x in R if x.get("kind")=="delivery" and w in str(x.get("data"))),None)
        print("--",s["storage"],s["then"],"| stopped",json.dumps(s["stopped"])[:230],"| toldAfter",s["toldAfterMs"],"| http answers of Stops",[(round((x["at"]-card)/1000,2),x.get("status")) for x in stops])
        end=s["at"]; ev=[]
        for x in M:
            if card-20000<=x["at"]<=end:
                ms=x["input"].get("messages",[]); last=[m for m in ms if m.get("role")=="user"][-1:]; lt=text(last[0]["content"]) if last else ""
                if "stop-busy" in lt or w in json.dumps(ms): ev.append((x["at"],"model request: last user message has busy=%s card=%s, roles %s"%("stop-busy" in lt,w in lt,"".join(m["role"][0] for m in ms)[-8:])))
        for x in R:
            if x.get("kind")=="host-frame" and card-3000<=x["at"]<=card+75000 and (x.get("session")==sess or sess in json.dumps(x)[:400]):
                f=frame(x)
                if re.search(r"turn|interrupt|stop",f): ev.append((x["at"],"frame "+f))
        for x in stops: ev.append((x["at"],"STOP answered by Dispatch %s"%x.get("status")))
        for at,e in sorted(ev)[:26]: print("   %8.2f  %s"%((at-card)/1000,e[:230]))
    v=open(top+"/verdicts.jsonl").read().strip(); print("verdict:",re.sub(r'.*?"(verdict|reason)"','"\\1"',v,count=1)[:600])
