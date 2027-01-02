import os,re,subprocess,sys
G="/legion/repos/github.com/cybermonklabs/legion/.git"; R=os.environ["TMPDIR"]+"/ow/"
mine,theirs=sys.argv[1:3]
env=dict(os.environ,GIT_DIR=G,GIT_INDEX_FILE=R+"j29.index")
def git(*a,inp=None,ok=(0,)):
    r=subprocess.run(["git",*a],env=env,input=inp,capture_output=True); assert r.returncode in ok,r.stderr; return r.stdout
res=git("merge-tree","--write-tree",mine,theirs,ok=(0,1)).decode(); T=res.splitlines()[0]
conf=sorted({l.split(" in ")[-1] for l in res.splitlines() if l.startswith("CONFLICT")})
git("read-tree",T)
W="packages/dispatch/web/src/"
I="packages/daemon/internal/prompts/roles/"
S={
I+"architect-child.md":[("a changed requirement, check","a changed statement, check"),("a changed goal or requirement through","a changed goal or statement through")],
I+"architect.md":[("all and only its requirements","all and only its statements"),("check intent, parent requirements and","check intent, the parent's statements and"),("Compare each requirement's `From:`","Compare each statement's `From:`"),("only changes to requirements or child scope","only changes to statements or child scope")],
W+"features/inbox/Inbox.tsx":[('import type { InboxRow } from "@legion/contracts";\n','import type { InboxRow } from "@legion/contracts";\nimport { DISPATCH_NAMES } from "@legion/contracts/dispatch-names";\n')],
"skills/dispatch-writing-specs/references/approved-specs.md":[
("only for changed requirement wording.**","only when the wording of a statement changes.**"),
("for an unchanged requirement needs","for an unchanged statement needs"),
("as a proposed requirement change.","as a proposed change to the statements."),
("changes no requirement, check or scope","changes no statement, check or scope"),
("If no requirement wording changed","If no statement's wording changed"),
("say that no requirement wording changed","say that no statement's wording changed")],
}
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
print(len([p for p in conf if p.endswith(".png")]),"pictures as on main")
M="merge main with the divided Inbox and the new approval rule into the words of Dispatch (INFRA-10508)\n\nOmp-Session: 01a2d294-8a6a-7a12-afcb-6bb61817d588\nLegion-Role: implementer\n"
print(git("commit-tree",git("write-tree").decode().strip(),"-p",mine,"-p",theirs,"-m",M).decode().strip())
os.remove(R+"j29.index")
