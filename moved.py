import subprocess,re,sys
from collections import Counter
W,O,N=sys.argv[1:4]
def git(*a): return subprocess.run(["git","-C",W,*a],capture_output=True,text=True,errors="replace").stdout
def tree(c):
    out={}
    for l in git("ls-tree","-r",c,"--","packages/envoy/internal/dispatch/api").splitlines():
        m,p=l.split("\t"); 
        if p.endswith(".go") and not p.endswith("_test.go") and "/apitest/" not in p and "/tests/" not in p: out[p]=m.split()[2]
    return out
def norm(l):
    l=re.sub(r"\bcore\.","",l); l=re.sub(r"//.*","",l); l=re.sub(r"[A-Za-z_]\w*",lambda m:m.group(0).lower(),l); return re.sub(r"\s+","",l)
def blobs(ids):
    p=subprocess.run(["git","-C",W,"cat-file","--batch"],input=("\n".join(ids)+"\n").encode(),capture_output=True).stdout; out={};i=0
    while i<len(p):
        j=p.index(b"\n",i); h,_,n=p[i:j].split(); n=int(n); out[h.decode()]=p[j+1:j+1+n].decode(errors="replace"); i=j+1+n+1
    return out
a,b=tree(O),tree(N); A=blobs(sorted(set(a.values()))); B=blobs(sorted(set(b.values())))
ca=Counter(norm(l) for p in a for l in A[a[p]].splitlines()); cb=Counter(norm(l) for p in b for l in B[b[p]].splitlines())
want=re.compile(r"deliver|interrupt|attempt|message|v2_threads|withdraw|relay|going_agent|write_recip|system_message")
print("files",len(a),len(b))
for side,t,X,mine,other in(("GONE",a,A,ca,cb),("NEW",b,B,cb,ca)):
    for p in sorted(t):
        base=p.split("/api/")[1]
        if not want.search(base) or re.search(r"live_hub|delivery_rank|delivery-rank|measures|pipeline|testhooks|capability|settings_delivery",base): continue
        hit=[(i+1,l) for i,l in enumerate(X[t[p]].splitlines()) if len(norm(l))>6 and other[norm(l)]==0]
        if hit:
            print(f"== {side} {base} ({len(hit)})")
            for i,l in hit[:26]: print(f"  {i}: {l.strip()[:170]}")
