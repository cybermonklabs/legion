import json,sys,glob,os
def walk(v):
    if isinstance(v,dict):
        yield v
        for x in v.values(): yield from walk(x)
    elif isinstance(v,list):
        for x in v: yield from walk(x)
for d in sys.argv[1:]:
    print("==",os.path.basename(d))
    for name in ("stop-answered-while-picture-held","after-image-open","after-restart-and-replay","retry-after-replay"):
        fs=glob.glob(d+"/evidence/*/pi/stop/own-picture-stop/"+name+".json")
        if not fs: continue
        s=json.load(open(fs[0])); print(name, {k:(type(v).__name__,len(v) if hasattr(v,'__len__') else v) for k,v in s.items() if k in("rows","requests","companions","kept","ran")})
        for c in s.get("companions") or s.get("kept") or []:
            rows=c.get("rows",[])
            print("   ",c.get("kind"),"rows",len(rows))
            for r in rows:
                e=r.get("entry",r)
                det=[x.get("handOver") for x in walk(r) if "handOver" in x]
                print("       ",{"ts":e.get("timestamp"),"type":e.get("type"),"role":e.get("role"),"custom":e.get("customType"),"handOver":det,"card":r.get("card"),"line":r.get("line"),"id":e.get("id")}, json.dumps(e)[:0])
