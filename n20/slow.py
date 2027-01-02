import re,sys
cur=None; out={}
for l in open(sys.argv[1],errors='replace'):
    m=re.match(r'=+ Test output for (//\S+?):?$',l.strip())
    if m: cur=m[1].split('/')[-1]; out.setdefault(cur,[]); continue
    if cur and re.match(r'=+$',l.strip()): cur=None
    if cur: out[cur].append(l.rstrip('\n'))
for t,L in out.items():
    top=[re.match(r'--- (PASS|FAIL): (\S+) \(([\d.]+)s\)',l) for l in L]; top=[m for m in top if m]
    if not any(m[1]=='FAIL' for m in top): continue
    ts=[m[1] for l in L for m in [re.match(r'(?:\d{4}/\d\d/\d\d )?(\d\d:\d\d:\d\d)',l)] if m]
    print('##',t,'from',ts[0] if ts else '?','to',max(ts) if ts else '?','pass',sum(m[1]=='PASS' for m in top),'fail',sum(m[1]=='FAIL' for m in top))
    for m in sorted(top,key=lambda m:-float(m[3]))[:4]: print('    slowest',m[1],m[2],m[3])
    f=next(i for i,l in enumerate(L) if re.match(r'\s*--- FAIL',l))
    ff=[l.strip() for l in L if re.search(r'gave up|deadline|time limit|timed out|panic',l)][:3]
    for l in ff: print('      ',l[:300])
