import re,sys
txt=open(sys.argv[1],errors='replace').read().replace('\x16','').split('\n')
limit=int(sys.argv[2]) if len(sys.argv)>2 else 12
skip=sys.argv[3] if len(sys.argv)>3 else None
idx=[i for i,l in enumerate(txt) if 'Test output for //' in l]+[len(txt)]
for a,b in zip(idx,idx[1:]):
    seg=txt[a:b]; name=re.search(r'for (//\S+)',seg[0]).group(1)
    if skip and re.search(skip,name): continue
    print('\n#####',name)
    failed=[m.group(1) for l in seg for m in [re.match(r'\s*--- FAIL: (\S+)',l)] if m]
    notes={}; cur=None
    for l in seg:
        m=re.match(r'=== (?:NAME|RUN|CONT)\s+(\S+)',l)
        if m: cur=m.group(1); continue
        if l.startswith('=== ') or re.match(r'\s*--- ',l): cur=None; continue
        if cur in failed and re.match(r'\s+\S',l) and not re.search('storetest|clickhouse|route_callers_test.go:62|sends judged|^ *time=',l): notes.setdefault(cur,[]).append(l)
    for f in dict.fromkeys(failed):
        print('--- FAIL',f)
        for l in notes.get(f,[])[:limit]: print('   ',l.strip()[:1200])
        if len(notes.get(f,[]))>limit: print('    …',len(notes[f]),'lines')
