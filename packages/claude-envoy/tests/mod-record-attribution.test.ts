import { expect, test } from "bun:test"
import { addCardMarks, readCardMarks } from "@legion/envoy-client/host/card-correlation"
import { MessageStopped } from "@legion/envoy-client/host/placed"
import { useRowGuard } from "@legion/test-fixtures/deadline"
import { until } from "@legion/test-fixtures/wait"
import {
  MOD_MIN_CLAUDE_VERSION,
  MOD_ROUTE_ROW_ATTRIBUTION,
  MOD_TURN_PROMPT_CLAUDE_VERSION,
  type ModCallArguments,
} from "../hooks/mod-protocol"
import { createMessageWriter, type WriterHost } from "../hooks/mod-writer"
import { type ModSession, modSession } from "../src/mod-session"
import { heldClock, holdsRequest, startMod, untilItComes } from "./started-mod"

const cardOf = (mark: string): string => `envoy:\n  mark: ${mark}\n  id: event`

const settled = () => new Promise<void>((resolve) => setImmediate(resolve))

function host() {
  let appends = 0
  const releasedRows: Readonly<Record<string, unknown>> = {
    "message:session:event": { as: "row", uuid: "old-private-record" },
  }
  const engine: WriterHost = {
    async append({ message }) {
      appends++
      return { uuid: `row-${appends}`, message }
    },
    async submit({ text }) {
      return { text }
    },
    rowStands: async () => undefined,
    placeOf: async () => undefined,
    async storeGet(key) {
      return releasedRows[key]
    },
    async storeSet() {
      throw new Error("the records remember this message")
    },
    storeDelete: async () => undefined,
    storeKeys: async () => [],
  }
  return { engine, appends: () => appends }
}

test("a restarted mod never answers a delivery from its private repeat store", async () => {
  const f = host()
  const writer = createMessageWriter({
    claudeVersion: () => MOD_MIN_CLAUDE_VERSION,
    engine: () => f.engine,
    send: () => undefined,
    sleep: async () => new Promise(() => undefined),
    sessionId: () => "session",
    isSessionOver: async () => false,
    attribute: async () => ({ saved: true }),
  })
  writer.turnStarted("busy")
  const result = await writer.writeOnce(f.engine, "event", {
    content: [{ type: "text", text: cardOf("mark") }],
    message: { kind: "card", text: cardOf("mark") },
    recordName: "mark",
  })
  expect(result).toEqual({ as: "row", uuid: "row-1", waits: true })
  expect(f.appends()).toBe(1)
})

test("two messages under one event id both enter a running turn, and the row that today's release stored for it is still named", async () => {
  const f = host()
  const writer = createMessageWriter({
    claudeVersion: () => MOD_MIN_CLAUDE_VERSION,
    engine: () => f.engine,
    send: () => undefined,
    sleep: async () => new Promise(() => undefined),
    sessionId: () => "session",
    isSessionOver: async () => false,
    attribute: async () => ({ saved: true }),
  })
  writer.turnStarted("busy")
  const write = (mark: string) =>
    writer.writeOnce(f.engine, "event", {
      content: [{ type: "text", text: cardOf(mark) }],
      message: { kind: "card", text: cardOf(mark) },
      recordName: mark,
    })
  expect(await write("of-a-session")).toEqual({ as: "row", uuid: "row-1", waits: true })
  expect(await write("of-Dispatch")).toEqual({ as: "row", uuid: "row-2", waits: true })
  expect(await write("of-a-session")).toEqual({ as: "row", uuid: "row-1", waits: true })
  expect(f.appends()).toBe(2)
  expect(await writer.recordedRow(f.engine, "event")).toBe("old-private-record")
})

