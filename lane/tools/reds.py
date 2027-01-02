import re,sys
for f in sys.argv[1:]:
    s=re.sub(r"\x1b\[[0-9;]*[A-Za-z]|[\x0e\x0f\x16]","",open(f,errors="replace").read())
    failed=sorted(set(re.findall(r"^FAIL: (//\S+)",s,re.M)))
    print("##",f.split("/")[-1],len(failed),"failed")
    secs={}
    for m in re.finditer(r"==================== Test output for (//\S+?):?\n(.*?)\n={60,}",s,re.S): secs[m.group(1)]=m.group(2).split("\n")
    for l in failed:
        t=secs.get(l)
        if t is None: print("=",l,"(no output)"); continue
        fails=[i for i,x in enumerate(t) if re.match(r"\s*(--- FAIL|panic:|✘|✗|\(fail\))|.*(WARNING: DATA RACE)",x)]
        print("=",l)
        for i in fails[:5]:
            print("   ",t[i].strip()[:170])
            k=0
            # go: error lines precede the FAIL line
            for x in t[max(0,i-4000):i][::-1]:
                if re.match(r"\s*=== |\s*--- ",x): break
                m=re.match(r"\s+(\S+_test\.go:\d+: .*)",x)
                if m and not re.search(r"stand-in answered 404|answered /healthz|the daemon's log|MEASURED",x):
                    k+=1; last=m.group(1)
                    print("       ",last[:240])
                    if k>=3: break
        e=[x for x in t if re.match(r"\s*(Error:|error:|expect\()",x)]
        for x in e[:3]: print("       ",x.strip()[:240])
        for x in t:
            if re.search(r"; cap \d+ s",x): print("    OVER ITS TIME CAP",x.strip()[:260])
