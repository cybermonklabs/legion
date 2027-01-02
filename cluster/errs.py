import re,sys,collections
t=open(sys.argv[1],'rb').read().decode(errors='replace')
drop=re.compile(sys.argv[2]) if len(sys.argv)>2 and sys.argv[2] else None
for l in re.findall(r'(?m)^//\S+ +(?:FAILED|TIMEOUT|NO STATUS|FAILED TO BUILD).*|^Executed.*|^ERROR.*',t): print(l[:200])
for p in re.split(r'(?m)^={10,} Test output for ',t)[1:]:
    q=re.sub('[\x0e\x0f\x16]','',p); name=p.split('\n',1)[0].rstrip(':')
    fails=re.findall(r'(?m)^ *--- FAIL: (\S+)',q)
    print('#####',name.split('/')[-1],'FAIL lines',len(fails),'| collateral',len(re.findall('collateral',q)),'| races',q.count('WARNING: DATA RACE'),'| timeout','panic: test timed out' in q)
    seen=set()
    for e in re.findall('\x0f(.*?)\x0e',p,re.S):
        if re.search('testwait:|collateral|storetest.go|server.go:369|holds no row|route_callers_test.go:62|relay_clock|walked|modules_testhooks.go:197',e) or drop and drop.search(e): continue
        k=re.sub(r'\d+','N',e)[:110]
        if k in seen: continue
        seen.add(k)
        if len(seen)<12: print('  *',e.strip()[:420].replace('\n','\n      '))
    for m in re.finditer(r'(?m)^.*(refusal\(s\) written with a code|; cap \d+ s|is not declared).*$',q):
        print('  !',m.group(0)[:300])
