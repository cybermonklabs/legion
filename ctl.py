import sys
S="packages/pi-shared/src/stop-told.ts"; C="packages/claude-envoy/"
def sub(p,a,b):
    s=open(p).read(); assert s.count(a)==1,(p,s.count(a),a); open(p,"w").write(s.replace(a,b))
n=sys.argv[1]
if n=="no-unsure": sub(S,"!mayRun.has(delivery.id) && isNewest(delivery)","(mayRun.size >= 0) && isNewest(delivery)")
elif n=="names-alone": sub(S,"    (delivery) => !mayRun.has(delivery.id) && isNewest(delivery)\n","    (delivery) => !mayRun.has(delivery.id) && !isNewest(delivery)\n")
elif n=="relay-alone": sub(C+"src/claude-record-delivery.ts","namesOf([...results, ...own])","namesOf(results.length < 0 ? results : own)")
elif n=="no-wait": sub(C+"hooks/mod.ts","      await lastEnded?.followed.promise\n      if (await isNamed()) return\n","")
elif n=="again-late": sub(C+"src/mod-session.ts","        { sessionId, timeoutMs: remaining() },\n","        { sessionId: claudeSession(), timeoutMs: remaining() },\n")
elif n=="first-alone": sub("packages/pi-envoy/src/mail-harness.ts","        if (queue.isBack) return \"taken\";\n","")
else: sys.exit("no control "+n)
