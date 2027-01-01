import re,sys
for f in sys.argv[1:]:
    cur=None; d={}
    for l in open(f,errors="replace"):
        m=re.search(r'ORDERS SET (.*)',l)
        if m: cur=m[1].strip(); d.setdefault(cur,[]); continue
        if 'so far' in l: continue
        m=re.search(r'([\d,]+) states',l)
        if m and cur is not None:
            o=re.search(r'([\d.]+e\+?\d+|\d[\d,]*) orders',l)
            d[cur].append((int(m[1].replace(",","")),float(o[1].replace(",","")) if o else 0,l.strip()))
    for k,v in d.items():
        if v: print(f,"|",k,"|",len(v),"settings",sum(x[0] for x in v),"states %.2g orders"%sum(x[1] for x in v))
