import { expect, test } from "bun:test"
import { settled, until } from "@legion/test-fixtures/wait"
import type {
  EngineInterface,
  SessionAppendHook,
  SessionAppendInput,
  SessionAppendResult,
} from "claude-code"
import { MOD_PLUGIN_NAME } from "../hooks/mod-protocol"
import { STARTED_SESSION, startMod } from "./started-mod"

const WORDS = "Not that file."
const A_MINUTE_MS = 60_000

type Sleep = EngineInterface["clock"]["sleep"]

const rejects: Sleep = () => Promise.reject(new Error("the turn was aborted"))
const endsEarly: Sleep = () => Promise.resolve()

async function loopTurns(): Promise<void> {
  for (let turns = 0; turns < 3; turns += 1) {
    await new Promise((resolve) => setImmediate(resolve))
  }
}

async function whileWaitsBreakOff<Result>(
  { clock }: EngineInterface,
  broken: Sleep,
  work: () => Promise<Result>,
): Promise<Result> {
  const { sleep } = clock
  clock.sleep = broken
  try {
    return await work()
  } finally {
    clock.sleep = sleep
  }
}

test("a message that waits when the session is switched never shows its words in the next session, and ends only the turn it starts itself", async () => {
  const { aborted, directory, engine, hooks, run, server, submits } = await startMod()
  const waits = async () => {
    const answer = await settled(
      "the mod's answer to a message during a turn",
      server.request("session.message", {
        content: [{ type: "text", text: WORDS }],
        message: { kind: "person", messageId: crypto.randomUUID(), text: WORDS },
      }),
    )
    expect(answer).toEqual({ as: "prompt", waits: true })
    expect(submits.at(-1)).toMatchObject({ text: WORDS, wait: false })
  }
  const shown = async (door: SessionAppendInput["door"], deny?: string): Promise<string> => {
    const entered: SessionAppendInput[] = []
    const row: SessionAppendInput = {
      door,
      uuid: `row-${door}`,
      origin: { kind: "plugin", name: MOD_PLUGIN_NAME },
      message: { type: "user", role: "user", content: [{ type: "text", text: WORDS }] },
    }
    await (hooks.get("session.append") as SessionAppendHook)(engine, row, async (e) => {
      entered.push(e)
      return deny === undefined ? { message: e.message, uuid: e.uuid } : { deny }
    })
    return JSON.stringify(entered)
  }
  const ends = (turnId: string) =>
    run("turn.complete", { answer: "", durationMs: 1, isAborted: false, reason: "answer", turnId })

  await run("session.start", { cwd: directory, isInteractive: true })
  await run("turn.start", { text: "go", turnId: "old" })
  await waits()
  await waits()
  await waits()
  await ends("old")
  await run("session.end", { reason: "clear" })

  await shown("prompt", "another plugin refused the row")
  await run("turn.start", { text: "typed at once", turnId: "typed" })
  await ends("typed")
  expect(aborted).toEqual([])

  expect(await shown("prompt")).not.toContain(WORDS)
  await run("turn.start", { text: WORDS, turnId: "of-the-message" })
  expect(aborted).toEqual(["of-the-message"])
  await ends("of-the-message")

  await run("turn.start", { text: "mine", turnId: "of-the-person" })
  expect(await shown("delivery")).not.toContain(WORDS)
  await ends("of-the-person")
  await run("turn.start", { text: "mine too", turnId: "the-next-of-the-person" })
  expect(aborted).toEqual(["of-the-message"])
  expect(await shown("prompt")).toContain(WORDS)
})

