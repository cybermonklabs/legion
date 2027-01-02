import re,sys
cur=None; out={}
for l in open(sys.argv[1],errors='replace'):
    m=re.match(r'=+ Test output for (//\S+?):?$',l.strip())
    if m: cur=m[1].split('/')[-1]; out.setdefault(cur,[]); continue
    if cur and re.match(r'=+$',l.strip()): cur=None
    if cur: out[cur].append(l.rstrip('\n'))
for t,L in out.items():
    f=[i for i,l in enumerate(L) if re.match(r'\s*--- FAIL',l)]
    if not f: continue
    top=[L[i].strip() for i in f if not L[i].startswith(' ')]
    print('##',t,len(L),'lines,',len(top),'failed:',', '.join(x.split()[2]+x.split()[3] for x in top[:5]))
    err=[l.strip() for l in L if re.search(r'_test\.go:\d+: |panic:|fatal|testserver.*\.go:\d+: |storetest.*\.go:\d+: ',l) and not re.search(r'cloned from|covered by',l)]
    seen=[]
    for e in err:
        k=re.sub(r'[0-9a-f]{8,}|\d+','N',e)[:140]
        if k not in seen: seen.append(k); print('    ',e[:330])
        if len(seen)>=5: break
