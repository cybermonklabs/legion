import os,re,subprocess
R=os.environ["TMPDIR"]+"/ow/"; GD="/legion/repos/github.com/cybermonklabs/legion/.git"
T=open(R+"tree43").read().strip()
fs=[l.rsplit(" in ",1)[1].strip() for l in open(R+"c43d.txt") if l.startswith("CONFLICT (content)")]
fs=[f for f in fs if not f.endswith(".png")]
p=subprocess.run(["git","--git-dir="+GD,"cat-file","--batch"],input="".join(f"{T}:{f}\n" for f in fs).encode(),capture_output=True).stdout
os.makedirs(R+"c43",exist_ok=True); i=0
for f in fs:
    e=p.index(b"\n",i); n=int(p[i:e].split()[2]); t=p[e+1:e+1+n].decode(); i=e+2+n
    out=[];on=False;h=0
    for k,l in enumerate(t.split("\n"),1):
        if l.startswith("<<<<<<< "): on=True;h+=1
        if on: out.append(f"{k}: {l}")
        if l.startswith(">>>>>>> "): on=False; out.append("--")
    open(R+"c43/"+f.replace("/","_"),"w").write("\n".join(out)+"\n")
    print(h,len(out),f)
