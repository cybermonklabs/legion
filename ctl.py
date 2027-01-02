import sys
H="packages/envoy-client/src/host/"
C={
 "no-list-wait":[(H+"session-mail-host.ts","        if (!(await listStands(entry)) || entry.stopped !== undefined) return;\n","        void listStands;\n")],
 "stop-not-on-relay":[(H+"session-transport.ts","[unfinished?.stop(), savedCards?.stop()]","[unfinished?.stop()]")],
 "shows-lost":[(H+"saved-cards.ts","if (!entry.isStopped && hasLost(","if (setup.sessionId === \"\" && hasLost(")],
 "lost-by-rights":[("packages/envoy-client/src/native/lost-projects.ts"," && (isOpen || record.projects?.includes(project) === true)","")],
 "relay-sender-waits":[(H+"saved-cards.ts","const tellNotRun = isCommand ?","const tellNotRun = isCommand && setup.sessionId === \"\" ?")],
 "found-untold":[(H+"record-delivery.ts","if (request.tellFound !== undefined) {","if (request.tellFound !== undefined && persist === undefined) {")],
 "answer-unpaid":[(H+"saved-cards.ts","if (saved.messageId === undefined || delivery === undefined) return;","if (delivery !== undefined || saved.messageId === undefined) return;")],
 "list-tells-twice":[(H+"session-mail-host.ts","const isTold = words !== undefined && (await isLossTold(current, words, linesToCome));","const isTold = words === \"\";")],
 "page-tells-twice":[(H+"session-mail-host.ts","    if (await isLossTold(current, words)) {\n","    if (words === \"\") {\n")],
 "read-is-unread":[(H+"session-mail-host.ts","    return (await harness.isUnread?.(shownGap.effect).catch(() => false)) === true;","    return harness.isUnread !== undefined;")],
 "any-loss":[(H+"session-mail-words.ts","  if (before === undefined || start === undefined) return false;\n","  if (before !== undefined && start !== undefined) return true;\n  if (before === undefined || start === undefined) return false;\n")],
 "to-the-second":[(H+"session-mail-words.ts","const ONE_LOSS_WITHIN_MS = 60_000;","const ONE_LOSS_WITHIN_MS = 0;")],
 "omp-reads-nothing":[("packages/pi-envoy/src/host-records.ts",'    return stringField(field(entry, "message"), "role") === "assistant";\n',"    return false;\n")],
 "omp-keeps-cleared":[("packages/pi-envoy/src/host-records.ts",' || stringField(entry, "type") === "reset_boundary"',"")],
 "start-is-use":[("packages/pi-envoy/src/host-records.ts"," && customType !== START_OF_PROGRAM_ENTRY","")],
 "claude-reads-nothing":[("packages/claude-envoy/src/claude-conversation.ts",'        if (kind === "model" || kind === "user") return false\n',"        void kind\n")],
 "debt-written-again":[("packages/claude-envoy/src/claude-record-delivery.ts","if (!isSaved) await","void isSaved\n        await")],
 "move-forgets-project":[(H+"records-native.ts","card.wasNamed === true || hadByName(projectRecord, card.project)","card.wasNamed === true && hadByName(projectRecord, card.project)")],
 "native-shows-moved":[(H+"session-mail-host.ts","undefined, mail.project, wasNamed)","undefined, mail.project, false)")],
 "relay-shows-moved":[(H+"saved-cards.ts","rights, project, wasNamed)","rights, project, false)")],
 "wake-anywhere":[("packages/pi-envoy/extensions/envoy.ts","vars.shuttingDown || hostSessionID() !== session;\n      void admission","vars.shuttingDown;\n      void session;\n      void admission")],
 "names-in-front":[(H+"session-transport.ts","""        chain.set(session, saved);
        continue;
""","        continue;\n"),(H+"session-transport.ts","        if (chain.has(entry.session)) continue;\n","        if (chain.has(entry.session) || known.has(entry.session)) continue;\n")],
 "few-ended-rows":[("packages/claude-envoy/src/mod-session.ts","const ENDED_ROWS_MAX = 1_000","const ENDED_ROWS_MAX = 64")],
}
for p,a,b in C[sys.argv[1]]:
    s=open(p).read(); assert s.count(a)==1,(p,s.count(a),a); open(p,"w").write(s.replace(a,b))
