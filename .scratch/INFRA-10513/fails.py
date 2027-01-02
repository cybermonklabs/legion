import re,sys
L=[l.replace("\x16","") for l in open(sys.argv[1],errors="replace").read().split("\n")]
w=int(sys.argv[2]); cur=None; text={}; failed=[]
for l in L:
    m=re.match(r"=== (RUN|NAME|CONT|PAUSE)\s+(\S+)",l)
    if m:
        cur=m.group(2); continue
    m=re.match(r"\s*--- FAIL: (\S+)",l)
    if m:
        if m.group(1) not in failed: failed.append(m.group(1))
        cur=m.group(1); continue
    if re.match(r"\s*--- ",l): continue
    if cur: text.setdefault(cur,[]).append(l)
for f in failed:
    out=[l for l in text.get(f,[]) if l.strip() and not re.search(r"solo template|storetest: |evidence |SMALL AND|Error Trace|^FAIL|^PASS",l)]
    if any(g!=f and g.startswith(f+"/") for g in failed) and not out: continue
    print("##",f); print("\n".join("   "+x.strip()[:w] for x in out[:7]))
