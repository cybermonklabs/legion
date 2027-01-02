import subprocess,os,re,sys,collections
GD="/legion/repos/github.com/cybermonklabs/legion/.git"; B,J,M=sys.argv[1:4]
def git(*a): return subprocess.run(["git","--git-dir="+GD,*a],capture_output=True).stdout.decode("utf8","replace")
ex=[":!*.png",":!*changes/unreleased*",":!*_generated.go",":!docs/site/src/content/docs/*/reference/*",":!*shard-weights.json",":!*.webm",":!*.mp4",":!*.cast"]
def hunks(a,b):
    f=None;m=[];p=[]
    for l in git("diff","-U0","--no-renames",a,b,"--",".",*ex).split("\n"):
        if l.startswith("diff --git"):
            if m or p: yield f,m,p
            m,p=[],[]; f=l.split(" b/")[-1]
        elif l.startswith("@@"):
            if m or p: yield f,m,p
            m,p=[],[]
        elif l.startswith("---") or l.startswith("+++"): continue
        elif l.startswith("-"): m.append(l[1:])
        elif l.startswith("+"): p.append(l[1:])
    if m or p: yield f,m,p
mp=collections.defaultdict(set)
for f,m,p in hunks(B,J):
    if len(m)==len(p):
        for a,b in zip(m,p):
            if a.strip()!=b.strip() and len(a.strip())>14: mp[a.strip()].add((b.strip(),f))
    else:
        for a in m:
            if len(a.strip())>24: mp[a.strip()].add((None,f))
n=0
for f,m,p in hunks(B,M):
    for l in p:
        s=l.strip()
        if s in mp:
            n+=1
            r=mp[s]; print(f"{f}\n   - {s[:230]}"); 
            for b,g in list(r)[:2]: print(f"   + {(b or '(hunk) ')[:230]}   [{g.split('/')[-1] if g!=f else 'same file'}]")
print(n)