test("a row whose hook Claude Code runs before it answers the append is reported once, with its message's id, and not where another plugin refuses it", async () => {
  const uuid = "row-of-the-message"
  let deny: string | undefined
  const { directory, events, run, server } = await startMod({
    version: "2.1.332",
    append: async ({ message }, hooks) => {
      const row = {
        door: "note",
        uuid,
        origin: { kind: "plugin", name: MOD_PLUGIN_NAME },
        message: { ...message, role: "user" },
      }
      const another = {
        ...row,
        uuid: "row-of-another",
        origin: { kind: "plugin", name: "another" },
      }
      for (const e of deny === undefined ? [another, row] : [row]) {
        await (hooks.get("session.append") as (...hook: unknown[]) => Promise<unknown>)(
          undefined,
          e,
          async (passed: unknown) => passed,
        )
      }
      return (deny === undefined ? row : { deny }) as unknown as SessionAppendResult
    },
  })
  await run("session.start", { cwd: directory, isInteractive: true })
  await run("turn.start", { text: "go", turnId: "turn" })
  const send = async (messageId: string) =>
    await server.request("session.message", {
      content: [{ type: "text", text: WORDS }],
      message: { kind: "person", messageId, text: WORDS },
    })
  expect(await send("m1")).toEqual({ as: "row", uuid, waits: true })
  deny = "another plugin refused the row"
  expect(await send("m2")).toEqual({ as: "row", deny })
  await run("turn.complete", {
    answer: "",
    durationMs: 1,
    isAborted: false,
    reason: "answer",
    turnId: "turn",
  })
  await until("the end of the turn", () => events.some(({ kind }) => kind === "turn-complete"))
  expect(events.filter(({ kind }) => kind === "append")).toMatchObject([
    { uuid: "row-of-another" },
    { uuid, wrote: "message", dispatchMessageId: "m1" },
  ])
})

test.each([
  ["ends at once without a piece", [], undefined],
  ["brings a piece", ["row-1"], undefined],
  ["stays open for a minute without a piece", ["row-1"], undefined],
  ["stays open without a piece while its wait is rejected", [], rejects],
  ["stays open without a piece while its wait ends early", [], endsEarly],
] as const)("an aborted step that %s has read %p after a /clear", async (step, read, broken) => {
  let appends = 0
  let session = STARTED_SESSION
  const { directory, engine, events, request, run, server } = await startMod({
    sessionId: () => session,
    async append({ message }) {
      appends += 1
      return { uuid: `row-${appends}`, message: { ...message, isMeta: true, role: "user" } }
    },
  })
  await run("session.start", { cwd: directory, isInteractive: true })
  await run("turn.start", { text: "go", turnId: "turn" })
  await request("turn")
  const card = { kind: "card", text: WORDS } as const
  const content = [{ type: "text", text: WORDS }]
  const answer = await server.request("session.message", { content, message: card })
  expect(answer).toEqual({ as: "row", uuid: "row-1", waits: true })
  const next = () =>
    request("turn", async function* () {
      if (step === "brings a piece") yield { kind: "text", index: 0, text: "ready" }
      if (step === "stays open for a minute without a piece") await engine.clock.sleep(A_MINUTE_MS)
      if (broken !== undefined) await loopTurns()
    })
  await (broken === undefined ? next() : whileWaitsBreakOff(engine, broken, next))
  await run("turn.complete", {
    answer: "",
    durationMs: 1,
    isAborted: true,
    reason: "aborted",
    turnId: "turn",
  })
  session = "after-the-clear"
  await run("session.end", { reason: "clear" })
  await until("the end of the session", () => events.some(({ kind }) => kind === "session-end"))
  expect(events.flatMap((e) => (e.kind === "rows-read" ? e.uuids : []))).toEqual([...read])
})

test.each([
  ["was rejected", rejects],
  ["ended early", endsEarly],
] as const)("a row that comes after its wait %s still waits for a request", async (_, broken) => {
  const { directory, engine, hooks, run, server, submits } = await startMod({
    submit: async ({ text }) => ({ text }),
  })
  await run("session.start", { cwd: directory, isInteractive: true })
  const answer = await whileWaitsBreakOff(engine, broken, async () => {
    const answered = server.request("session.message", {
      content: [{ type: "text", text: WORDS }],
      message: { kind: "card", text: WORDS },
    })
    await until("the prompt", () => submits.length > 0)
    await loopTurns()
    const row: SessionAppendInput = {
      door: "prompt",
      uuid: "row-of-the-prompt",
      origin: { kind: "plugin", name: MOD_PLUGIN_NAME },
      message: { type: "user", role: "user", content: [{ type: "text", text: WORDS }] },
    }
    await (hooks.get("session.append") as SessionAppendHook)(engine, row, async (e) => e)
    return await answered
  })
  expect(answer).toEqual({ as: "row", uuid: "row-of-the-prompt", waits: true })
})

