import sys,re,collections
def load(f):
    d={}
    for l in open(f,errors='replace'):
        l=l.strip()
        if ' | ' not in l or l[:2] not in ('M ','N ','O ','P ','R '): continue
        k,v=l.split(' | ',1)
        k=re.sub(r' \{.*\}$','',k) if l[0]=='R' else k
        o=re.search(r'\{(.*)\}',l.split(' | ')[0])
        v=re.sub(r'(cursor|stopSeq|readmitted)=\d+ ?','',v)
        d[k]=(v+(' {'+o[1]+'}' if o else '')).strip()
    return d
n,o=load(sys.argv[1]),load(sys.argv[2])
which=sys.argv[3]; only=len(sys.argv)<5
c=collections.OrderedDict()
for k in sorted(set(n)|set(o)):
    if k[0]!=which: continue
    a,b=n.get(k,'-'),o.get(k,'-')
    if only and a==b: continue
    c.setdefault((a,b),[]).append(k)
tot=sum(1 for k in set(n)|set(o) if k[0]==which)
print(which,'rows',tot,'differ',sum(1 for k in set(n)|set(o) if k[0]==which and n.get(k)!=o.get(k)))
for (a,b),ks in c.items():
    print('\nNEW',a[:330]); print('OLD',b[:330]); print('  ',len(ks))
    for k in ks[:int(sys.argv[5]) if len(sys.argv)>5 else 12]: print('   ',k)
