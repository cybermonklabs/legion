import json,subprocess,re,collections
G="/legion/repos/github.com/cybermonklabs/legion"
def git(*a): return subprocess.run(["git","-C",G,*a],capture_output=True,text=True,errors='replace').stdout
P,M,B,T=[open(f"/legion/scratch/tmp/m18/{x}").read().strip() for x in ("ours","main","base","tree")]
R=json.load(open("removed.json"))
deleted=set(git("diff","--name-only","--diff-filter=D",B,P,"--","packages/envoy").splitlines())
lists=git("ls-tree","-r","--name-only",T,"--","packages/envoy").splitlines()
go=[f for f in lists if f.endswith(".go") and f not in deleted]
def run(side,files):
    names=[n for n in R[side]]
    pat=r'\b('+'|'.join(map(re.escape,sorted(names)))+r')\b'
    hits=collections.defaultdict(list)
    for i in range(0,len(files),500):
        for l in git("grep","-nP",pat,T,"--",*files[i:i+500]).splitlines():
            _,f,n,t=l.split(":",3)
            code=t.split("//")[0]
            for m in set(re.findall(pat,code)): hits[m].append((f,n,t.strip()[:150]))
    for n in sorted(hits):
        h=hits[n]
        src={x.rsplit('/',1)[0] for x in R[side][n]}
        q=[x for x in h if (x[0].rsplit('/',1)[0] in src) or re.search(r'\b\w+\.'+n+r'\b',x[2])]
        if not q or len(h)>150: continue
        if any(re.search(r'^\s*(func (\([^)]*\) )?|type |var |const )?'+n+r'\b\s*(\(|=|struct|interface|[\w\[\]\*\.]+\s*[=`]|[\w\[\]\*\.]+$)',x[2]) for x in h): continue
        print(n,"| removed from",sorted(R[side][n])[0].replace("packages/envoy/",""),"|",len(h))
        for f,l,t in q[:4]: print("     ",f.replace("packages/envoy/",""),l,t)
changed=[f for f in git("diff","--name-only","--diff-filter=AM",B,P,"--","packages/envoy").splitlines() if f in set(go)]
print("#### removed by us, used anywhere in the merged tree"); run("ours",go)
print("#### removed by main, used in our changed files"); run("main",changed)
