import re,sys,glob,os
L=sys.argv[1]; dep={}
for p in glob.glob(L+"/host-records*.ts"):
    s=open(p).read(); f=os.path.basename(p)[:-3]; dep[f]=set()
    for m in re.finditer(r'^import\s+(type\s+)?([^;]*?)\s*from "\./([^"]+)";',s,re.M|re.S):
        if m[1]: continue
        n=[x.strip() for x in m[2].strip("{} \n").split(",") if x.strip()]
        if n and all(x.startswith("type ") for x in n): continue
        dep[f].add(m[3])
def reach(a):
    seen=set(); st=[a]
    while st:
        for d in dep.get(st.pop(),()):
            if d not in seen: seen.add(d); st.append(d)
    return seen
r={f:reach(f) for f in dep}
print("in a cycle:",sorted(f for f in dep if f in r[f]))
print("review-cases reaches scenarios:", "host-records-scenarios" in r["host-records-codex-review-cases"])
