import re,sys
s=open(sys.argv[1]).read()
out=[];side=0;n=0
for l in s.splitlines(True):
    if l.startswith("<<<<<<< "): side=1;n+=1;continue
    if side and l.startswith("======="): continue
    if side and l.startswith(">>>>>>> "): side=0;continue
    out.append(l)
assert n==1,n
open(sys.argv[2],"w").write("".join(out))
