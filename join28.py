import os,re,subprocess,sys
G="/legion/repos/github.com/cybermonklabs/legion/.git"; R=os.environ["TMPDIR"]+"/ow/"
mine,theirs=sys.argv[1:3]
env=dict(os.environ,GIT_DIR=G,GIT_INDEX_FILE=R+"j28.index")
def git(*a,inp=None,ok=(0,)):
    r=subprocess.run(["git",*a],env=env,input=inp,capture_output=True); assert r.returncode in ok,r.stderr; return r.stdout
res=git("merge-tree","--write-tree",mine,theirs,ok=(0,1)).decode(); T=res.splitlines()[0]
conf=sorted({l.split(" in ")[-1] for l in res.splitlines() if l.startswith("CONFLICT")})
git("read-tree",T)
W="packages/dispatch/web/src/"
S={
"docs/site/src/content/docs/dispatch/issues-and-projects.md":[
 ("the open questions\n  its spec asks, the agent decisions","the open asks\n  in its spec, the agent decisions")],
W+"app.tsx":[],
W+"features/inbox/head-more.tsx":[('"session title"','"agent title"')],
W+"features/issue-page/page-words.ts":[],
W+"features/issue-page/plan-filter/PlanFilterBody.test.tsx":[],
}
CLEAN={W+"message-pages.tsx":[("review your team&apos;s open decisions.","review your team&apos;s open asks.")]}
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
print(len([p for p in conf if p.endswith(".png")]),"pictures as on main")
M="merge main with the issue timeline and the card's shared More menu into the words of Dispatch (INFRA-10508)\n\nOmp-Session: 01a2d294-8a6a-7a12-afcb-6bb61817d588\nLegion-Role: implementer\n"
print(git("commit-tree",git("write-tree").decode().strip(),"-p",mine,"-p",theirs,"-m",M).decode().strip())
os.remove(R+"j28.index")
