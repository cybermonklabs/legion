import sys
H="packages/envoy-client/src/host/"
K={"in-memory":[(H+"session-mail-host.ts","          if (gapId !== undefined) line?.notices.add(id);\n","          void (id + gapId);\n"),
   (H+"session-mail-host.ts","gapText: isTold ? undefined : words });","gapText: isTold || [...linesToCome].some((l) => tellsLoss(l.words, words ?? \"\")) ? undefined : words });")],
 "no-rights":[(H+"session-transport.ts","      () => listStands.resolve(rights),\n","      () => listStands.resolve(undefined),\n")],
 "twice":[(H+"session-mail-host.ts"," || isToCome(notice.id)) continue;",") continue;")]}
for f,a,b in K[sys.argv[1]]:
    s=open(f).read(); assert s.count(a)==1,(f,s.count(a)); open(f,"w").write(s.replace(a,b))
