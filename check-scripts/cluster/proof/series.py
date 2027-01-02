# series.py <dir> [series|trial]: the result of c-changes, old page ("before") against new page ("after")
import glob,json,os,statistics as st,sys
d=sys.argv[1]; case=sys.argv[2] if len(sys.argv)>2 else "series"
LASTS=int(os.environ.get("PROOF_LASTS","3")); MISSED=30000; SIXTY=20000; AGENT=90000
pct=lambda v,p: sorted(v)[min(len(v)-1,int(len(v)*p))]
runs={b:[(int(f.rsplit("-",1)[1][:-5]),json.load(open(f))) for f in sorted(glob.glob(f"{d}/{case}-{b}-*.json"))] for b in ("before","after")}
T={}; whole=True
for b,rs in runs.items():
    t=T[b]={"all":[],"sixty":[],"name":[],"gone":[],"apart":[],"ten":[]}
    for n,x in rs:
        L=x.get("lasts") or ([x["last"]] if "last" in x else [])
        lack=[p for p in ("stream","agent","sixty") if p not in x]+([] if len(L)>=LASTS else [f"last ten {len(L)} of {LASTS}"])
        if lack or x.get("failures"): whole=False; print(f"{b} {n}: INCOMPLETE, no {lack}, failures {x.get('failures')}")
        marks=x.get("stream",{}).get("marks",[])+[m for l in L for m in l["marks"]]
        ms=[m["ms"] if m["ms"]>=0 else MISSED for m in marks]; missed=[(m["kind"],m["key"],"below "+m["after"] if m.get("after") else "",(m.get("found") or {}).get("rows") if isinstance(m.get("found"),dict) else m.get("found")) for m in marks if m["ms"]<0]
        errors=x.get("stream",{}).get("errors",[])+[e for l in L for e in l["errors"]]
        t["all"]+=ms; t["ten"]+=[m["ms"] if m["ms"]>=0 else MISSED for l in L for m in l["marks"]]
        s=[v if v>=0 else SIXTY for v in x.get("sixty",{}).get("visible",[])]; t["sixty"]+=s
        a=x.get("agent",{}); 
        for k,key in (("name","nameMs"),("gone","notRunningMs")):
            if a: t[k].append(a[key] if a[key]>=0 else AGENT)
        eq=[x.get("sixty",{}).get("compared",{}).get("equal")]+[l["compared"]["equal"] for l in L]
        t.setdefault("equal",[]).extend(eq); t.setdefault("missed",[]).extend(missed)
        F=[l['before'] for l in L]; t['apart'].append((n,max([MISSED if f.get('missed') else f.get('maxMs') or 0 for f in F],default=0),sum(len(f.get('missed') or []) for f in F)))
        fam=[v["ms"] for k,v in x.items() if k.startswith("family")]
        if ms: print(f"{b} {n}: changes {len(ms)} mean {st.mean(ms):.0f} median {st.median(ms):.0f} p95 {pct(ms,.95)} longest {max(ms)} | last ten longest {[l.get('maxMs') for l in L]} | missed {missed} not made {len(errors)} | 60 at once, longest {max(s) if s else '-'} | agent: name {a.get('nameMs')}, not running {a.get('notRunningMs')} | family {fam} | equal to a fresh load {eq}, {[l.get('comparedMsAfterWhole') for l in L]} ms after the whole read, {[l.get('wholeReadsBetween') for l in L]} more between | of 30 starts left {[l.get('budgetBefore') for l in L]} before the whole read of each round and {[l.get('budget') for l in L]} after it, {[l.get('startedMsAfterDue') for l in L]} ms after the two minutes | uncounted before them: {[f.get('changes') for f in F]} changes, longest {[f.get('maxMs') for f in F]}")
o,n=T["before"],T["after"]
if not (o["all"] and n["all"]): sys.exit("no pair of runs yet")
ok=True
def rule(name,a,b,margin):
    global ok
    good=b-a<=margin; ok&=good
    print(f"{'PASS' if good else 'FAIL'} {name}: old {a:.0f} ms, new {b:.0f} ms, {b-a:+.0f} ms (at most {margin:+d})")
print(f"## {len(runs['before'])} old and {len(runs['after'])} new runs")
rule("mean over all changes",st.mean(o["all"]),st.mean(n["all"]),250)
rule("longest change",max(o["all"]),max(n["all"]),2000)
if o["sixty"] and n["sixty"]: rule("60 at once, longest",max(o["sixty"]),max(n["sixty"]),2000)
if o["name"] and n["name"]:
    rule("end of the agent, its name goes, longest",max(o["name"]),max(n["name"]),2000)
    rule(f"end of the agent, 'not running', longest ({AGENT} = not within {AGENT//1000} s)",max(o["gone"]),max(n["gone"]),2000)
good=all(n["equal"]) and not n["missed"]; ok&=good
print("PASS" if good else "FAIL","new table equal to a fresh load after the 60 and after the last ten, and no change missed:",n["equal"],n["missed"],"| old:",o["equal"],o["missed"])
limit=max(o["all"])+2000
for run,longest,missed in n["apart"]:
    if longest>limit: print(f"TELL THE ARCHITECT: new {run}: an uncounted title change before the whole read waited {longest} ms ({missed} not shown within {MISSED} ms), longer than the limit of {limit} ms for the longest change")
if o["ten"] and n["ten"]:
    a,b=st.mean(o["ten"]),st.mean(n["ten"])
    print(f"decides nothing: mean of the last ten alone, all rounds: old {a:.0f} ms, new {b:.0f} ms, {b-a:+.0f} ms"+(" | TELL THE ARCHITECT: more than 1 s slower" if b-a>1000 else ""))
print(f"uncounted title changes, longest of each run: old {[x[1] for x in o['apart']]} new {[x[1] for x in n['apart']]}, limit {limit} ms")
print(f"decides nothing: median old {st.median(o['all']):.0f} new {st.median(n['all']):.0f} ms, 95th percentile old {pct(o['all'],.95)} new {pct(n['all'],.95)} ms")
full=whole and len(runs["before"])==len(runs["after"])==5 and case=="series"
print("RESULT:",("PASS" if ok else "FAIL") if full else "NONE, the series is not complete")
