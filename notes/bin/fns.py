import subprocess,sys,re
g=['git','--git-dir='+sys.argv[1]]
S='packages/envoy/internal/dispatch/store/migrations/'
def files(c):
    o=subprocess.check_output(g+['ls-tree','-r',c,S]).decode()
    r={}
    for l in o.splitlines():
        m,p=l.split('\t'); n=p.split('/')[-1]
        if n.endswith('.up.sql') and n>='20270101140000': r[n]=m.split()[2]
    return r
def read(shas):
    p=subprocess.run(g+['cat-file','--batch'],input='\n'.join(shas).encode()+b'\n',stdout=subprocess.PIPE).stdout
    out={};i=0
    for s in shas:
        e=p.index(b'\n',i); n=int(p[i:e].split()[2]); out[s]=p[e+1:e+1+n].decode(); i=e+2+n
    return out
a,b=files(sys.argv[2]),files(sys.argv[3]); t=read(sorted(set(a.values())|set(b.values())))
w={}
for who,d in (('mine',a),('main',b)):
    for n in sorted(d):
        if who=='mine' and n in b: continue
        x=t[d[n]]; f=sorted(set(re.findall(r'(?i)create (?:or replace )?function (?:if not exists )?(?:public\.)?([a-z_0-9]+)',x)))
        o=sorted(set(re.findall(r'(?im)^\s*((?:drop|alter|create) (?:table|trigger|index|policy|view)[^\n;(]*)',x)))
        print(who,n,len(x),'functions:',f,'| other:',[q[:80] for q in o][:12]); 
        for k in f: w.setdefault(k,[]).append(n)
print('\nwritten by more than one:'); 
for k,v in sorted(w.items()):
    if len(v)>1: print('  ',k,v)
dead=sys.argv[4].split(',')
print('\nmain files that name a dropped table:')
for n in sorted(b):
    for q in dead:
        if re.search(r'\b'+q+r'\b',t[b[n]]): print('  ',n,q)
