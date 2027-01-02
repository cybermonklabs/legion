import sys
C="packages/claude-envoy/"; W=C+"hooks/mod-writer.ts"; S=C+"src/mod-session.ts"; M=C+"hooks/mod.ts"
K={
 "row-no-limit":[(W,"    return { passed, starts: () => void sleep(UNANSWERED_ROW_MS).then(passed.resolve) }\n","    return { passed, starts: () => undefined }\n")],
 "note-no-limit":[(W,"        sleep(UNANSWERED_ROW_MS).then((): never => {\n","        sleep(UNANSWERED_ROW_MS + 1).then((): never => {\n")],
 "held-no-limit":[(W,"        limit.starts()\n        return await write(","        return await write(")],
 "no-letgo":[(W,"      return { ...answered(), ...(letGo.length === 0 ? {} : { letGo }) }\n","      return answered()\n")],
 "letgo-unheard":[(S,"        else if (token !== undefined && letGo.includes(token)) close(message, \"let go\")\n","")],
 "end-by-name":[(S,"        if (isOfOther(message, event.sessionId)) continue\n","        if (isOfOther(message)) continue\n")],
}
K["again-late"]=[(S,"        { sessionId, timeoutMs: remaining() },\n","        { sessionId: claudeSession(), timeoutMs: remaining() },\n")]
F="packages/claude-envoy/src/claude-mail-harness.ts"
C={
 "no-note":[(F,"if (!lines.includes(HANDLED_ELSEWHERE) || held.includes(HANDLED_ELSEWHERE)) return","if (lines.length >= 0) return")],
 "note-always":[(F," || held.includes(HANDLED_ELSEWHERE)","")],
}
K.update(C)
for f,a,b in K[sys.argv[1]]:
    s=open(f).read(); assert s.count(a)==1,(f,s.count(a)); open(f,"w").write(s.replace(a,b))
