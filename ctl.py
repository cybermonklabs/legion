import sys
H="packages/envoy-client/src/host/"; P="packages/pi-envoy/src/"
def sub(p,a,b):
    s=open(p).read(); assert s.count(a)==1,(p,s.count(a),a); open(p,"w").write(s.replace(a,b))
n=sys.argv[1]
if n=="no-first": sub(H+"session-mail-host.ts","(firstStart === \"open\" && listBefore === undefined)","(firstStart === \"open\" && listBefore !== undefined)")
elif n=="no-over": sub(H+"session-transport.ts","          void endFirstStart();\n","          void endFirstStart;\n")
elif n=="never-back": sub(H+"session-transport.ts","    if (returned.length > 0) await setup.save({ returned });\n","    if (returned.length > 16) await setup.save({ returned });\n")
elif n=="any-start":
    sub(H+"records-native.ts","    if (news.leftId !== undefined) native.leftId = news.leftId;\n","    if (news.leftId !== undefined) {\n      native.leftId = news.leftId;\n      if (starts > 1) pastLeftIds.add(news.leftId);\n    }\n")
    sub(H+"records-native.ts","    if (news.starts !== undefined) {\n","    if (news.starts !== undefined) {\n      starts += 1;\n")
    sub(H+"records-native.ts","  const pastLeftIds = new Set<string>();\n","  const pastLeftIds = new Set<string>();\n  let starts = 0;\n")
elif n=="reads-at-switch": sub(H+"session-transport.ts","leftId === undefined || isJustLeft ?","leftId === undefined || (isJustLeft && sessionId === \"\") ?")
elif n=="disk-alone":
    sub(P+"session-record.ts","    findSessionFiles === undefined\n","    findSessionFiles === undefined || sessionId !== \"\"\n")
    sub(P+"session-record.ts","await (storage?.readText(path) ?? readFile(path, \"utf8\"))","await (sessionId === \"\" && storage !== undefined ? storage.readText(path) : readFile(path, \"utf8\"))")
elif n=="old-left": sub(H+"records-native.ts","saved !== undefined && saved.leftId !== earlier.leftId","saved !== undefined && saved.leftId === \"\"")
elif n=="later-alone": sub(H+"session-transport.ts","      if (mayBeNative) await leaveOutReturned();\n","      if (mayBeNative && replaces === undefined) await leaveOutReturned();\n")
else: sys.exit("no control "+n)
