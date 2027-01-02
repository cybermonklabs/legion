import re,sys
L=[re.sub(r"[\x00-\x08\x0b-\x1f]","",l) for l in open(sys.argv[1],errors="replace").read().split("\n")]
cur=None; text={}; failed=set()
for l in L:
    m=re.match(r"=== (RUN|NAME|CONT|PAUSE)\s+(\S+)",l)
    if m: cur=m.group(2); continue
    m=re.match(r"\s*--- (FAIL|PASS|SKIP): (\S+)",l)
    if m:
        cur=m.group(2)
        if m.group(1)=="FAIL": failed.add(cur)
        continue
    if cur: text.setdefault(cur,[]).append(l)
known=[("fill not ended",re.compile(r"KeyFillsDone.* false|has not ended|has ended false")),("belowAComment",re.compile(r"comment_thread_follows")),("own row counted",re.compile('"0 1"'))]
parents={f for f in failed if any(g.startswith(f+"/") for g in failed)}
n={}
for f in sorted(failed-parents):
    own=[x.strip() for x in text.get(f,[]) if re.match(r"\s*\w+_test\.go:\d+:",x)]
    hit=next((k for k,r in known if any(r.search(x) and "no fill gives" not in x for x in own)),None)
    n[hit]=n.get(hit,0)+1
    if hit is None and n[None]<9: print("UNMATCHED",f[:110],[x[:300] for x in own if not re.search("solo template|storetest:|no nullable|remains complete",x)][:4])
print(n)
