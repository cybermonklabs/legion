import os,re,subprocess,sys
G="/legion/repos/github.com/cybermonklabs/legion/.git"; R=os.environ["TMPDIR"]+"/ow/"
mine,theirs=sys.argv[1:3]
env=dict(os.environ,GIT_DIR=G,GIT_INDEX_FILE=R+"j36.index")
def git(*a,inp=None,ok=(0,)):
    r=subprocess.run(["git",*a],env=env,input=inp,capture_output=True); assert r.returncode in ok,r.stderr; return r.stdout
res=git("merge-tree","--write-tree",mine,theirs,ok=(0,1)).decode(); T=res.splitlines()[0]
conf=sorted({l.split(" in ")[-1] for l in res.splitlines() if l.startswith("CONFLICT")})
git("read-tree",T)
W="packages/dispatch/web/src/"
I="packages/daemon/internal/prompts/roles/"
S={"packages/envoy-client/src/dispatch-commands/merge-bot-shadow.ts":[('} from "@legion/contracts/dispatch-api-internal";\n','} from "@legion/contracts/dispatch-api-internal";\nimport { DISPATCH_NAMES } from "@legion/contracts/dispatch-names";\n')],
"packages/envoy/internal/dispatch/api/issues/node_state.go":[]}
CLEAN={}
text=[p for p in conf if not p.endswith(".png")]
assert set(text)==set(S),(set(text)^set(S))
for p in conf:
    if p.endswith(".png"):
        m,_,b=git("ls-tree",theirs,"--",p).decode().split("\t")[0].split(); git("update-index","--cacheinfo",f"{m},{b},{p}"); continue
    print("conflict",p)
    t=git("show",f"{T}:{p}").decode()
    t=re.sub(r"^<<<<<<< [^\n]*\n(?:.*?)^=======\n(.*?)^>>>>>>> [^\n]*\n",r"\1",t,flags=re.S|re.M); assert "<<<<<<<" not in t
    for a,b,*n in S[p]:
        assert t.count(a)==(n[0] if n else 1),(p,t.count(a),a); t=t.replace(a,b)
    b=git("hash-object","-w","--stdin",inp=t.encode()).decode().strip(); git("update-index","--cacheinfo",f"100644,{b},{p}")
for p,rs in CLEAN.items():
    t=git("show",f"{T}:{p}").decode()
    for a,b in rs:
        assert t.count(a)==1,(p,t.count(a),a); t=t.replace(a,b)
    b=git("hash-object","-w","--stdin",inp=t.encode()).decode().strip(); git("update-index","--cacheinfo",f"100644,{b},{p}")
p="packages/envoy/internal/dispatch/api/issues/nodes/node_state.go"
assert git("show",f"{T}:{p}")==git("show",f"{theirs}:{p}")
b=git("hash-object","-w",open(R+"ns.dir").read().strip()+"/new.go").decode().strip(); git("update-index","--cacheinfo",f"100644,{b},{p}")
print(len([p for p in conf if p.endswith(".png")]),"pictures as on main")
M="merge main with the package of an issue's nodes into the words of Dispatch (INFRA-10508)\n\nOmp-Session: 01a2d294-8a6a-7a12-afcb-6bb61817d588\nLegion-Role: implementer\n"
print(git("commit-tree",git("write-tree").decode().strip(),"-p",mine,"-p",theirs,"-m",M).decode().strip())
os.remove(R+"j36.index")
