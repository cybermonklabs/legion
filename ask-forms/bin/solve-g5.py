import os,re,sys
W=sys.argv[1]; S="packages/envoy/internal/dispatch/store/"
new={"20270102053417":"20270102104001","20270102053418":"20270102104002","20270102053419":"20270102104003"}
rd=lambda p:open(os.path.join(W,p),encoding="utf-8").read()
def wr(p,t): open(os.path.join(W,p),"w",encoding="utf-8").write(t)
rx=re.compile(r"<<<<<<< [^\n]*\n(.*?)=======\n(.*?)>>>>>>> [^\n]*\n",re.S)
def solve(p,f):
    t,n=rx.subn(lambda m:f(m[1],m[2]),rd(p)); assert n==1 and "<<<<<<<" not in t,(p,n); wr(p,t); print("solved",p)
def deletes(a,b):
    keep=[l for l in b.splitlines(True) if not l.startswith("registry-legacy-process-identity\t")]
    assert len(keep)==len(b.splitlines())-1; print("  kept line same on both sides:",keep==a.splitlines(True)); return "".join(keep)
solve("packages/dispatch/e2e/acceptance/root-deletes.txt",deletes)
def dropped(a,b):
    e={}
    for l in (a+b).splitlines():
        m=re.match(r'\t"([a-z_]+)":\s+(\{.*\},)$',l); assert m,l
        assert e.get(m[1],m[2])==m[2],l; e[m[1]]=m[2]
    w=max(map(len,e)); return "".join('\t"%s":%s %s\n'%(k," "*(w-len(k)),e[k]) for k in sorted(e))
solve(S+"row_security_migrations.go",dropped)
def rel(a,b):
    t=b.replace('"merge_bot_tree_checks", ',""); assert t!=b and "merge_window_code_owners" not in t; return t
solve(S+"row_security_relationships.go",rel)
for r,_,fs in os.walk(W):
    for f in fs:
        p=os.path.join(r,f); t=open(p,encoding="utf-8").read(); u=t
        for a,b in new.items(): u=u.replace(a,b)
        if u!=t: open(p,"w",encoding="utf-8").write(u); print("renumbered",os.path.relpath(p,W),sum(t.count(a) for a in new))
        g=f
        for a,b in new.items(): g=g.replace(a,b)
        if g!=f: os.rename(p,os.path.join(r,g)); print("renamed",g)
        if re.search(r"^(<<<<<<<|>>>>>>>) ",u,re.M): print("MARKER LEFT",p)
