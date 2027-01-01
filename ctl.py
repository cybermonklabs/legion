import sys
H="packages/envoy-client/src/host/"; C="packages/claude-envoy/src/"
def sub(p,a,b):
    s=open(p).read(); assert s.count(a)==1,(p,s.count(a),a); open(p,"w").write(s.replace(a,b))
n=sys.argv[1]
if n=="no-relay": sub(H+"saved-cards.ts","  untilDone(showAll).catch(failed);\n","  void showAll;\n")
elif n=="no-waiting": sub(H+"saved-cards.ts","      if (setup.isWaiting(identity)) continue;\n","")
elif n=="once-only": sub(H+"saved-cards.ts","  untilDone(showAll).catch(failed);","  showAll().catch(failed);")
elif n=="no-mark": sub(H+"saved-cards.ts","lines: [HANDLED_ELSEWHERE],","lines: [],")
elif n=="two-shows": sub(C+"claude-record-delivery.ts",'debt.kind !== "card" || debt.handledElsewhere !== undefined','debt.kind !== "card"')
elif n=="no-sign": sub(C+"claude-record-takeover.ts","    if (isLost) imports","    if (isLost && binding.sessionId === \"\") imports")
elif n=="forks-too":
    sub(C+"claude-host-records.ts"," || row.isCopy","")
    sub(C+"codex/codex-record-takeover.ts"," || sources.length === 0"," || sources.length >= 0")
elif n=="no-bound": sub(C+"claude-record-takeover.ts","markedAt > now - COMES_AGAIN_MS","markedAt > now - Infinity")
elif n=="no-start": sub(H+"session-mail-host.ts","    const card = savedCardOf(saved);\n    if (card === undefined) return;\n","    const card = savedCardOf(saved);\n    if (card === undefined || card.id !== \"\") return;\n")
elif n=="other-waits": sub(H+"native-removals.ts","newest.get(topic) ?? []","before.native.changes.has(newest.get(topic)?.id ?? \"\") ? [] : (newest.get(topic) ?? [])")
elif n=="no-line": sub(H+"session-mail-words.ts","parsed.class === AGENT_INPUT_IN_FAMILY\n","parsed.class === AGENT_INPUT_IN_FAMILY && verifiedSubject === \"\"\n")
elif n=="role-too": sub(H+"session-mail-host.ts","const origin = mail.role === undefined ? daemonLines(mail.subject) : [];","const origin = daemonLines(mail.subject);")
else: sys.exit("no control "+n)
