import re,sys
L=open(sys.argv[1],errors="replace").read().split("\n")
seen=set()
for i,l in enumerate(L):
    m=re.match(r"^( *)--- FAIL: (\S+)",l)
    if not m: continue
    key=m.group(2)
    if key in seen: continue
    seen.add(key)
    print("##",key[:160])
    # messages: lines after with deeper indentation
    for s in L[i+1:i+14]:
        if re.match(r"^ *--- (FAIL|PASS|SKIP)|^(===|FAIL|ok|PASS)",s): break
        if "storetest:" in s: continue
        print("   ",s.strip()[:330])
print(len(seen))
