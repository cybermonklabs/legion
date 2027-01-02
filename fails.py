import re,sys
L=open(sys.argv[1],errors='replace').read().replace(chr(0x16),'').split('\n')
seen=set(); target='?'
for i,l in enumerate(L):
    t=re.match(r'=+ Test output for (\S+):',l)
    if t: target=t.group(1).split(':')[-1]
    m=re.match(r'\s*--- FAIL: (Test\S+) \((\S+)\)',l)
    if not m or '/' in m.group(1) or (target,m.group(1)) in seen: continue
    seen.add((target,m.group(1)))
    near=[(j,L[j]) for j in range(max(0,i-250),i) if re.match(r'\s+\w+_test\.go:\d+: |panic|\s+testwait: .*give-up',L[j]) and '"level"' not in L[j] and not re.search(r'answered /healthz|OBSERVED|stand-in answered|github stand-in',L[j])]
    print('##',target,i+1,m.group(1),m.group(2))
    for j,h in near[-3:]: print('     ',j+1,h.strip()[:380])