test("one event by two routes enters a running turn once, though its cards have other keys", async () => {
  const f = host()
  const writer = createMessageWriter({
    claudeVersion: () => MOD_MIN_CLAUDE_VERSION,
    engine: () => f.engine,
    send: () => undefined,
    sleep: async () => new Promise(() => undefined),
    sessionId: () => "session",
    isSessionOver: async () => false,
    attribute: async () => ({ saved: true }),
  })
  writer.turnStarted("busy")
  const write = (source: string, dedupeKey: string) => {
    const text = addCardMarks(
      "envoy:\n  id: event\n  from: github\n  summary: the build is green",
      { sessionId: "session", source, eventId: "event", dedupeKey },
      "secret",
    )
    const recordName = readCardMarks(text)?.[0]
    if (recordName === undefined) throw new Error("the card carries no mark")
    return writer.writeOnce(f.engine, "event", {
      content: [{ type: "text", text }],
      message: { kind: "card", text },
      recordName,
    })
  }
  expect(await write("dispatch", "issue.CORE-1.c1")).toEqual({
    as: "row",
    uuid: "row-1",
    waits: true,
  })
  expect(await write("dispatch", "agent.session.c1")).toEqual({
    as: "row",
    uuid: "row-1",
    waits: true,
  })
  expect(await write("github", "issue.CORE-1.c1")).toEqual({
    as: "row",
    uuid: "row-2",
    waits: true,
  })
  expect(f.appends()).toBe(2)
})

test.each(["idle", "in a turn"] as const)(
  "a person's prompt whose row Claude Code refuses, sent to a session %s, waits and comes again as one row",
  async (session) => {
    const f = host()
    const read: string[] = []
    const writer = createMessageWriter({
      claudeVersion: () => MOD_TURN_PROMPT_CLAUDE_VERSION,
      engine: () => f.engine,
      send: (event) => {
        if (event.kind === "rows-read") read.push(...event.uuids)
      },
      sleep: async () => new Promise(() => undefined),
      sessionId: () => "session",
      isSessionOver: async () => false,
      attribute: async () => ({ saved: true }),
    })
    const content = [{ type: "text", text: "words" }]
    const write = () =>
      writer.writeOnce(f.engine, "event", {
        eventId: "event",
        content,
        attributionToken: "owned",
        message: { kind: "person", messageId: "person", text: "words" },
      })
    if (session === "in a turn") writer.turnStarted("earlier")
    const written = write()
    await settled()
    const claim = writer.claimRow(content)
    if (claim === undefined) throw new Error("the prompt's row was not claimed")
    writer.rowRefused(claim, "unsaved")
    expect(await written).toEqual({ as: "prompt", waits: true })
    await settled()
    expect(writer.unread()).toEqual(["person"])

    writer.turnStarted("busy")
    expect(await write()).toEqual({ as: "prompt", waits: true })
    writer.stepBegins()()
    await settled()
    expect(f.appends()).toBe(1)
    expect(await write()).toEqual({ as: "row", uuid: "row-1", waits: true })
    writer.stepBegins()()
    writer.modelAnswered()
    expect(read).toEqual([])
    writer.stepBegins()()
    expect(read).toEqual(["row-1"])
    expect(f.appends()).toBe(1)
  },
)

test.each([
  ["with a record", "mark"],
  ["without one", undefined],
] as const)(
  "after an Escape, a card %s is read only by the next request, though its row stands in the conversation",
  async (_, recordName) => {
    const text = cardOf("mark")
    const f = host()
    const engine: WriterHost = {
      ...f.engine,
      rowStands: async () => true,
      storeGet: async () => undefined,
      storeSet: async () => undefined,
    }
    const read: string[] = []
    const writer = createMessageWriter({
      claudeVersion: () => MOD_MIN_CLAUDE_VERSION,
      engine: () => engine,
      send: (event) => {
        if (event.kind === "rows-read") read.push(...event.uuids)
      },
      sleep: async () => new Promise(() => undefined),
      sessionId: () => "session",
      isSessionOver: async () => false,
      attribute: async () => ({ saved: true }),
    })
    writer.turnStarted("busy")
    writer.stepBegins()()
    await writer.writeOnce(engine, "event", {
      content: [{ type: "text", text }],
      message: { kind: "card", text },
      ...(recordName === undefined ? {} : { recordName }),
    })
    writer.responded("answer")
    writer.modelAnswered()
    await writer.turnEnded("busy", "aborted")
    expect(read).toEqual([])

    await writer.promptEnters()
    writer.turnStarted("next")
    writer.stepBegins()()
    await settled()
    expect(read).toEqual(["row-1"])
  },
)

