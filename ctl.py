import sys
E="packages/pi-envoy/extensions/envoy.ts"; T="packages/envoy-client/src/host/session-transport.ts"
C={
"one-or-the-other":[(T,"      if (setup.replacedBefore !== undefined) await","      if (setup.replacedBefore !== undefined && replaces === undefined) await")],
"no-note":[(E,"      replacedBefore: async () => replacedSessionsIn(manager.getEntries(), sessionID),\n","")],
"only-with-a-way":[(E,'event.reason === "new" && brokerServers !== undefined && from !== ""','event.reason === "new" && vars.way?.sessionID === from')],
}
for p,a,b in C[sys.argv[1]]:
    s=open(p).read(); assert s.count(a)==1,(p,s.count(a)); open(p,"w").write(s.replace(a,b))
