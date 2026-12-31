import json,sys,glob
def val(y): return str(y.get("below")) if y.get("isList") else "NOT-A-LIST "+str(y.get("raw") or y.get("error") or y.get("below"))
for run in sys.argv[1:]:
    for f in sorted(glob.glob(f"/legion/scratch/tmp/tester/cfinal/run-{run}/**/before-the-step.jsonl",recursive=True)):
        print("==",run,f.split("/")[-2])
        for l in open(f):
            r=json.loads(l); name=r["name"]
            state="refused" if "isCarried" not in r else ("came" if r["isCarried"] else "STUCK")
            t=r["told"]
            ids=[x["uuid"] for x in t if x["kind"]=="line" and x.get("door")=="note"]
            out=[]
            for x in t:
                if x["kind"]!="turn-end-rows": continue
                rows=x["rows"]; resp=[y for y in rows if y["door"]=="response"]
                cards=[y for y in rows if y["door"]=="note" and y["uuid"] in ids]
                if cards: out.append("cards "+",".join(val(y)+("/names" if y.get("namesTheAnswer") else ("/no-name" if "namesTheAnswer" in y else "")) for y in cards)+f" answer {val(resp[-1]) if resp else '-'}")
            if ids or state!="came": print(f"  {name:48}{state:8}"," | ".join(out)[:230])
