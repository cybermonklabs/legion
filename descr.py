import json,os,re,subprocess,sys
GD="/legion/repos/github.com/cybermonklabs/legion/.git"; C=sys.argv[1]; pat=re.compile(sys.argv[2],re.I)
S="packages/contracts/schemas/"
ls=subprocess.run(["git","--git-dir="+GD,"ls-tree","-r",C,"--"]+[S+"dispatch-openapi"+x+"/paths" for x in ("","-v2")],capture_output=True).stdout.decode().split("\n")
fs=[(l.split()[2],l.split("\t")[1]) for l in ls if l]
p=subprocess.run(["git","--git-dir="+GD,"cat-file","--batch"],input="".join(h+"\n" for h,_ in fs).encode(),capture_output=True).stdout
i=0; seen={}
def walk(o,path):
    if isinstance(o,dict):
        for k,v in o.items():
            if k in("description","summary") and isinstance(v,str): yield path+"."+k,v
            else: yield from walk(v,path+"."+k)
    elif isinstance(o,list):
        for n,v in enumerate(o): yield from walk(v,f"{path}[{n}]")
for h,f in fs:
    e=p.index(b"\n",i); n=int(p[i:e].split()[2]); t=p[e+1:e+1+n].decode(); i=e+2+n
    for w,d in walk(json.loads(t),""):
        seen.setdefault(d,(f.replace(S,""),w))
print("strings",len(seen),"files",len(fs))
hit=[(a,d) for d,a in seen.items() if pat.search(d)]
print("with a word",len(hit))
json.dump([[a[0],a[1],d] for a,d in hit],open(os.environ["TMPDIR"]+"/ow/descr.json","w"))
