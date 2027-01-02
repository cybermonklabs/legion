import subprocess,re,collections
G="/legion/repos/github.com/cybermonklabs/legion"
def git(*a): return subprocess.run(["git","-C",G,*a],capture_output=True,text=True,errors='replace').stdout
P,M,B,T=[open(f"/legion/scratch/tmp/m18/{x}").read().strip() for x in ("ours","main","base","tree")]
decl=re.compile(r'^(?:func (?:\([^)]*\) )?(\w+)|type (\w+)|(?:var|const) (\w+)|\t(\w+)(?:,\s*\w+)*\s+(?:=|[\w\[\]\*\.]+\s*(?:=|$|`)))')
def removed(a,b):
    out=collections.defaultdict(set); add=set(); f=None
    for l in git("diff","-U0",a,b,"--","packages/envoy/**/*.go","packages/envoy/*.go").splitlines():
        if l.startswith("--- "): f=l[6:]
        elif l.startswith("-") and not l.startswith("---"):
            m=decl.match(l[1:]); n=m and next((g for g in m.groups() if g),None)
            if n and len(n)>3: out[n].add(f)
        elif l.startswith("+") and not l.startswith("+++"):
            m=decl.match(l[1:]); n=m and next((g for g in m.groups() if g),None)
            if n: add.add(n)
    return {n:f for n,f in out.items() if n not in add}
import json
ro=removed(B,P); rm=removed(B,M)
print("removed by us",len(ro),"by main",len(rm))
json.dump({"ours":{k:sorted(v) for k,v in ro.items()},"main":{k:sorted(v) for k,v in rm.items()}},open("/legion/scratch/tmp/m18/removed.json","w"))
def uses(names,tree,files):
    hits=collections.defaultdict(list)
    names=sorted(names)
    if not files: return hits
    pat=r'\b('+'|'.join(map(re.escape,names))+r')\b'
    for i in range(0,len(files),400):
        for l in git("grep","-nP",pat,tree,"--",*files[i:i+400]).splitlines():
            _,f,n,t=l.split(":",3)
            for m in re.finditer(pat,t): hits[m[1]].append((f,n,t.strip()[:150]))
    return hits
cm=[f for f in git("diff","--name-only","--diff-filter=AM",B,M,"--","packages/envoy").splitlines() if f.endswith(".go")]
co=[f for f in git("diff","--name-only","--diff-filter=AM",B,P,"--","packages/envoy").splitlines() if f.endswith(".go")]
print("go files: main",len(cm),"ours",len(co))
print("#### names we removed, still used in files that main changed")
for n,h in sorted(uses(ro,T,cm).items()):
    print(n,sorted(ro[n])[0].split('/')[-1],len(h)); [print("    ",f.replace("packages/envoy/",""),l,t) for f,l,t in h[:3]]
print("#### names main removed, still used in files that we changed")
for n,h in sorted(uses(rm,T,co).items()):
    print(n,sorted(rm[n])[0].split('/')[-1],len(h)); [print("    ",f.replace("packages/envoy/",""),l,t) for f,l,t in h[:3]]
