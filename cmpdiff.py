import re,sys
def rd(p):
    out={};cur=None
    for l in open(p,errors="replace"):
        if l.startswith("diff --git "): cur=l.split(" b/",1)[1].strip(); out[cur]=[]
        elif re.match(r"(\+\+\+|---) ",l) or cur is None: continue
        elif l[0] in "+-": out[cur].append(l)
    return out
a,b=rd(sys.argv[1]),rd(sys.argv[2])
print("files",len(a),len(b),"only one side",sorted(set(a)^set(b)))
for f in sorted(a):
    if f in b and a[f]!=b[f]:
        x,y=set(a[f]),set(b[f]); print("DIFFERS",f,"lost",len(x-y),"new",len(y-x)); [print("   -|",l.rstrip()[:170]) for l in sorted(x-y)[:6]]; [print("   +|",l.rstrip()[:170]) for l in sorted(y-x)[:6]]
