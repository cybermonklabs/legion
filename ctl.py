import sys
n=sys.argv[1]; F="packages/envoy-client/src/host/session-mail-host.ts"
T={"untrue-note":("isClosed || isHanded || held","isClosed || held"),
 "any-in-hand":("      isHanded: false,\n","      isHanded: true,\n"),
 "no-news":("      carried.isHanded = true;\n",'      carried.isHanded = given.kind === "copy" || given.kind === "message";\n')}
a,b=T[n]; s=open(F).read(); assert s.count(a)==1,n; open(F,"w").write(s.replace(a,b))
