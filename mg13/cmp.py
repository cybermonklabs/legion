# mg13/cmp.py <a.diff> <b.diff>: the files whose added and removed lines differ between two diffs, with the lines
import sys,collections
def rd(p):
    d=collections.defaultdict(list); f=None
    for l in open(p,errors='replace'):
        if l.startswith('diff --git '): f=l.rstrip().split(' b/')[-1]; hdr=True
        elif l.startswith('@@'): hdr=False
        elif not hdr and l[:1] in '+-': d[f].append(l.rstrip('\n'))
    return d
a,b=rd(sys.argv[1]),rd(sys.argv[2])
for f in sorted(set(a)|set(b)):
    if sorted(a[f])!=sorted(b[f]):
        x=collections.Counter(a[f]); y=collections.Counter(b[f]); print('##',f)
        for l in list((x-y).elements())[:14]: print('   old',l[:170])
        for l in list((y-x).elements())[:14]: print('   new',l[:170])
