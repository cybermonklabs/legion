H="packages/claude-envoy/src/claude-mail-harness.ts"; W="packages/claude-envoy/hooks/mod-writer.ts"; R="packages/envoy-client/src/host/session-mail-host.ts"
def ed(f,a,b):
    s=open(f).read(); assert s.count(a)==1,(f,s.count(a),a); open(f,"w").write(s.replace(a,b))
ed(H,"      if (named === undefined) return \"seen\"\n","      console.error(\"DBG takeOut\", eventId, isTurn, given.isSentTwice, named)\n      if (named === undefined) return \"seen\"\n")
ed(H,"    if (end === \"withdrawn\") return \"taken\"\n","    console.error(\"DBG mod says\", eventId, end)\n    if (end === \"withdrawn\") return \"taken\"\n")
ed(W,"    settleRows(inDoubt, \"let go\")\n","    settleRows(inDoubt, \"let go\")\n    console.error(\"DBG watched\", JSON.stringify([...watched.values()].map((row) => [row.message.kind, row.turnId, row.isRequested, row.isHeld, row.isOpen, row.name?.key])), turnId, [...saving], inDoubt.length, rows.length, unwritten.size, turnPrompts.size)\n")
ed(R,"    const stopEnd = word === \"taken\" && !entry.mayHaveBeenSeen ? \"not-run\" : \"not-known\";\n","    const stopEnd = word === \"taken\" && !entry.mayHaveBeenSeen ? \"not-run\" : \"not-known\";\n    console.error(\"DBG withdraw\", person.attempt, word, entry.mayHaveBeenSeen, stopEnd);\n")
