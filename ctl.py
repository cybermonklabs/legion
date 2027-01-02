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
}
for p,a,b in C[sys.argv[1]]:
    s=open(p).read(); assert s.count(a)==1,(p,s.count(a),a); open(p,"w").write(s.replace(a,b))
