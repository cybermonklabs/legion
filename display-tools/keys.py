import json,sys,collections
c=collections.Counter()
def walk(n,kind):
    for k,v in (n.get("attrs") or {}).items():
        c[(kind,n["type"],k, "null" if v is None else ("uuid" if k=="blockId" and len(str(v))==36 else ("empty" if v=="" else "value")))]+=1
    for x in n.get("content") or []: walk(x,kind)
for line in open(sys.argv[1]):
    r=json.loads(line); walk(r["tree"],r["kind"])
for k,v in sorted(c.items()):
    if k[2]=="blockId" or k[0].startswith("version"): print(*k,v)
