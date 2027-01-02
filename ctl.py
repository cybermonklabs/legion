import sys
n=sys.argv[1]; P="packages/claude-envoy/"
def sub(f,a,b):
    s=open(P+f).read()
    if s.count(a)!=1: sys.exit(f"{n}: {s.count(a)} places")
    open(P+f,"w").write(s.replace(a,b))
D="src/claude-record-delivery.ts"
if n=="over-once": sub("hooks/mod.ts","if (!(await isSessionOver(sessionId)) && (await isNamed())) return","if (await isNamed()) return")
elif n=="path-closes": sub(D,"            ]).catch(() => [])\n","            ])\n")
elif n=="own-alone": sub(D,"            attemptsTakenBack(all),\n","            own.map(({ delivery }) => delivery),\n")
elif n=="old-lists":
    import shutil
    for f in ("native-channel.ts","claude-record-delivery.ts","envoy-channel-server.ts"): shutil.copy("old/"+f,P+"src/"+f)
else: sys.exit("no control "+n)
