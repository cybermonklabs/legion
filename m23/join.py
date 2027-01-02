import re
d='/legion/scratch/tmp/m23/s/'
pat=re.compile(r'<<<<<<< refs/impl8/cand\n(.*?)=======\n(.*?)>>>>>>> refs/impl8/train\n',re.S)
def solve(f,fn):
    t=open(d+f).read(); n=len(pat.findall(t)); assert n==1,(f,n)
    t=pat.sub(lambda m: fn(m[1],m[2]),t); assert '<<<<<<<' not in t; open(d+f,'w').write(t)
def build(a,b):
    assert a=='' and b.count('\n')==2; return ''.join(l for l in b.splitlines(True) if 'owed_blocks.go' in l)
def once(a,b):
    la,lb=a.splitlines(True),b.splitlines(True); assert len(lb)==1 and len(la)==3; return lb[0]+''.join(la[1:])
def leases(a,b):
    i=b.index('//   - refs-forms-one-source:'); return b[:i]+a
solve('BUILD.bazel',build); solve('migrations_written_once_test.go',once); solve('pool_leases.go',leases)
