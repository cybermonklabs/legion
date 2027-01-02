import re,subprocess,sys
G=["git","--git-dir=/legion/repos/github.com/cybermonklabs/legion/.git"]
base,head=sys.argv[1:3]
paths=sys.argv[3:] or ["packages/dispatch/web/src","packages/envoy-client/src","packages/contracts/src","docs/site","skills","packages/daemon/internal/prompts","packages/envoy/internal/dispatch/api"]
skip=[":!*_test.go",":!*.test.ts",":!*.test.tsx",":!*.generated.*",":!*CHANGELOG*",":!*testdata*",":!*.changes*"]
old=re.compile(r"\b(questions?|sessions?|humans?|requirements?|blockers?|blocked|blocks|priority|priorities|documents?|needs you|settled?s?|waits? on|your turn)\b",re.I)
d=subprocess.run(G+["diff","-U0",base,head,"--",*paths,*skip],capture_output=True,text=True,errors="replace").stdout
f=None;n=0
for l in d.split("\n"):
    if l.startswith("+++ "): f=l[6:]; continue
    if not l.startswith("+") or f is None: continue
    t=l[1:].strip()
    if f.endswith((".ts",".tsx",".go")):
        seen=" ".join(re.findall(r"\"[^\"]*\"|`[^`]*`|>[^<>{}]+<",t)) or (t if re.fullmatch(r"[A-Za-z][^;={}()]*",t) else "")
    else: seen=t
    if old.search(seen): n+=1; print(f"{f}: {t[:220]}")
print(n,"lines",file=sys.stderr)
