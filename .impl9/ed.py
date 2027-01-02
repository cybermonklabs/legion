import sys
ROOT='/legion/scratch/tmp/impl9/clone/packages/envoy/'
class F:
    def __init__(s,p,root=ROOT): s.p=root+p; s.t=open(s.p).read()
    def sub(s,a,b,n=1):
        c=s.t.count(a)
        if c!=n: raise SystemExit(f'{s.p}: {c} of {n}: {a[:90]!r}')
        s.t=s.t.replace(a,b); return s
    def cut(s,a,b,keep_end=True):
        i=s.t.index(a); j=s.t.index(b,i+len(a)); s.t=s.t[:i]+(s.t[j:] if keep_end else s.t[j+len(b):]); return s
    def save(s): open(s.p,'w').write(s.t)
