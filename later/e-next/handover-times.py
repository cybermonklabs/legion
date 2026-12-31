import json,sys,glob,os,re,datetime,collections
def ms(s): return int(datetime.datetime.fromisoformat(s.replace("Z","+00:00")).timestamp()*1000)
def rows(p):
    out=[]
    for l in open(p,errors="replace"):
        try: out.append(json.loads(l))
        except Exception: pass
    return out
tot=collections.Counter()
for d in sys.argv[1:]:
    ev=re.sub(r"/claude/upgrade/.*","",d)
    req=[r for r in rows(ev+"/model-requests.jsonl") if "input" in r]
    tr=rows(d+"/final-transcript.jsonl"); rec=rows(d+"/final-records.jsonl")
    hand={}
    for r in rec:
        for x in (r.get("records") or [r]):
            if x.get("kind")=="hand-over": hand.setdefault((x["payload"]["identity"].get("eventId") or x["payload"]["identity"].get("person",{}).get("id")),x)
    held=[r for r in tr if r.get("type")=="attachment" and r["attachment"].get("rowUuid") and not r["attachment"]["content"]]
    wakes=[ms(r["timestamp"]) for r in tr if r.get("type")=="user" and "claude-envoy plugin sent a message" in json.dumps(r["message"]["content"])]
    for h in held:
        t=ms(h["timestamp"]); txt="".join(h["attachment"].get("heldContent") or [])
        m=re.search(r"HOST-RECORDS-[\w-]+",txt)
        if not m: continue
        w=m.group(0)
        got=[r["at"] for r in req if (r["input"].get("tools")) and w in json.dumps(r["input"]["messages"])]
        before=[r["at"] for r in req if r["at"]<=t and r["input"].get("tools")]
        print(os.path.basename(d)[:26],ev.split("/")[-3][:22],w[-40:-28],"heldRow",t%1000000,"lastRequestBefore",(before[-1]-t) if before else None,"firstRequestWithIt",(min(got)-t) if got else None,"wakePrompt",[x-t for x in wakes if abs(x-t)<700])
