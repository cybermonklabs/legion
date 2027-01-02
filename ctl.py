import sys
H="packages/envoy-client/src/host/"
K={"no-look":[(H+"session-transport.ts","      if (mayBeNative) await leaveOutReturned();\n","")],
 "alone":[(H+"session-transport.ts",'        return replacedChain(left, "native").map(({ session }) => session);\n',"        return [earlier.session];\n")],
 "no-start":[(H+"session-transport.ts","      if (mayBeNative) noteStart();\n","")],
 "unread":[(H+"session-mail-host.ts","of [...replaced, ...returned])","of replaced)")]}
for f,a,b in K[sys.argv[1]]:
    s=open(f).read(); assert s.count(a)==1,(f,s.count(a)); open(f,"w").write(s.replace(a,b))
