import sys
n=sys.argv[1]; F="packages/envoy-client/src/host/session-mail-host.ts"; S="packages/envoy-client/src/host/saved-follows.ts"
T={"untrue-note":("isClosed || isHanded || held","isClosed || held"),
 "any-in-hand":("      isHanded: false,\n","      isHanded: true,\n"),
 "no-news":("      carried.isHanded = true;\n",'      carried.isHanded = given.kind === "copy" || given.kind === "message";\n')}
T|={"lost-list":("startsFirst || (isWhole && relayHadNoTopic(followsBefore))","startsFirst"),
 "lost-too":("lostAt === undefined && listBefore === undefined;","listBefore === undefined;"),
 "any-relay":("position !== undefined && Object.keys(position.follows).length === 0","position !== undefined"),
 "names-too":("asked.length === 0 && position","asked.length >= 0 && position")}
if n in ("any-relay","names-too"): F=S
a,b=T[n]; s=open(F).read(); assert s.count(a)==1,n; open(F,"w").write(s.replace(a,b))
