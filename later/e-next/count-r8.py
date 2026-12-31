import json,glob,sys,collections
rows=collections.OrderedDict(); runs=sys.argv[1:]
for run in runs:
    n=0
    for v in glob.glob(f"/legion/scratch/tmp/tester/cfinal/run-{run}/tester-*/**/verdicts.jsonl",recursive=True):
        d_=v.split("/"); line=[p for p in d_ if p.startswith("tester-")][-1][7:]
        inv={}
        try: inv=json.load(open(v.replace("verdicts.jsonl","invocation.json")))
        except Exception: pass
        env=inv.get("environment") or inv.get("env") or {}
        for l in open(v):
            x=json.loads(l); n+=1
            store=("sql" if "sql" in line else "file") if x["host"]=="pi" else ""
            rows.setdefault((x["host"],store,x["case"]+"/"+x["name"]),[]).append((run,line,x.get("verdict") or "?",str(x.get("reason") or "")[:110]))
    print(run,"rows",n)
c=collections.Counter(); bad=[]
for k,v in rows.items():
    last=[x for x in v]; ok=any(x[2]=="pass" for x in last); c[(k[0],"pass" if ok else "none")]+=1
    if not ok: bad.append((k,last))
print(dict(c)); 
print("never green:"); 
for k,v in sorted(bad): print(" ",k,[(x[0],x[1],x[2]) for x in v][:4],v[-1][3])
print("green and also not green:")
for k,v in sorted(rows.items()):
    if any(x[2]=="pass" for x in v) and any(x[2]!="pass" for x in v): print("  "," ".join(k),"|",", ".join(f"{x[0][-5:]}:{x[1]}={x[2]}" for x in v if x[2]!="pass")[:200],"| green in",", ".join(sorted({x[0][-5:] for x in v if x[2]=="pass"})))
