# carry-g5b.py <joined commit> <old group> <new group> <head> <name of the new group>: carries the join onto the new group, prints the commit
import os,re,subprocess,sys,time
J,OG,NG,H,name=sys.argv[1:6]
W=os.environ["LEGION_WORKSPACE"]; X=os.environ["TMPDIR"]+"/af60"; S="packages/envoy/internal/dispatch/store/"
env=dict(os.environ,GIT_INDEX_FILE=X+"/index.carry")
def git(*a,data=None,ok=(0,)):
    for n in range(4):
        r=subprocess.run(["git","-C",W,*a],input=data,capture_output=True,env=env)
        if r.returncode in ok: return r.returncode,r.stdout
        if r.returncode!=-9: break
        time.sleep(4)
    sys.exit(f"git {a[:2]}: {r.returncode} {r.stderr.decode()[-400:]}")
code,out=git("merge-tree","--write-tree","--name-only","--no-messages","--merge-base="+OG,J,NG,ok=(0,1))
L=out.decode().split("\n"); T=L[0]; files=[f for f in L[1:] if f]
print("merged tree",T,"conflicts",files)
rx=re.compile(r"<<<<<<< [^\n]*\n(.*?)=======\n(.*?)>>>>>>> [^\n]*\n",re.S)
both={S+"migration_locks_test.go":"\t\t},\n",S+"testdata/lock_form_migrations.txt":""}
unknown=[f for f in files if f not in both]
if unknown: sys.exit("solve by hand: "+" ".join(unknown))
if os.path.exists(X+"/index.carry"): os.remove(X+"/index.carry")
git("read-tree",T)
for f in files:
    t=git("show",f"{T}:{f}")[1].decode(); u,n=rx.subn(lambda m:m[2]+both[f]+m[1],t)
    if n!=1 or "<<<<<<<" in u or "20270102104" not in u: sys.exit(f"{f}: {n} conflicts, not as expected")
    h=git("hash-object","-w","--stdin",data=u.encode())[1].decode().strip()
    git("update-index","--cacheinfo",f"100644,{h},{f}"); print("solved",f)
R=X+"/join/ne"; E=["packages/envoy/internal/dispatch/refs/node_edges.go","packages/envoy/internal/dispatch/refs/graph.go",S+"storetest/trigger_function_indexes_test.go"]
for f in E: os.makedirs(os.path.dirname(R+"/"+f),exist_ok=True); open(R+"/"+f,"wb").write(git("show",f"{T}:{f}")[1])
r=subprocess.run([sys.executable,"-I",X+"/bin/node-edges.py",R],capture_output=True,text=True); print(r.stdout.strip(),r.stderr[-600:])
if r.returncode: sys.exit("a file of the group is not as expected")
for f in E:
    h=git("hash-object","-w","--no-filters",R+"/"+f)[1].decode().strip(); git("update-index","--cacheinfo",f"100644,{h},{f}")
N=git("write-tree")[1].decode().strip()
msg=f"scratch: ask-forms joined with the train's group {name}, not for merge\n\nCarried from {J[:10]} by the difference between the two groups.\n\nOmp-Session: 01a2d449-073a-732f-86fd-939d2c936588\nLegion-Role: implementer\n"
C=git("commit-tree",N,"-p",H,"-p",NG,"-F","-",data=msg.encode())[1].decode().strip()
open(X+"/join-commit","w").write(C+"\n"); print("join",C)
mig=sorted(os.path.basename(x) for x in git("ls-tree","--name-only",f"{C}:{S}migrations")[1].decode().split("\n") if x.endswith(".up.sql"))
num=[m.split("_")[0] for m in mig]; print("last migrations",mig[-4:]); print("equal numbers",sorted({a for a,b in zip(num,num[1:]) if a==b}))
print("asks-arms left:",[l.split(":",1)[1] for l in git("grep","-l","asks-arms",C,"--","packages/dispatch/e2e/acceptance/root-deletes.txt","packages/envoy/internal","packages/envoy/cmd",ok=(0,1))[1].decode().split("\n") if l])
print("join against group:",git("diff","--shortstat",NG,C)[1].decode().strip())