test("an event is written again once its conversation was left, since only the stored rows come back", async () => {
  const f = host()
  const held = Promise.withResolvers<void>()
  const engine: WriterHost = {
    ...f.engine,
    async append(input) {
      const row = await f.engine.append(input)
      if (f.appends() === 2) await held.promise
      return row
    },
  }
  const writer = createMessageWriter({
    claudeVersion: () => MOD_MIN_CLAUDE_VERSION,
    engine: () => engine,
    send: () => undefined,
    sleep: async () => new Promise(() => undefined),
    sessionId: () => "session",
    isSessionOver: async () => false,
    attribute: async () => ({ saved: true }),
  })
  const write = (eventId: string) =>
    writer.writeOnce(engine, eventId, {
      content: [{ type: "text", text: eventId }],
      attributionToken: eventId,
      message: { kind: "person", messageId: eventId, text: eventId },
    })
  writer.turnStarted("busy")
  expect(await write("earlier")).toEqual({ as: "row", uuid: "row-1", waits: true })
  expect(await write("earlier")).toEqual({ as: "row", uuid: "row-1", waits: true })
  const leaving = write("leaving")
  await until("the append that the conversation's end finds under way", () => f.appends() === 2)
  writer.sessionEnded()
  held.resolve()
  expect(await leaving).toEqual({ as: "row", uuid: "row-2", waits: true })
  writer.turnStarted("busy again")
  expect(await write("earlier")).toEqual({ as: "row", uuid: "row-3", waits: true })
  expect(await write("leaving")).toEqual({ as: "row", uuid: "row-4", waits: true })
})

const noteOf = (token: string) =>
  ({
    "before-write": { token, door: "note", phase: "before-write" },
    "after-write": { token, door: "note", phase: "after-write", uuid: "row-1" },
  }) as const

test.each([
  ["before-write", "ends", { saved: true }],
  ["before-write", "fails", { saved: false, ended: true }],
  ["after-write", "ends", { saved: true }],
  ["after-write", "fails", { saved: false }],
] as const)("a row whose save %s %s is answered with %p", async (phase, save, answer) => {
  const warned: string[] = []
  const sent = Promise.withResolvers<string | undefined>()
  const session = modSession({
    link: {
      connected: () => true,
      async request(_call, args) {
        sent.resolve((args as ModCallArguments["session.message"]).attributionToken)
        return { as: "row", uuid: "row-1", waits: true } as never
      },
    },
    warn: (text) => warned.push(text),
  })
  const saves = async (): Promise<void> => {
    if (save === "fails") throw new Error("no space left")
  }
  await session.deliver({
    attribute: saves,
    content: [],
    messageId: "message-1",
    saveAttempt: saves,
    text: "Ship it.",
  })
  const token = await sent.promise
  if (token === undefined) throw new Error("the message went out without its token")
  expect(await session.attributeRow(noteOf("another")[phase])).toEqual({ saved: false })
  expect(warned).toEqual([])
  expect(await session.attributeRow(noteOf(token)[phase])).toEqual(answer)
  expect(warned).toEqual(save === "fails" ? [expect.stringContaining("no space left")] : [])
})

async function handedOver(
  kind: "card" | "person's message",
  attribute: () => Promise<void> = async () => undefined,
) {
  const sent = Promise.withResolvers<string | undefined>()
  const session = modSession({
    link: {
      connected: () => true,
      async request(_call, args) {
        sent.resolve((args as ModCallArguments["session.message"]).attributionToken)
        return { as: "row", uuid: "held-1", waits: true } as never
      },
    },
    warn: () => undefined,
  })
  let stopped: Error | undefined
  const input = {
    content: [],
    mayWrite: async () => {
      if (stopped !== undefined) throw stopped
    },
    text: cardOf("mark"),
  }
  const { end } =
    kind === "card"
      ? await session.show(input)
      : await session.deliver({
          ...input,
          attribute,
          messageId: "message-1",
          saveAttempt: async () => undefined,
        })
  const token = await sent.promise
  if (token === undefined) throw new Error("the message went out without its token")
  return {
    end,
    session,
    stop: (error = new Error("a Stop ended this message")) => {
      stopped = error
    },
    token,
  }
}

