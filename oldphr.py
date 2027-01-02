import re,os,subprocess
t=open(os.environ["TMPDIR"]+"/ow/d45.diff").read().split("\n")
old=[l[1:] for l in t if l.startswith("-") and not l.startswith("---")]; new="\n".join(l[1:] for l in t if l.startswith("+") and not l.startswith("+++"))
ph=set()
for a in old:
    for s in re.findall(r'"((?:[^"\\]|\\.)*)"|`([^`]*)`',a):
        s=s[0] or s[1]
        for part in re.split(r"%[\w\[\]\d]*|\\n|\\\"",s):
            w=part.strip().split()
            for i in range(len(w)-3):
                g=" ".join(w[i:i+4])
                if re.search(r"session|question|human|requirement|priority|blocked|wait|settle",g,re.I) and g.lower() not in new.lower(): ph.add(g.lower())
print(len(ph),"phrases")
if not ph: raise SystemExit
files=subprocess.run("grep -rlE 'session|question|requirement|priority' internal/dispatch cmd/dispatch --include=*_test.go",shell=True,capture_output=True,text=True).stdout.split()
rx=re.compile("|".join(re.escape(p) for p in sorted(ph,key=len,reverse=True)))
n=0
for f in files:
    for i,l in enumerate(open(f,errors="replace"),1):
        if l.strip()[:2]=="//" or '"' not in l and "`" not in l: continue
        m=rx.search(l.lower())
        if m:
            n+=1
            if n<=90: print(f"{f.replace('internal/dispatch/','')}:{i}: [{m.group(0)}] {l.strip()[:150]}")
print(n)
