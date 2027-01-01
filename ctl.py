import sys
M="packages/claude-envoy/src/mod-session.ts"
C={
"names-qa":[(M,"    options.followsSessionId === false ? undefined : sessionId\n","    sessionId\n")],
"row-of-other":[(M,"commandRuns.find((waiting) => waiting.claiming)","commandRuns.find((waiting) => waiting.claiming && !(namedSession !== undefined && options.sessionId?.() !== namedSession))")],
}
for p,a,b in C[sys.argv[1]]:
    s=open(p).read(); assert s.count(a)==1,(p,s.count(a)); open(p,"w").write(s.replace(a,b))
