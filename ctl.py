import sys
H="packages/claude-envoy/src/claude-host-records.ts"; N="packages/envoy-client/src/host/records-native.ts"
C={
"empty-only":[(H,"snapshot.value.rows.every(isOfThisStart)","snapshot.value.rows.length === 0")],
"copies-too":[(H,"        isCopy !== true && at >= claudeStartedAt","        at >= claudeStartedAt")],
"old-too":[(H,"        isCopy !== true && at >= claudeStartedAt","        isCopy !== true && at <= claudeStartedAt + 1e12")],
"lost-is-native":[(N,'typeof native.connectedAt === "number"',"native.connectedAt !== undefined")],
}
for p,a,b in C[sys.argv[1]]:
    s=open(p).read(); assert s.count(a)==1,(p,s.count(a)); open(p,"w").write(s.replace(a,b))
