import sys
H="packages/envoy-client/src/host/"
def sub(p,a,b):
    s=open(p).read(); assert s.count(a)==1,(p,s.count(a),a); open(p,"w").write(s.replace(a,b))
n=sys.argv[1]
if n=="no-first": sub(H+"session-mail-host.ts","setup.startsFirst || (firstStart === \"open\" && listBefore === undefined)","setup.startsFirst || (firstStart === \"open\" && listBefore !== undefined)")
elif n=="no-over": sub(H+"session-transport.ts","          void endFirstStart();\n","          void endFirstStart;\n")
else: sys.exit("no control "+n)
