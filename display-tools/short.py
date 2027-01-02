import sys,json
t=open(sys.argv[1]).read().split("DIFFERS ")[1:]
for b in t:
    name=b.split("\n")[0]; md=b.split("  md     ")[1].split("\n")[0]; go=b.split("  go     ")[1].split("\n")[0]; ed=b.split("  editor ")[1].split("\n")[0]
    def words(s):
        try: n=json.loads(s)
        except Exception: return s[:120]
        def w(n):
            if n["type"]=="text": return n["text"]+("".join("^"+m["type"][0] for m in n.get("marks",[])))
            a=n.get("attrs",{}); k=",".join(f"{x}={a[x]}" for x in a if x not in("spread","marker"))
            return n["type"][:9]+("{"+k+"}" if k else "")+"("+" ".join(w(c) for c in n.get("content",[]))+")"
        return " ".join(w(c) for c in n.get("content",[]))
    print("##",name,"\n md",md[:150],"\n go",words(go)[:210],"\n ed",words(ed)[:210])
