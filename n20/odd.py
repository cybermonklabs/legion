# n20/odd.py <snapshot>: each failed test whose own error lines name no expired wait, deadline or unreachable issuer
import re,sys
L=open(sys.argv[1],errors='replace').read().split('\n'); cur=None; B={}
for l in L:
    m=re.match(r'=+ Test output for (//\S+?):?$',l.strip())
    if m: cur=m[1].split('/')[-1]; B.setdefault(cur,[]); continue
    if cur and re.match(r'=+$',l.strip()): cur=None
    if cur: B[cur].append(l)
T=re.compile(r'testwait|deadline|context canceled|OIDC_ISSUER_UNAVAILABLE|timed? ?out|DATABASE_BUSY|57P01|57014|DATABASE_UNAVAILABLE|client has closed|closed pool|conn closed',re.I)
for t,b in B.items():
    name=None; E={}; first={}
    for i,l in enumerate(b):
        m=re.match(r'\s*=== (?:RUN|CONT|NAME|PAUSE)\s+(\S+)',l)
        if m: name=m[1]; continue
        m=re.match(r'\s*--- (FAIL|PASS|SKIP): (\S+) \(([\d.]+)s\)',l)
        if m:
            name=m[2]; 
            if m[1]=='FAIL': first[name]=(i,m[3])
            continue
        if re.match(r'\s+\w+\.go:\d+: ',l) and 'storetest:' not in l and "test's NATS client lines" not in l and ' is collateral' not in l and name: E.setdefault(name,[]).append(l.strip())
    odd=[]
    for n,(i,s) in first.items():
        e=E.get(n,[]); kids=[k for k in first if k.startswith(n+'/')]
        if not e and kids: continue
        if not any(T.search(x) for x in e): odd.append((n,s,e))
    print('##',t,'failed',len(first),'without an expired wait',len(odd))
    for n,s,e in odd[:40]: print('   ',n[:130],s,'|',' || '.join(x[:330] for x in e[-2:]) if e else 'NO MESSAGE')