test("a card that comes after a refused request is not read by the next one, however long the model is silent", async () => {
  const { directory, engine, events, request, run, server } = await startMod({
    append: async ({ message }) => ({
      uuid: "row-1",
      message: { ...message, isMeta: true, role: "user" },
    }),
  })
  await run("session.start", { cwd: directory, isInteractive: true })
  await run("turn.start", { text: "go", turnId: "turn" })
  await request("turn", async function* () {
    yield { kind: "engine", ref: 1 }
  })
  await server.request("session.message", {
    content: [{ type: "text", text: WORDS }],
    message: { kind: "card", text: WORDS },
  })
  await request("turn", async function* () {
    await engine.clock.sleep(A_MINUTE_MS)
  })
  await run("turn.complete", {
    answer: "",
    durationMs: 1,
    isAborted: true,
    reason: "aborted",
    turnId: "turn",
  })
  await until("the end of the turn", () => events.some(({ kind }) => kind === "turn-complete"))
  expect(events.filter(({ kind }) => kind === "rows-read")).toEqual([])
})

test("a quote that Claude Code enters only after the model has read its card is refused", async () => {
  const { directory, engine, hooks, request, run, server, submits } = await startMod({
    append: async ({ message }) => ({
      uuid: "row-1",
      message: { ...message, isMeta: true, role: "user" },
    }),
    submit: async ({ text }) => ({ text }),
  })
  const enters = async (at: number) => {
    const row: SessionAppendInput = {
      door: "prompt",
      uuid: `quote-${at}`,
      origin: { kind: "plugin", name: MOD_PLUGIN_NAME },
      message: {
        type: "user",
        role: "user",
        content: [{ type: "text", text: submits[at]?.text ?? "" }],
      },
    }
    return await (hooks.get("session.append") as SessionAppendHook)(engine, row, async (e) => e)
  }
  const ends = (turnId: string, reason: "answer" | "error") =>
    run("turn.complete", { answer: "", durationMs: 1, isAborted: false, reason, turnId })

  await run("session.start", { cwd: directory, isInteractive: true })
  await run("turn.start", { text: "go", turnId: "turn" })
  await server.request("session.message", {
    content: [{ type: "text", text: WORDS }],
    message: { kind: "card", text: WORDS },
  })
  await ends("turn", "error")
  await until("the second quote", () => submits.length > 1)

  expect(await enters(0)).toMatchObject({ uuid: "quote-0" })
  await run("turn.start", { text: "", turnId: "of the quote" })
  await request("of the quote", async function* () {
    yield { kind: "engine", ref: 1 }
  })
  await ends("of the quote", "answer")
  expect(await enters(1)).toEqual({ deny: expect.any(String) })
})

const LINES: readonly (readonly [string, readonly string[], readonly string[]])[] = [
  ["above", ["row-1", "answer"], ["row-1"]],
  ["below", ["answer", "row-1"], []],
]

test.each(LINES)(
  "a card whose line Claude Code names %s the answer of its turn, in the order %p, has read %p at that turn's end",
  async (_, named, read) => {
    const { directory, events, request, run, server } = await startMod({
      append: async ({ message }) => ({
        uuid: "row-1",
        message: { ...message, isMeta: true, role: "user" },
      }),
      messages: async ({ after }) =>
        named.slice(named.indexOf(after) + 1).map((uuid) => ({ uuid })),
    })
    await run("session.start", { cwd: directory, isInteractive: true })
    await run("turn.start", { text: "go", turnId: "turn" })
    await server.request("session.message", {
      content: [{ type: "text", text: WORDS }],
      message: { kind: "card", text: WORDS },
    })
    await request("turn")
    await run("session.append", {
      door: "response",
      uuid: "answer",
      origin: { kind: "model" },
      message: { type: "assistant", role: "assistant", content: [{ type: "text", text: "ready" }] },
    })
    await run("turn.complete", {
      answer: "ready",
      durationMs: 1,
      isAborted: false,
      reason: "answer",
      turnId: "turn",
    })
    await until("the end of the turn", () => events.some(({ kind }) => kind === "turn-complete"))
    const ended = events.flatMap((event) => (event.kind === "rows-read" ? event.uuids : []))
    expect(ended).toEqual([...read])
  },
)

const COMPACTED = { deny: "the row is behind the last compaction" }

const PLACES: readonly (readonly [string, readonly string[], number])[] = [
  ["above that turn's last answer", ["row-1", "answer"], 0],
  ["below that turn's last answer", ["answer", "row-1"], 1],
  ["nowhere, since a compaction left it behind", ["answer"], 0],
]

