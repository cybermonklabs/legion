# join-with7.py <my join> <#20221's join>: joins both, solves the two files of the store, prints the commit
import os,re,subprocess,sys,time
A,B=sys.argv[1:3]; W=os.environ["LEGION_WORKSPACE"]; X=os.environ["TMPDIR"]+"/af60"; S="packages/envoy/internal/dispatch/store/"
env=dict(os.environ,GIT_INDEX_FILE=X+"/index.with7")
def git(*a,data=None,ok=(0,)):
    for n in range(4):
        r=subprocess.run(["git","-C",W,*a],input=data,capture_output=True,env=env)
        if r.returncode in ok: return r.stdout
        if r.returncode!=-9: break
        time.sleep(4)
    sys.exit(f"git {a[:2]}: {r.returncode} {r.stderr.decode()[-400:]}")
L=git("merge-tree","--write-tree","--name-only","--no-messages",A,B,ok=(0,1)).decode().split("\n"); T=L[0]; files=[f for f in L[1:] if f]
rx=re.compile(r"<<<<<<< [^\n]*\n(.*?)=======\n(.*?)>>>>>>> [^\n]*\n",re.S)
name=lambda l:re.match(r'\t"([a-z_]+)":',l)[1]
def classes(m):
    a,b=m[1].splitlines(True),m[2].splitlines(True); keep=[l for l in b if name(l)!="merge_bot_tree_checks"]
    assert len(b)-len(keep)==1 and [name(l) for l in keep]==[name(l) for l in a]
    assert [l.replace("OfRepository: true","Parents: from{repositoryOf}") for l in keep]==a; return "".join(keep)
ENTRY='\t"github_read_claims": {Class: RowSecurityServer, Holds: "a repository", Surface: "content", Activated: true},\n'
def dropped(m):
    assert "github_read_claims" in m[1] and "github_read_claims" not in m[2] and "var droppedTables" not in m[2],m[0][:600]; return m[2]
def add_entry(u):
    head="var droppedTables = RowSecurityList{\n"; assert u.count(head)==1 and "github_read_claims" not in u
    i=u.index(head)+len(head); j=u.index("\n}",i)+1; rows=u[i:j].splitlines(True); assert all(re.match(r'\t"[a-z_]+": ',l) for l in rows),rows
    print("dropped tables:",sorted([name(l) for l in rows]+["github_read_claims"])); return u[:i]+"".join(sorted(rows+[ENTRY],key=name))+u[j:]
solve={S+"row_security_classes.go":classes,S+"row_security_migrations.go":dropped}
if set(files)!=set(solve): sys.exit(f"other conflicts: {files}")
if os.path.exists(X+"/index.with7"): os.remove(X+"/index.with7")
git("read-tree",T)
for f,fn in solve.items():
    t=git("show",f"{T}:{f}").decode(); u,n=rx.subn(fn,t); assert n==1 and "<<<<<<<" not in u,(f,n)
    if f.endswith("row_security_classes.go"): u=add_entry(u)
    else: assert "droppedTables = " not in u and "github_read_claims" not in u
    g=subprocess.run(["gofmt"],input=u.encode(),capture_output=True); assert g.returncode==0,g.stderr; print(f.split("/")[-1],"solved; gofmt changes it:",g.stdout.decode()!=u)
    h=git("hash-object","-w","--stdin",data=g.stdout).decode().strip(); git("update-index","--cacheinfo",f"100644,{h},{f}")
N=git("write-tree").decode().strip()
msg="scratch: ask-forms joined with the chain on the train's group g0102-5b, not for merge\n\nThe chain lands first. Two files of the store: its rows with OfRepository, without\nmerge_bot_tree_checks, and github_read_claims in its list of dropped tables.\n\nOmp-Session: 01a2d449-073a-732f-86fd-939d2c936588\nLegion-Role: implementer\n"
C=git("commit-tree",N,"-p",A,"-p",B,"-F","-",data=msg.encode()).decode().strip(); open(X+"/join7-commit","w").write(C+"\n"); print("join",C)
mig=sorted(os.path.basename(x) for x in git("ls-tree","--name-only",f"{C}:{S}migrations").decode().split("\n") if x.endswith(".up.sql")); num=[m.split("_")[0] for m in mig]
print("equal numbers",[a for a,b in zip(num,num[1:]) if a==b]); print("over the chain:",git("diff","--shortstat",B,C).decode().strip())