test.each(["card", "person's message"] as const)(
  "a %s that the mod gives back is not handled, so Envoy sends it again",
  async (kind) => {
    const { end, session } = await handedOver(kind)
    session.observe({
      kind: "rows-given-back",
      uuids: kind === "card" ? ["held-1"] : [],
      messageIds: kind === "card" ? [] : ["message-1"],
    })
    await expect(end).rejects.toThrow("Claude Code refused the message's row")
  },
)

test.each([
  ["this server", "refused"],
  ["the server before it", "taken"],
] as const)("a person's message that the mod gave back to %s is %s here", async (to, outcome) => {
  const { end, session, token } = await handedOver("person's message")
  session.observe({
    kind: "rows-given-back",
    uuids: [],
    messageIds: ["message-1"],
    tokens: [to === "this server" ? token : "another"],
  })
  session.observe({ kind: "rows-read", uuids: ["held-1"] })
  expect(await end?.catch(() => "refused" as const)).toBe(outcome)
})

const promptOf = (token: string) =>
  ({ token, uuid: "row-1", door: "prompt", submitted: true, phase: "before-next" }) as const

const REFUSED = { saved: false, ended: true } as const

test.each(["card", "person's message"] as const)(
  "a %s whose append was refused is not written again once a Stop has ended it",
  async (kind) => {
    const { end, session, stop, token } = await handedOver(kind)
    const ask = noteOf(token)["before-write"]
    expect(await session.attributeRow(ask)).toEqual({ saved: true })
    stop()
    expect(await session.attributeRow(ask)).toEqual(REFUSED)
    await expect(end).rejects.toThrow("a Stop ended this message")
  },
)

test.each(["card", "person's message"] as const)(
  "a %s that Claude Code lets in after its Stop may not keep its words, also where its row was saved before",
  async (kind) => {
    const late = await handedOver(kind)
    late.stop()
    expect(await late.session.attributeRow(promptOf(late.token))).toEqual(REFUSED)
    await expect(late.end).rejects.toThrow("a Stop ended this message")

    const again = await handedOver(kind)
    expect(await again.session.attributeRow(promptOf(again.token))).toEqual({ saved: true })
    again.stop()
    expect(await again.session.attributeRow(promptOf(again.token))).toEqual(REFUSED)
  },
)

test("a prompt whose Stop ends while its row is being saved may not keep its words", async () => {
  const release = Promise.withResolvers<void>()
  const late = await handedOver("person's message", () => release.promise)
  const answer = late.session.attributeRow(promptOf(late.token))
  await settled()
  late.stop()
  release.resolve()
  expect(await answer).toEqual(REFUSED)
})

test("the mod is told that a person took a message back only where a Stop refused its line", async () => {
  const answers: unknown[] = []
  for (const error of [new MessageStopped(), new Error("another process holds the session")]) {
    const { session, stop, token } = await handedOver("person's message")
    stop(error)
    answers.push(await session.attributeRow(promptOf(token)))
  }
  expect(answers).toEqual([{ ...REFUSED, stopped: true }, REFUSED])
})

const markedCard = (eventId: string): string =>
  addCardMarks(
    `envoy:\n  id: ${eventId}\n  from: other\n  message: the build is green`,
    { sessionId: "session", source: "agent", eventId, sender: "other", wordsDigest: eventId },
    "secret",
  )

