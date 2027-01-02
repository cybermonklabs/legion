import sys
H="packages/envoy-client/src/host/"; P="packages/pi-envoy/src/"
def sub(p,a,b):
    s=open(p).read(); assert s.count(a)==1,(p,s.count(a),a); open(p,"w").write(s.replace(a,b))
n=sys.argv[1]
if n=="no-first": sub(H+"session-mail-host.ts","(firstStart === \"open\" && listBefore === undefined)","(firstStart === \"open\" && listBefore !== undefined)")
elif n=="no-over": sub(H+"session-transport.ts","          void endFirstStart();\n","          void endFirstStart;\n")
elif n=="never-back": sub(H+"session-transport.ts","    if (returned.length > 0) await setup.save({ returned });\n","    if (returned.length > 16) await setup.save({ returned });\n")
elif n=="any-start":
    sub(H+"records-native.ts","      native.leftId = news.leftId;\n","      native.leftId = news.leftId;\n      if (starts > 1) pastLeftIds.add(news.leftId);\n")
    sub(H+"records-native.ts","    if (news.starts !== undefined) {\n","    if (news.starts !== undefined) {\n      starts += 1;\n")
    sub(H+"records-native.ts","  const pastLeftIds = new Set<string>();\n","  const pastLeftIds = new Set<string>();\n  let starts = 0;\n")
elif n=="reads-at-switch": sub(H+"session-transport.ts","leftId === undefined || session === unread;","leftId === undefined || (session === unread && sessionId === \"\");")
elif n=="disk-alone":
    sub(P+"session-record.ts","    findSessionFiles === undefined\n","    findSessionFiles === undefined || sessionId !== \"\"\n")
    sub(P+"session-record.ts","await (storage?.readText(path) ?? readFile(path, \"utf8\"))","await (sessionId === \"\" && storage !== undefined ? storage.readText(path) : readFile(path, \"utf8\"))")
elif n=="old-left": sub(H+"records-native.ts","saved !== undefined && saved.leftId !== earlier.leftId","saved !== undefined && saved.leftId === \"\"")
elif n=="unanswered-alone": sub(H+"session-transport.ts","    const { replaced } = (await setup.view()).native;\n","    const replaced = (await setup.view()).native.replaced.filter(({ answer }) => answer === undefined);\n")
elif n=="later-alone": sub(H+"session-transport.ts","    await beforeAbort(leaveOutReturned(justLeft), given.signal);\n","    if (replaces === undefined) await beforeAbort(leaveOutReturned(justLeft), given.signal);\n")
elif n=="newest-left": sub(H+"records-native.ts","      for (const leftId of leftIds) pastLeftIds.add(leftId);\n","      if (native.leftId !== undefined) pastLeftIds.add(native.leftId);\n")
elif n=="relay-unread": sub(H+"session-transport.ts","          justLeft = undefined;\n","")
elif n=="own-mailbox": sub(H+"session-mail-host.ts","[...native.replaced, ...native.returned].map(({ session }) => session);","[...native.replaced].map(({ session }) => session);")
elif n=="waits-silent": sub(H+"session-transport.ts","    await beforeAbort(leaveOutReturned(justLeft), given.signal);\n","    await leaveOutReturned(justLeft);\n")
elif n=="at-start": sub(H+"session-transport.ts","      const { native } = await setup.view();\n      const told","      if (mayBeNative) await leaveOutReturned(justLeft);\n      const { native } = await setup.view();\n      const told")
else: sys.exit("no control "+n)
