import re,sys
R={}
for f in sys.argv[1:]:
    cur=None
    for l in open(f,errors="replace"):
        m=re.search(r'ORDERS SET (.*)',l)
        if m:
            d=dict(re.findall(r'ORDER_(\w+)=(\d+)',m[1])); cur=" ".join(f"{k}{d.get(k)}" for k in("TURNS","EVENTS","FAILS")); continue
        m=re.search(r'ORDERS (RESULT|COUNT) (.*?): (\d+) (states|orders)(.*)',l)
        if m:
            r=R.setdefault((cur,m[2]),{}); r[m[4]]=int(m[3])
            if m[1]=="RESULT": r["f"]=re.search(r'faults (.*)',m[5])[1][:600]; r["else"]=re.search(r'(\d+) of them led',m[5])[1]; r["file"]=f
T={}
for (c,n),r in R.items():
    print(c,"|",n,"|",r.get("states"),"states","%.2g"%r.get("orders",0),"orders",r.get("else"),"elsewhere",r.get("f"),r.get("file"))
    t=T.setdefault(c,[0,0,0,0]); t[0]+=1; t[1]+=r.get("states",0); t[2]+=r.get("orders",0); t[3]+=r.get("f")!="map[]"
for c,t in T.items(): print("TOTAL",c,t[0],"settings",t[1],"states","%.2g"%t[2],"orders",t[3],"with faults")
