import json,sys,glob
for run in sys.argv[1:]:
    for f in sorted(glob.glob(f"/legion/scratch/tmp/tester/cfinal/run-{run}/**/before-the-step.jsonl",recursive=True)):
        for l in open(f):
            r=json.loads(l)
            if not r["name"].endswith("from-agent"): continue
            t=sorted(r["told"],key=lambda x:x.get("when",x["at"])); card=r["name"]
            isc=lambda s:(card+"-") in s and not any((card+x) in s for x in("-ahead","-busy","-prompt"))
            row=None; ap=None
            for i,x in enumerate(t):
                if x["kind"]=="mod-append-asked" and isc(x["text"]): ap=i
                if ap is not None and row is None and x["kind"]=="mod-append-answered" and i>ap: row=x.get("uuid")
            out=[]
            if ap is None: out.append("no append")
            else:
                for x in t[ap:]:
                    k=x["kind"]
                    if k=="mod-step-begins": out.append("step%s"%x["index"])
                    elif k=="mod-row-stands": out.append(("CARD" if x["uuid"]==row else "other")+"-stands:%s/%s"%(x.get("isArray"),x.get("after")))
                    elif k=="mod-sent": out.append(x["event"])
                    elif k=="mod-turn-complete": out.append("end")
                    elif k=="mod-submit-asked": out.append("SUBMIT" )
            print(run,f.split("/")[-2][-5:],f'{card:45}',"ok   " if r["isCarried"] else "STUCK"," ".join(out)[:200])
