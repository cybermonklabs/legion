import sys
D="packages/claude-envoy/src/claude-record-delivery.ts"
W="packages/claude-envoy/hooks/mod-writer.ts"
M="packages/claude-envoy/src/mod-session.ts"
C={
"names-qa":[(M,"    options.followsSessionId === false ? undefined : sessionId\n","    sessionId\n")],
"row-of-other":[(M,"commandRuns.find((waiting) => waiting.claiming)","commandRuns.find((waiting) => waiting.claiming && !(namedSession !== undefined && options.sessionId?.() !== namedSession))")],
"names-saving":[(W,"const mayRun = new Set(saving)","const mayRun = new Set<string | undefined>()")],
"names-requested":[(W,"        mayRun.add(row.message.messageId)\n","")],
"names-taken":[(W,'      if (message.kind === "person") mayRun.add(message.messageId)\n',"      void message\n")],
"names-undropped":[(W,"        if (!dropped.includes(prompt)) mayRun.add(prompt.message.messageId)\n","        void prompt\n")],
"earlier-counts":[(D,"(isEarlier && outcome.kind !== \"stop-not-known\")","isEarlier"),(D,"          person.attempt === withdrawn ||","          person.attempt <= withdrawn ||")],
"waits-for-note":[(W,"      if (rows.length === 0) {\n        written.catch(() => undefined)\n        return finished()\n      }\n","")],
"no-end":[(W,'      settleRows(unsure, "let go")\n',"      void unsure\n")],
"no-words-back":[(W,"        beingSaved.push(row)\n","")],
}
for p,a,b in C[sys.argv[1]]:
    s=open(p).read(); assert s.count(a)==1,(p,s.count(a)); open(p,"w").write(s.replace(a,b))
