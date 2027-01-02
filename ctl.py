import sys
H="packages/envoy-client/src/host/session-mail-host.ts"
K={"rows-first":[(H,"    if (person !== undefined) await counted(entry, view());\n","")],
 "agents-too":[(H,"    const isPersons = entry?.rendered.dispatchActor?.kind === \"user\";\n","    const isPersons = true;\n")]}
for f,a,b in K[sys.argv[1]]:
    s=open(f).read(); assert s.count(a)==1,(f,s.count(a)); open(f,"w").write(s.replace(a,b))
