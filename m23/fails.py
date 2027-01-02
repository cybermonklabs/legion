import re,sys
L=[l.replace('\x16','').lstrip('\ufeff') for l in open(sys.argv[1],errors='replace').read().split('\n')]
S=[i for i,l in enumerate(L) if re.match(r'(FAIL|TIMEOUT): //',l)]
for s in S:
    e=next((i for i in range(s+3,len(L)) if re.match(r'={60,}$',L[i])),len(L)); b=L[s:e]
    print('#####',re.sub(r' \(see.*','',L[s])[:150],'| lines',len(b),'| passed',sum('--- PASS' in l for l in b))
    for i,l in enumerate(b):
        if re.search(r'--- FAIL',l):
            print('   ',l.strip()[:160])
            for k in b[i+1:i+14]:
                if re.search(r'cloned from|solo template|phase=|--- |=== ',k): continue
                if k.strip(): print('        ',k.strip()[:520])
    if 'e2e' in L[s]:
        for l in b:
            if re.search(r'^\s*\d+\) |Error: |Expected|Received|Timeout|timed out|✘|unexpected|flaky|did not run|^\s+\d+ failed',l): print('   ',l.strip()[:260])
