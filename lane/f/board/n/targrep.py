import sys,tarfile,re
p,rx,*names=sys.argv[1:]
r=re.compile(rx)
with tarfile.open(p,'r|gz') as t:
    for m in t:
        n=m.name.split('/',1)[-1]
        if n in names:
            L=t.extractfile(m).read().decode('utf8','replace').splitlines()
            for i,l in enumerate(L):
                if r.search(l):
                    print('==',n,i+1)
                    for x in L[max(0,i-6):i+5]: print('   ',x[:220])
