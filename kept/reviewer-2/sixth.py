import sys,re,collections
def load(f):
    d={}
    for l in open(f):
        p=[x.strip() for x in l.rstrip('\n').split(' | ')]
        if not p[0].startswith('X '): continue
        d[p[0][2:]]=p[1:]
    return d
def short(p):
    e=p[0]; s=p[1]; c=p[2]; b=p[3]
    m=re.search(r'phase=(\S+) status=(\S+) shown=(\S*) stop=(\S*) gen=(\d+) slot=(\w+)',e)
    r=re.search(r'readmitted=(\d+)',s)
    ends=re.search(r'ENDS (.*?) START',e).group(1)
    bad='' if b=='broken=[] failing=[]' else ' BROKEN '+re.sub(r'[0-9a-f-]{36}','U',b)[:330]
    return f"{ends} {m.group(1)}/{m.group(2)} shown={m.group(3)} stop={m.group(4)} g{m.group(5)} slot={m.group(6)[0]} {c.replace('checks ','chk ')}{bad}"
a=load(sys.argv[1])
if len(sys.argv)==2:
    g=collections.defaultdict(lambda: collections.defaultdict(list))
    for k,p in a.items():
        sh,rest=k.split(', ',1); h,o=rest.split(', ',1)
        g[h][short(p)].append(sh[0]+':'+o)
    for h in g:
        print('##',h)
        for s,o in g[h].items(): print('  ',len(o),s,'' if len(o)==14 else '<'+'; '.join(o)+'>')
else:
    b=load(sys.argv[2]); n=0
    for k in a:
        x,y=short(b[k]) if k in b else 'none',short(a[k])
        if x!=y: n+=1; print(k,'\n   was',x,'\n   now',y)
    print(n,'of',len(a),'differ')
