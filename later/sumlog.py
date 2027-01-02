import re,sys,collections
c=collections.OrderedDict()
for l in open(sys.argv[1],errors='replace'):
    t=(re.search(r'(\d\d:\d\d:\d\d)',l) or [None,''])[1]
    k=re.sub(r'[0-9a-f]{8}-[0-9a-f-]{27}|[0-9a-f]{32}|\d{4}-\d\d-\d\dT[0-9:.]+(Z|\+00:00)?|\b\d+(ms|s|m)?\b','#',l.strip())[:int(sys.argv[2])]
    c.setdefault(k,[0,t,t]); c[k][0]+=1; c[k][2]=t
for k,(n,a,b) in list(c.items())[:40]: print(n,a,b,k)