function behindALine(
  kind: "card" | "person's message",
  front: "a status line" | "an agent's card",
) {
  const f = host()
  const lines: string[] = []
  const asked: (readonly [phase: string, isSaved: boolean])[] = []
  const warned: string[] = []
  const written = Promise.withResolvers<void>()
  const each: { ask: (phase: string) => Promise<void> } = { ask: async () => undefined }
  let isStopped = false
  const engine: WriterHost = {
    ...f.engine,
    async append(input) {
      const text = input.message.content.map((block) => String(block["text"])).join("\n")
      lines.push(text)
      if (text === ahead) await written.promise
      return await f.engine.append(input)
    },
  }
  const session = modSession({
    link: {
      connected: () => true,
      async request(_call, given) {
        const args = given as ModCallArguments["session.message"]
        const name = args.eventId ?? args.recordName
        const answer = await (name === undefined
          ? writer.writeMessage(engine, args)
          : writer.writeOnce(engine, name, args))
        return answer as never
      },
    },
    warn: (text) => warned.push(text),
  })
  const writer = createMessageWriter({
    claudeVersion: () => MOD_MIN_CLAUDE_VERSION,
    engine: () => engine,
    send: () => undefined,
    sleep: async () => new Promise(() => undefined),
    sessionId: () => "session",
    isSessionOver: async () => false,
    attribute: async (row) => {
      await each.ask(row.phase)
      const answer = await session.attributeRow(row)
      asked.push([row.phase, answer.saved])
      return answer
    },
  })
  writer.turnStarted("busy")
  const ahead = markedCard("ahead")
  const text = markedCard("behind")
  const input = {
    content: [{ type: "text", text }],
    mayWrite: async () => {
      if (isStopped) throw new Error("a Stop ended this message")
    },
    text,
  }
  const send = async (): Promise<unknown> =>
    kind === "card"
      ? await session.show(input)
      : await session.deliver({
          ...input,
          attribute: async () => undefined,
          eventId: "event",
          messageId: "message-1",
          saveAttempt: async () => undefined,
        })
  return {
    asked,
    each,
    lines,
    send,
    sendAhead: async (): Promise<unknown> =>
      front === "a status line"
        ? await session.showStatus(ahead)
        : await session.show({ content: [{ type: "text", text: ahead }], text: ahead }),
    aheadWritten: () => written.resolve(),
    ahead,
    stop: () => {
      isStopped = true
    },
    text,
    warned,
  }
}

const BEHIND = [
  ["card", "a status line"],
  ["person's message", "a status line"],
  ["person's message", "an agent's card"],
] as const

test.each(BEHIND)(
  "a %s that waits behind %s is not written once a Stop has ended it",
  async (kind, front) => {
    const { ahead, asked, lines, warned, ...f } = behindALine(kind, front)
    const first = f.sendAhead()
    await settled()
    const sent = f.send()
    await settled()
    expect(lines).toEqual([ahead])
    f.stop()
    f.aheadWritten()
    await Promise.allSettled([first, sent])
    expect(lines).toEqual([ahead])
    expect(asked).toEqual([["before-write", false]])
    expect(warned).toEqual([expect.stringContaining("a Stop ended this message")])
    await first
    await expect(sent).rejects.toThrow()
  },
)

test.each(BEHIND)(
  "a %s behind %s is written after it, and keeps its row where its Stop ends only then",
  async (kind, front) => {
    const { ahead, asked, each, lines, text, ...f } = behindALine(kind, front)
    each.ask = async (phase) => {
      if (phase === "after-write") f.stop()
    }
    const first = f.sendAhead()
    await settled()
    const sent = f.send()
    await settled()
    f.aheadWritten()
    await Promise.all([first, sent])
    expect(lines).toEqual([ahead, text])
    expect(asked).toEqual([
      ["before-write", true],
      ["after-write", true],
    ])
  },
)

test("a line that comes while the server is asked about a card goes first, and the card is asked about again", async () => {
  const { ahead, asked, each, lines, ...f } = behindALine("card", "a status line")
  const reached = Promise.withResolvers<void>()
  each.ask = () => reached.promise
  const sent = f.send()
  await settled()
  const between = f.sendAhead()
  await settled()
  expect(lines).toEqual([ahead])
  reached.resolve()
  await settled()
  f.stop()
  f.aheadWritten()
  await Promise.allSettled([between, sent])
  expect(lines).toEqual([ahead])
  expect(asked).toEqual([
    ["before-write", true],
    ["before-write", false],
  ])
})

