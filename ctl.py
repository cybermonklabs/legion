import sys
H="packages/claude-envoy/src/claude-host-records.ts"; N="packages/envoy-client/src/host/records-native.ts"
K="packages/envoy-client/src/host/"; D="packages/claude-envoy/src/claude-record-delivery.ts"
C={
"blind-copy":[(K+"session-transport.ts","?? savedCards?.untilEnded(identity)","")],
"with-facts":[(K+"saved-cards.ts","      effect: () => place(card, binding.sessionId),\n","      effect: () => place(card, binding.sessionId),\n      facts: () => ({ messageId: card.id, logStoredAt: card.storedAt }),\n")],
"one-stops-all":[(K+"saved-cards.ts","    for (const saved of (await setup.view()).owed) {","    (await setup.view()).owed.map(savedCardOf);\n    for (const saved of (await setup.view()).owed) {")],
"move-loses-facts":[(K+"saved-card.ts","savedCardOf({ debt, identity }: OwedPayload)","savedCardOf({ debt, identity, messageId: named }: OwedPayload)"),(K+"saved-card.ts",'debt.kind !== "card" ||','debt.kind !== "card" || named === undefined ||')],
"names-no-origin":[(D,"debt: movedDebt(debt, left)","debt")],
"empty-only":[(H,"snapshot.value.rows.every(isOfThisStart)","snapshot.value.rows.length === 0")],
"copies-too":[(H,"        isCopy !== true && at >= claudeStartedAt","        at >= claudeStartedAt")],
"old-too":[(H,"        isCopy !== true && at >= claudeStartedAt","        isCopy !== true && at <= claudeStartedAt + 1e12")],
"lost-is-native":[(N,'typeof native.connectedAt === "number"',"native.connectedAt !== undefined")],
}
for p,a,b in C[sys.argv[1]]:
    s=open(p).read(); assert s.count(a)==1,(p,s.count(a)); open(p,"w").write(s.replace(a,b))
