import sys
n=sys.argv[1]; P="packages/claude-envoy/"
def sub(f,a,b):
    s=open(P+f).read()
    if s.count(a)!=1: sys.exit(f"{n}: {s.count(a)} places")
    open(P+f,"w").write(s.replace(a,b))
D="src/claude-record-delivery.ts"
if n=="over-once": sub("hooks/mod.ts","if (!(await isSessionOver(sessionId)) && (await isNamed())) return","if (await isNamed()) return")
elif n=="path-closes": sub(D,"onNative.catch(() => undefined)","onNative")
elif n=="own-alone": sub(D,"            attemptsTakenBack(all),\n","            own.map(({ delivery }) => delivery),\n")
elif n=="old-lists":
    import shutil
    for f in ("native-channel.ts","claude-record-delivery.ts","envoy-channel-server.ts"): shutil.copy("old/"+f,P+"src/"+f)
elif n=="row-limit": sub("hooks/mod-writer.ts","      await overOrPassed(written, limit)\n","      await written\n")
elif n=="written-twice": sub("hooks/mod-writer.ts","      await overOrPassed(written, limit)\n","      await overOrPassed(written, limit)\n      entering.delete(key)\n      storing.delete(key)\n")
elif n=="other-name": sub(D,"input.reply(delivery, { error }, runtime.binding.sessionId, client)","input.reply(delivery, { error }, input.identity.id, client)")
elif n=="ninth": sub("hooks/mod-writer.ts","isOpen && !isHeld && message.kind","isOpen && (isHeld || !isHeld) && message.kind")
else: sys.exit("no control "+n)