test.each(PLACES)(
  "a card that a later step counted, and whose row stands %s, in %p, starts %p more turns",
  async (_, rows, turns) => {
    const { directory, events, request, run, server, submits } = await startMod({
      append: async ({ message }) => ({
        uuid: "row-1",
        message: { ...message, isMeta: true, role: "user" },
      }),
      messages: async ({ after }) =>
        rows.includes(after)
          ? rows.slice(rows.indexOf(after) + 1).map((uuid) => ({ uuid }))
          : COMPACTED,
    })
    const answers = async (uuid: string) =>
      await run("session.append", {
        door: "response",
        uuid,
        origin: { kind: "model" },
        message: { type: "assistant", role: "assistant", content: [{ type: "text", text: "so" }] },
      })
    await run("session.start", { cwd: directory, isInteractive: true })
    await run("turn.start", { text: "go", turnId: "turn" })
    await request("turn")
    await answers("first answer")
    await server.request("session.message", {
      content: [{ type: "text", text: WORDS }],
      message: { kind: "card", text: WORDS },
    })
    await request("turn")
    await answers("answer")
    await run("turn.complete", {
      answer: "so",
      durationMs: 1,
      isAborted: false,
      reason: "answer",
      turnId: "turn",
    })
    await until("the end of the turn", () => events.some(({ kind }) => kind === "turn-complete"))
    expect(events.flatMap((e) => (e.kind === "rows-read" ? e.uuids : []))).toEqual(["row-1"])
    expect(submits).toHaveLength(turns)
  },
)

test("two cards that wait at a turn's end are in its one quote, though the second one's copy stands below the first one's", async () => {
  const rows: string[] = []
  const waiting: string[] = []
  const cards = ["the first card", "the second card"]
  const { directory, events, request, run, server, submits } = await startMod({
    append: async ({ message }) => {
      const uuid = `row-${waiting.length + 1}`
      waiting.push(uuid)
      return { uuid, message: { ...message, isMeta: true, role: "user" } }
    },
    messages: async ({ after }) =>
      (rows.includes(after) ? rows.slice(rows.indexOf(after) + 1) : []).map((uuid) => ({ uuid })),
  })
  await run("session.start", { cwd: directory, isInteractive: true })
  await run("turn.start", { text: "go", turnId: "turn" })
  for (const text of cards) {
    await server.request("session.message", {
      content: [{ type: "text", text }],
      message: { kind: "card", text },
    })
  }
  await request("turn")
  await run("session.append", {
    door: "response",
    uuid: "answer",
    origin: { kind: "model" },
    message: { type: "assistant", role: "assistant", content: [{ type: "text", text: "ready" }] },
  })
  rows.push("answer", ...waiting)
  await run("turn.complete", {
    answer: "ready",
    durationMs: 1,
    isAborted: false,
    reason: "answer",
    turnId: "turn",
  })
  await until("the end of the turn", () => events.some(({ kind }) => kind === "turn-complete"))
  expect(events.filter(({ kind }) => kind === "rows-read")).toEqual([])
  expect(submits.map(({ text }) => cards.filter((card) => text.includes(card)))).toEqual([cards])
})

test("a message is handed back only while its session is the one that Claude Code left, however long a resume takes", async () => {
  let session = STARTED_SESSION
  let reads = 0
  let arrives: { readonly id: string; readonly atRead: number } | undefined
  const { directory, run, server, submits } = await startMod({
    sessionId: () => {
      reads += 1
      if (arrives !== undefined && reads >= arrives.atRead) session = arrives.id
      return session
    },
  })
  const leaveFor = async (id: string) => {
    arrives = { id, atRead: reads + 40 }
    await run("session.end", { reason: "resume" })
  }
  const send = async (sessionId: string) =>
    await Promise.race([
      server
        .request("session.message", {
          content: [{ type: "text", text: WORDS }],
          message: { kind: "person", messageId: crypto.randomUUID(), text: WORDS },
          sessionId,
        })
        .then(() => "answered"),
      until("a prompt", () => submits.length > 0).then(() => "written"),
    ])
  await run("session.start", { cwd: directory, isInteractive: true })

  await leaveFor("another")
  expect(await send(STARTED_SESSION)).toBe("answered")
  await leaveFor("a third")
  expect(await send(STARTED_SESSION)).toBe("answered")
  expect(submits).toEqual([])
  await leaveFor(STARTED_SESSION)
  expect(await send(STARTED_SESSION)).toBe("written")
})
