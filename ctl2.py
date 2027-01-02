import sys
H="packages/claude-envoy/hooks/"; K=H+"card-keeper.ts"; M=H+"mod.ts"; W=H+"mod-writer.ts"
C={
 "never-keep":[(W,'message.kind === "card" && turn !== undefined && options.cardKept !== undefined','options.cardKept === null')],
 "at-subagent":[(M,"ofSubagent(e) || !isWatchedDoor(e.door) ? await next(e)","!isWatchedDoor(e.door) ? await next(e)")],
 "before-result":[(M,'      const stored = await next(e)\n      if (door === "tool-result") await keeper.toolAnswered(content)\n      return stored\n','      if (door === "tool-result") await keeper.toolAnswered(content)\n      return await next(e)\n')],
 "at-abort":[(K,'      if (reason !== "aborted") await (','      await (')],
 "not-asked":[(W,'        if (!row.isHeld) return "seen"\n        if (row.mayStand === true) return "not-known"\n','        if (!row.isHeld) return "seen"\n        if (row.isKept === true || row.mayStand === true) return "not-known"\n')],
 "no-quiet":[(K,"    else handOverAfter(QUIET_TURN_MS)\n","    else stopWaiting()\n")],
 "cut-call":[(K,"      if (!isWhole) calls.clear()\n","")],
 "stop-unseen":[(K,"writer.keepsCards() && !writer.isStopArmed()","writer.keepsCards()")],
 "stop-stays":[(W,"      if (withdrawal?.token === token) {\n        withdrawal = undefined\n","      if (withdrawal?.token === token) {\n")],
 "no-bound":[(K,"await Promise.race([writer.handOver(), sleep(HAND_OVER_MS, over.signal)])","await writer.handOver()")],
 "no-wait":[(K,"await (writer.keepsCards() ? handOver() : handing)","await (writer.keepsCards() ? handOver() : undefined)")],
 "storing-back":[(W,"isHeld && isOpen && !storing.has(key)","isHeld && isOpen")],
 "late-silent":[(W,"            pointAtRow(answer.uuid, place)\n            return answer\n","            return answer\n")],
 "refused-stays":[(W,"() => turn === undefined && isBehindPrompt())\n      giveBackHeld()\n","() => turn === undefined && isBehindPrompt())\n")],
 "held-twice":[(W,"isKept !== true && !entering.has(key)","isKept !== true")],
 "at-step":[(W,"isKept !== true && !entering.has(key)","!entering.has(key)")],
 "held-id":[(W,"for (const { name, id, uuid } of open) {","for (const { name, id, id: uuid } of open) {")],
}
S="packages/claude-envoy/tests/mod-switch.test.ts"
R='  await run("session.append", TOOL_RESULT)\n'
CARD_IN='''    await server.request("session.message", {
      content: [{ type: "text", text: WORDS }],
      message: { kind: "card", text: WORDS },
    })
    await request("turn")
    await %s'''
CARD_OUT='''    const shown = await server.request("session.message", {
      content: [{ type: "text", text: WORDS }],
      message: { kind: "card", text: WORDS },
    })
    await run("session.append", TOOL_RESULT)
    await request("turn")
    await %s'''
C["switch-row"]=[
 (S,'''const WORDS = "Not that file."
''','''const WORDS = "Not that file."
const TOOL_RESULT = {
  door: "tool-result",
  uuid: "result",
  origin: { kind: "tool", tool: "Bash" },
  message: { type: "user", role: "user", content: [] },
} as const
'''),
 (S,'''  expect(answer).toEqual({ as: "row", uuid: "row-1", waits: true })
''','''  expect(answer).toEqual({ as: "row", uuid: expect.any(String), waits: true })
'''+R),
 (S,'''  expect(events.flatMap((e) => (e.kind === "rows-read" ? e.uuids : []))).toEqual([...read])
''','''  const uuids = events.flatMap((e) => (e.kind === "rows-read" ? e.uuids : []))
  expect(uuids).toEqual(read.flatMap(() => answer.uuid ?? []))
'''),
 (S,'''          message: { kind: "card", text: WORDS },
        })
      },
      happens: ({ request }) => request("turn"),
      heard: [{ kind: "rows-read", uuids: ["row-1"] }],
''','''          message: { kind: "card", text: WORDS },
        })
        await run("session.append", TOOL_RESULT)
      },
      happens: ({ request }) => request("turn"),
      heard: [{ kind: "rows-read", uuids: [expect.any(String)] }],
'''),
 (S,CARD_IN%'run("session.append", {',CARD_OUT%'run("session.append", {'),
 (S,'''    expect(ended).toEqual([...read])
''','''    expect(ended).toEqual(read.flatMap(() => shown.uuid ?? []))
'''),
 (S,CARD_IN%'answers("answer")',CARD_OUT%'answers("answer")'),
 (S,'''    expect(events.flatMap((e) => (e.kind === "rows-read" ? e.uuids : []))).toEqual(["row-1"])
''','''    const uuids = events.flatMap((e) => (e.kind === "rows-read" ? e.uuids : []))
    expect(uuids).toEqual([shown.uuid ?? ""])
'''),
 (S,'''    await until("the line of the first copy", () => appends + submits.length > 0)
''','''    void first.then(() => run("session.append", TOOL_RESULT))
    await until("the line of the first copy", () => appends + submits.length > 0)
'''),
 (S,'''  await comes()
  await request("before")
''','''  await comes()
'''+R+'''  await request("before")
'''),
]
for f,a,b in C[sys.argv[1]]:
    s=open(f).read(); assert s.count(a)==1,(f,s.count(a)); open(f,"w").write(s.replace(a,b))