const WORDS = "Not that file."

async function lineWaitsForItsSave() {
  const { clock, passes } = heldClock()
  const rig = await startMod({
    clock,
    observe: (event) => own.session.observe(event),
    attribute: (row) => own.session.attributeRow(row),
    submit: async ({ text }) => ({ text }),
  })
  const own: { session: ModSession } = {
    session: modSession({ link: rig.server, warn: () => undefined }),
  }
  const sends = () =>
    own.session.deliver({
      text: WORDS,
      messageId: "m1",
      content: [{ type: "text", text: WORDS }],
      eventId: "e1",
      saveAttempt: async () => undefined,
      attribute: async () => undefined,
    })
  const card = markedCard("e1")
  const sendsCard = () =>
    own.session.show({
      text: card,
      content: [{ type: "text", text: card }],
      eventId: "e1",
      dispatchMessageId: "m1",
      mayWrite: async () => undefined,
    })
  await rig.run("session.start", { cwd: rig.directory, isInteractive: true })
  await rig.run("turn.start", { text: "go", turnId: "turn" })
  const { end } = await sends()
  const save = holdsRequest(rig.engine, MOD_ROUTE_ROW_ATTRIBUTION, rig.server.socketPath)
  const line = rig.enters({ text: WORDS, uuid: "line" })
  await until("the line to wait for its save", save.isHeld)
  return {
    ...rig,
    end,
    line,
    save,
    sends,
    sendsCard,
    unread: async () => (await own.session.stopState(30_000)).unread,
    async startsAgain<Answer>(asks: () => Promise<Answer>): Promise<Answer> {
      await rig.server.close()
      const next = await rig.startServer()
      own.session = modSession({ link: next, warn: () => undefined })
      const answer = asks()
      await untilItComes(passes, next.connected)
      return await answer
    },
    async turnEnds(): Promise<void> {
      await rig.run("turn.complete", {
        answer: "",
        durationMs: 1,
        isAborted: false,
        reason: "answer",
        turnId: "turn",
      })
    },
  }
}

test("a message that the next server repeats while its line waits for its save keeps its words there, and that server hears that it was read", async () => {
  useRowGuard(30_000)
  const { line, request, save, sends, startsAgain, submits, turnEnds } = await lineWaitsForItsSave()
  const { end } = await startsAgain(sends)
  save.goesOn()
  const text = await line
  await request("turn")
  await turnEnds()
  const ended = await end?.catch(() => "goes back")
  expect({ text, ended, prompts: submits.length }).toEqual({
    text: WORDS,
    ended: "taken",
    prompts: 1,
  })
}, 30_000)

test("a message that the next server repeats as a card while its line waits for its save loses its words there", async () => {
  useRowGuard(30_000)
  const { line, save, sendsCard, startsAgain } = await lineWaitsForItsSave()
  const { as } = await startsAgain(sendsCard)
  save.goesOn()
  const text = await line
  expect({ as, hasWords: text.includes(WORDS) }).toEqual({ as: "prompt", hasWords: false })
}, 30_000)

test("the next server hears that a message whose line waits for its save is unread", async () => {
  useRowGuard(30_000)
  const { line, save, startsAgain, unread } = await lineWaitsForItsSave()
  const waiting = await startsAgain(unread)
  save.goesOn()
  await line
  expect(waiting).toEqual(["m1"])
}, 30_000)

test("a message is unread until the save of its line is answered, and that line is then read once", async () => {
  useRowGuard(30_000)
  const { end, events, line, request, save, submits, turnEnds, unread } =
    await lineWaitsForItsSave()
  const waiting = await unread()
  save.goesOn()
  const text = await line
  const left = await unread()
  await request("turn")
  await turnEnds()
  const ended = await end
  const read = events.flatMap((event) => (event.kind === "rows-read" ? event.uuids : []))
  expect({ waiting, text, left, ended, read, prompts: submits.length }).toEqual({
    waiting: ["m1"],
    text: WORDS,
    left: [],
    ended: "taken",
    read: ["line"],
    prompts: 1,
  })
}, 30_000)
