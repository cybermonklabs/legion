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
    relay=[r for r in rows(ev+"/relay.jsonl") if r.get("kind")=="delivery"]
    wakes=[ms(r["timestamp"]) for r in tr if r.get("type")=="user" and "claude-envoy plugin sent a message" in json.dumps(r["message"]["content"])]
    for h in held:
        t=ms(h["timestamp"]); txt="".join(h["attachment"].get("heldContent") or [])
        hs=[(k,x) for k,x in hand.items() if k and k in txt]
        last=None
        for k,x in hs:
            r=x.get("recordedAt")
            if last is None or r>last[1]: last=(k,r)
        real=[r["at"] for r in req if r["input"].get("tools")]
        eid=re.search(r"\bid: ([0-9a-f-]{36})",txt)
        dl=[r["at"]-t for r in relay if eid and eid.group(1) in r["data"] and r["at"]<=t+5]
        near=[x for x in real if abs(x-t)<900]
        print(os.path.basename(d)[:26],ev.split("/")[-4][:22] if False else ev.split("/")[0]+"/"+ev.split("/")[1][:12],"row",t%1000000,"delivered",dl[-1:],"handOver",(last[1]-t) if last else None,"requests",[x-t for x in near],"wakes",[x-t for x in wakes if abs(x-t)<900])
