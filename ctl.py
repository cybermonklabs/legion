import sys
H="packages/envoy-client/src/host/session-mail-host.ts"
a='      .catch((error: unknown) => failed("a saved card was not shown", error));\n'
n=sys.argv[1]; s=open(H).read(); assert n=="no-catch" and s.count(a)==1
open(H,"w").write(s.replace("      )\n"+a,"      );\n"))
