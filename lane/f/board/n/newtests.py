"""newtests.py <base> <head>: the Go and bun test names that head has and base lacks, the ones that go, and the tests of both whose body changed."""
import re,subprocess,sys
R='/legion/scratch/tmp/i10462/jr.git'; base,head=sys.argv[1:]
def g(*a): return subprocess.run(['git','-C',R,*a],capture_output=True,check=True).stdout.decode(errors='replace')
f=g('diff-tree','-r','-z','--raw','--no-renames',base,head).split('\0')
old,new={},{}
def bodies(t):
    out={}
    for m in re.finditer(r'^func (Test\w+)\(t \*testing\.T\) \{\n(.*?)^\}\n',t,re.S|re.M): out[m[1]]=m[2]
    return out
n=0
for i in range(0,len(f)-1,2):
    p=f[i+1]; _,_,a,b,_=f[i].split(); n+=1
    if not p.endswith('_test.go'): continue
    if set(a)!={'0'}: old.update({k:(p,v) for k,v in bodies(g('cat-file','blob',a)).items()})
    if set(b)!={'0'}: new.update({k:(p,v) for k,v in bodies(g('cat-file','blob',b)).items()})
print(n,'files changed')
print('NEW'); [print(' ',k,new[k][0].split('/')[-1]) for k in sorted(new) if k not in old]
print('GONE'); [print(' ',k,old[k][0].split('/')[-1]) for k in sorted(old) if k not in new]
print('CHANGED'); [print(' ',k,new[k][0].split('/')[-1]) for k in sorted(new) if k in old and old[k][1]!=new[k][1]]
