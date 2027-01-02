import re,sys,collections
def load(f):
    d={}
    for l in open(f):
        if ' | ' in l:
            k,v=l.rstrip('\n').split(' | ',1); d[k]=v
    return d
def short(v):
    if v.startswith('ENDS'):
        g=re.search(r'ENDS (\w+) START "([^"]*)"',v); st=re.search(r'stop=(\S*) gen=(\d+) slot=(\w+) failing="([^"]*)"',v)
        return f"{g[1]}{'' if g[2] in ('starts','') else ' NO START'} stop={st[1][-3:]} slot={st[3]} {st[4][:60]}"
    if v.startswith('no record'): return 'no record'
    g=dict(re.findall(r'(\w+)=("[^"]*"|\S+)',v)); return f"tree={g['tree'][-3:]} stop={g['stoppedBy'].strip(chr(34))[-3:]} phase={g['phase']} slot={g['slot']}"
n,o=load(sys.argv[1]),load(sys.argv[2])
for t in 'VW':
    print('=====',t)
    for k in sorted(n):
        if k[0]==t: print('*' if short(n[k])!=short(o[k]) else ' ',k[2:],'| now',short(n[k]),'| #17956',short(o[k]))
print('===== U')
c=collections.defaultdict(list)
for k in n:
    if k[0]=='U':
        p=k[2:].split(', '); order=p[-1]; last=p[-2]; second=p[-3]; stop=p[-4]; todo=', '.join(p[2:-4])
        c[(stop,last,short(n[k]),short(o[k]))].append((order,todo,second,p[1]))
for (s,l,a,b),ks in sorted(c.items()):
    print('*' if a!=b else ' ',s,'|',l,'last | now',a,'| #17956',b if a!=b else 'same','|',len(ks),dict(collections.Counter(x[0] for x in ks)), dict(collections.Counter(x[2] for x in ks)) if a!=b else '')
