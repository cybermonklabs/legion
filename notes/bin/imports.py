import re,sys
for p in sys.argv[1:]:
    t=open(p).read(); m=re.search(r'import \((.*?)\n\)',t,re.S); body=t[m.end():] if m else t
    names={}
    for l in (m[1].splitlines() if m else []):
        q=re.search(r'(?:(\w+) )?"([^"]+)"',l)
        if q: names[q[1] or re.sub(r'^v\d+$','',q[2].split('/')[-1]) or q[2].split('/')[-2]]=q[2]
    unused=[n for n in names if not re.search(r'\b'+re.escape(n)+r'\.',body)]
    std=['maps','slices','strings','fmt','time','context','regexp','testing','pgx','strconv','cmp','errors']
    missing=[n for n in std if re.search(r'(?<![\w.])'+n+r'\.[A-Z]',body) and n not in names]
    print(p.split('/')[-1],'unused',unused,'missing',missing)
