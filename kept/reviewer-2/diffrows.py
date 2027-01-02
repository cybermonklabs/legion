import sys,re,collections
src=open("sixth.py").read().split("a=load")[0]
exec(src)
a=load(sys.argv[1]); b=load(sys.argv[2])
key=lambda p: re.sub(r' BROKEN.*',' FAILS',short(p))
d=collections.defaultdict(list)
for k in a:
    if k not in b: print('missing in control',k); continue
    if key(a[k])!=key(b[k]):
        s,h,o=k.split(', ',2); d[(h,s,key(b[k]),key(a[k]))].append(o)
for (h,s,w,n),o in sorted(d.items()): print(h,'|',s,'|',len(o),'; '.join(o),'\n   was',w,'\n   now',n)
print(sum(map(len,d.values())),'of',len(a),'differ; failing now',sum('FAILS' in key(p) for p in a.values()),'failing in control',sum('FAILS' in key(p) for p in b.values()))
