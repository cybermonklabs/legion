import re,sys,pathlib
for f in sys.argv[1:]:
    t=pathlib.Path(f).read_text(); m=re.search(r'import \((.*?)\n\)',t,re.S)
    if not m: continue
    body=t[m.end():]; names=set()
    for l in m.group(1).splitlines():
        k=re.match(r'\s*(?:([\w.]+)\s+)?"([^"]+)"',l)
        if not k: continue
        n=k.group(1) or re.sub(r'^v\d+$','',k.group(2).split('/')[-1]) or k.group(2).split('/')[-2]
        if n in('_','.'): continue
        names.add(n)
        if not re.search(r'\b'+re.escape(n)+r'\.',body): print(f,'UNUSED',n)
    std='bytes cmp context errors fmt io maps os reflect slices sort strconv strings sync time json http url regexp testing pgx refs docs store model facts testwait storetest duty apitest pmdoc text'.split()
    for n in std:
        if n not in names and re.search(r'(?<![\w.")])'+n+r'\.[A-Z]\w*',re.sub(r'`[^`]*`|"[^"\n]*"|//[^\n]*','',body)): print(f,'MISSING?',n)
