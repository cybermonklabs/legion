# l24cmp.py <engine> <width> <main label> <other label>
import json,sys,collections
e,w,ma,hb=sys.argv[1:5]; a,b=[json.load(open(f'l24-{n}-{e}-{w}.json')) for n in (ma,hb)]; both=[k for k in a if k in b]
def points(k):
    o=a[k]['o']
    for n,(y0,dy,x0,dx) in {'fine':(o['t']+.5,1,o['k']-13.5,1),'coarse':(o['t']+1.5,3,o['l']+1.5,4)}.items():
        for i,(l,m) in enumerate(zip(a[k][n],b[k][n])):
            for j,(p,q) in enumerate(zip(l,m)): yield n,x0+dx*j,y0+dy*i,p,q
def under(r,x,y):
    s={q[0] for q in r['words'] if q[1]<=x<=q[3] and q[2]<=y<=q[4]}; return next((n for c,n in (('K','key'),('T','title'),('C','count'),('O','other')) if c in s),'nothing')
t=collections.defaultdict(lambda:[0,set(),collections.Counter()]); ex={}
for k in both:
    for n,x,y,p,q in points(k):
        if p!=q:
            r=t[(p,q,n)]; r[0]+=1; r[1].add(k); r[2][under(b[k],x,y)]+=1
            if (p,q)==('I','P'): ex.setdefault(k,[]).append((x,y,n))
print(f"== {e} {w} px, {ma} -> {hb}: {len(both)} rows ({len(a)} and {len(b)}); points compared {sum(1 for k in both for _ in points(k))}")
name={'I':'issue','P':'parent','.':'neither'}
bad=len(ex); print(f"   ISSUE on {ma}, PARENT on {hb}: {sum(map(len,ex.values()))} points in {bad} rows"+(''.join(f"; {n}: {t[('I','P',n)][0]} in {len(t[('I','P',n)][1])} rows, under them {dict(t[('I','P',n)][2])}" for n in ('fine','coarse') if t[('I','P',n)][0])))
for (p,q,n),r in sorted(t.items()):
    if (p,q)!=('I','P') and r[0]: print(f"   {name[p]} -> {name[q]} ({n}): {r[0]} points in {len(r[1])} rows, under them {dict(r[2])}")
d=collections.Counter(round(b[k]['at'][0]-a[k]['at'][0],2) for k in both); print("   the key's left edge, other minus main:",dict(d.most_common(6)))
for k in list(ex)[:1]: print("   e.g. parent of",b[k]['parent'],"letters: x",sorted({p[0] for p in ex[k]})," y",sorted({p[1] for p in ex[k]}),"key's left edge",a[k]['at'][0],"->",b[k]['at'][0])
area={n:collections.Counter() for n in (ma,hb)}
for n,s in ((ma,a),(hb,b)):
    for k in both:
        f=s[k]['fine']; ys=[i for i,l in enumerate(f) if 'P' in l]; xs=[j for l in f for j,c in enumerate(l) if c=='P']; area[n][(ys[0] if ys else None,ys[-1]+1 if ys else None,round(min(xs)-13.5+s[k]['o']['k']-s[k]['at'][0],1) if xs else None)]+=1
    print(f"   {n}: the parent's area (top, end, left edge against the key's own left edge): {area[n].most_common(3)}")

for n,s in ((ma,a),(hb,b)):
    runs=collections.Counter()
    for k in both:
        c=s[k]['column']; i=c.find('P'); j=c.rfind('P'); runs[(round(-3.75+.5*i-.25,2),(j-i+1)/2) if i>=0 else None]+=1
    print(f"   {n}: at the middle of the title's first line, above the key's middle: {dict(collections.Counter(s[k]['centre'] for k in both))}; all along the key's width there: {dict(sum((collections.Counter(s[k]['middle']) for k in both),collections.Counter()))}; the key's own words: {dict(sum((collections.Counter(s[k]['onKey']) for k in both),collections.Counter()))}, rows with a point of them that does not open the parent {sum(1 for k in both if set(s[k]['onKey'])!={'P'})}; the area at the key's middle (top, height in px): {runs.most_common(3)}")

sh=collections.Counter(round(b[k]['box'][0]-a[k]['box'][0],2) for k in both); print("   the title's left edge, other minus main:",dict(sh.most_common(5)),"| the title's right edge:",dict(collections.Counter(round(b[k]['box'][2]-a[k]['box'][2],2) for k in both).most_common(4)))
hit=collections.defaultdict(lambda:[0,set(),collections.Counter()])
for k in both:
    d=round(b[k]['box'][0]-a[k]['box'][0]); o=a[k]['o']
    for i,(l,m) in enumerate(zip(a[k]['fine'],b[k]['fine'])):
        for j,p in enumerate(l):
            if 0<=j+d<len(m) and p!=m[j+d]: r=hit[(p,m[j+d])]; r[0]+=1; r[1].add(k); r[2][under(b[k],o['k']-13.5+j+d,o['t']+.5+i)]+=1
n=hit[('I','P')]; print(f"   THE SAME PLACE IN THE TITLE'S WORDS: issue on {ma}, parent on {hb}: {n[0]} points in {len(n[1])} rows, under them {dict(n[2])}; the other way {hit[('P','I')][0]} points in {len(hit[('P','I')][1])} rows")
