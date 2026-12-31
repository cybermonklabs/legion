import { expect, test } from "bun:test"
import { addCardMarks, readCardMarks } from "@legion/envoy-client/host/card-correlation"
import { until } from "@legion/test-fixtures/wait"
import {
  MOD_MIN_CLAUDE_VERSION,
  MOD_TURN_PROMPT_CLAUDE_VERSION,
  type ModCallArguments,
} from "../hooks/mod-protocol"
import { createMessageWriter, type WriterHost } from "../hooks/mod-writer"
import { modSession } from "../src/mod-session"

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
    writer.rowRefused(claim)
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
  ["with a record is read only by the next request", "mark", []],
  ["without one is read at once", undefined, ["row-1"]],
] as const)(
  "after an Escape, a card %s, though its row stands in the conversation",
  async (_, recordName, readAtOnce) => {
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
    writer.responded()
    writer.modelAnswered()
    await writer.turnEnded("busy", "aborted")
    expect(read).toEqual([...readAtOnce])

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
  let isStopped = false
  const input = {
    content: [],
    mayWrite: async () => {
      if (isStopped) throw new Error("a Stop ended this message")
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
    stop: () => {
      isStopped = true
    },
    token,
  }
}

const promptOf = (token: string) =>
  ({ token, uuid: "row-1", door: "prompt", submitted: true, phase: "before-next" }) as const

const REFUSED = { saved: false, ended: true }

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
  "a %s that Claude Code lets in after its Stop gets no line, also where its row was saved before",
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

test("a prompt whose Stop ends while its row is being saved gets no line", async () => {
  const release = Promise.withResolvers<void>()
  const late = await handedOver("person's message", () => release.promise)
  const answer = late.session.attributeRow(promptOf(late.token))
  await settled()
  late.stop()
  release.resolve()
  expect(await answer).toEqual(REFUSED)
})

test.each(["card", "person's message"] as const)(
  "the line of a %s that stands before its Stop keeps its row",
  async (kind) => {
    const { session, stop, token } = await handedOver(kind)
    const { "after-write": written, "before-write": ask } = noteOf(token)
    expect(await session.attributeRow(ask)).toEqual({ saved: true })
    stop()
    expect(await session.attributeRow(written)).toEqual({ saved: true })
  },
)
