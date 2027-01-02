import sys
H="packages/claude-envoy/src/claude-mail-harness.ts"; S="packages/pi-shared/src/stop-told.ts"
C={
 "name-for-all":[(H,"      if (isNamed && named.includes(messageId)) return \"taken\"\n","      if ((isNamed || true) && named.includes(messageId)) return \"taken\"\n")],
 "never-name-cards":[(H,"      const isNamed = isTurn === true || given.isSentTwice !== true\n","      const isNamed = isTurn === true\n")],
 "older-not-told":[(S,"    ({ attempt, id }) => !unsure.some((other) => other.id === id && other.attempt === attempt)\n","    ({ id }) => !unsure.some((other) => other.id === id)\n")],
 "names-unsure":[(S,"  const names = [...new Set(attempts.map(({ id }) => id))].filter(\n    (name) => !unsure.some(({ id }) => id === name)\n  );\n","  const names = [...new Set(attempts.map(({ id }) => id))];\n")],
}
for f,a,b in C[sys.argv[1]]:
    s=open(f).read(); assert s.count(a)==1,(f,s.count(a)); open(f,"w").write(s.replace(a,b))
