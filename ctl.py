import sys
H="packages/claude-envoy/hooks/"; K=H+"card-keeper.ts"; M=H+"mod.ts"; W=H+"mod-writer.ts"
C={
 "never-keep":[(W,'message.kind === "card" && turn !== undefined && options.cardKept !== undefined','options.cardKept === null')],
 "at-subagent":[(M,"ofSubagent(e) || !isWatchedDoor(e.door) ? await next(e)","!isWatchedDoor(e.door) ? await next(e)")],
 "before-result":[(M,'      const stored = await next(e)\n      if (door === "tool-result") await keeper.toolAnswered(content)\n      return stored\n','      if (door === "tool-result") await keeper.toolAnswered(content)\n      return await next(e)\n')],
 "at-abort":[(K,'if (reason !== "aborted" && writer.keepsCards())','if (writer.keepsCards())')],
 "not-asked":[(W,'        if (!row.isHeld) return "seen"\n        if (row.mayStand === true) return "not-known"\n','        if (!row.isHeld) return "seen"\n        if (row.isKept === true || row.mayStand === true) return "not-known"\n')],
 "no-quiet":[(K,"    else handOverAfter(QUIET_TURN_MS)\n","    else stopWaiting()\n")],
 "cut-call":[(K,"      if (!isWhole) calls.clear()\n","")],
 "stop-unseen":[(K,"writer.keepsCards() && !writer.isStopArmed()","writer.keepsCards()")],
 "stop-stays":[(W,"      if (withdrawal?.token === token) {\n        withdrawal = undefined\n","      if (withdrawal?.token === token) {\n")],
 "no-bound":[(K,"await Promise.race([writer.handOver(), sleep(HAND_OVER_MS, over.signal)])","await writer.handOver()")],
 "held-twice":[(W,"isKept !== true && !entering.has(key)","isKept !== true")],
 "at-step":[(W,"isKept !== true && !entering.has(key)","!entering.has(key)")],
 "held-id":[(W,"for (const { name, id, uuid = id } of open) {","for (const { name, id: uuid } of open) {")],
}
for f,a,b in C[sys.argv[1]]:
    s=open(f).read(); assert s.count(a)==1,(f,s.count(a)); open(f,"w").write(s.replace(a,b))
