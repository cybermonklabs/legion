import sys
H="packages/claude-envoy/src/claude-mail-harness.ts"; S="packages/pi-shared/src/stop-told.ts"
M="packages/claude-envoy/hooks/mod.ts"; O="packages/claude-envoy/hooks/mod-writer.ts"
Y="        await staysIn(engine, request.sessionId)\n"
C={
 "ended-runs":[(M,"    if (!(await isSessionOver(sessionId)) && (await engine.sessionId()) === sessionId) return\n","    if ((await engine.sessionId()) === sessionId) return\n")],
 "model-anywhere":[(M,'      case "config.set": {\n'+Y,'      case "config.set": {\n')],
 "effort-anywhere":[(M,'      case "set-effort":\n'+Y,'      case "set-effort":\n')],
 "again-anywhere":[(M,'      case "composer.prepare":\n'+Y,'      case "composer.prepare":\n'),(M,'      case "composer.run": {\n'+Y,'      case "composer.run": {\n')],
 "note-open":[(O,"    notePending: () => noting?.promise ?? noteUnderWay,\n","    notePending: () => noting?.promise,\n")],
 "name-for-all":[(H,"      if (isNamed && named.includes(messageId)) return \"taken\"\n","      if ((isNamed || true) && named.includes(messageId)) return \"taken\"\n")],
 "never-name-cards":[(H,"      const isNamed = isTurn === true || given.isSentTwice !== true\n","      const isNamed = isTurn === true\n")],
 "older-not-told":[(S,"    ({ attempt, id }) => !unsure.some((other) => other.id === id && other.attempt === attempt)\n","    ({ id }) => !unsure.some((other) => other.id === id)\n")],
 "names-unsure":[(S,"  const names = [...new Set(attempts.map(({ id }) => id))].filter(\n    (name) => !unsure.some(({ id }) => id === name)\n  );\n","  const names = [...new Set(attempts.map(({ id }) => id))];\n")],
}
for f,a,b in C[sys.argv[1]]:
    s=open(f).read(); assert s.count(a)==1,(f,s.count(a)); open(f,"w").write(s.replace(a,b))
