import { expect, test } from "bun:test"
import { stat } from "node:fs/promises"
import { join } from "node:path"
import { useRowGuard } from "@legion/test-fixtures/deadline"
import { settled, until } from "@legion/test-fixtures/wait"
import type {
  EngineInterface,
  PromptSubmitResult,
  SessionAppendHook,
  SessionAppendInput,
  SessionAppendResult,
} from "claude-code"
import {
  MOD_INSTANCE_HEADER,
  MOD_PLUGIN_NAME,
  MOD_ROUTE_EVENTS,
  MOD_ROUTE_HEALTH,
  MOD_ROUTE_LEAVE,
  MOD_ROUTE_REQUESTS,
  MOD_ROUTE_RESULTS,
  MOD_ROUTE_ROW_ATTRIBUTION,
  MOD_STATUS_TAKEN,
  MOD_URL_BASE,
  type ModEvent,
  type ModRowAttributionAnswer,
  RECOVERY_MARKER_PREFIX,
} from "../hooks/mod-protocol"
import type { ModHolder } from "../src/mod-holder"
import type { ModLink } from "../src/mod-link"
import { writeSessionHandoff } from "../src/session-identity"
import { sessionModSocket } from "./mod-socket-scratch"
import {
  A_MINUTE_MS,
  A_SECOND_MS,
  comesWithinAMinute,
  heldClock,
  holdsRequest,
  isAnswerLimit,
  losesOnePost,
  STARTED_SESSION,
  startMod,
  untilItComes,
} from "./started-mod"

const WORDS = "Not that file."
const TOOL_RESULT = {
  door: "tool-result",
  uuid: "result",
  origin: { kind: "tool", tool: "Bash" },
  message: { type: "user", role: "user", content: [] },
} as const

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
  let session = STARTED_SESSION
  const { aborted, directory, engine, hooks, run, server, submits } = await startMod({
    sessionId: () => session,
  })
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
  const shown = async (door: SessionAppendInput["door"]): Promise<string> => {
    const entered: SessionAppendInput[] = []
    const row: SessionAppendInput = {
      door,
      uuid: `row-${door}`,
      origin: { kind: "plugin", name: MOD_PLUGIN_NAME },
      message: { type: "user", role: "user", content: [{ type: "text", text: WORDS }] },
    }
    await (hooks.get("session.append") as SessionAppendHook)(engine, row, async (e) => {
      entered.push(e)
      return { message: e.message, uuid: e.uuid }
    })
    return JSON.stringify(entered)
  }
  const ends = (turnId: string) =>
    run("turn.complete", { answer: "", durationMs: 1, isAborted: false, reason: "answer", turnId })

  await run("session.start", { cwd: directory, isInteractive: true })
  await run("turn.start", { text: "go", turnId: "old" })
  await waits()
  await waits()
  await ends("old")
  session = "after-the-clear"
  await run("session.end", { reason: "clear" })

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
  expect(answer).toEqual({ as: "row", uuid: expect.any(String), waits: true })
  await run("session.append", TOOL_RESULT)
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
  const uuids = events.flatMap((e) => (e.kind === "rows-read" ? e.uuids : []))
  expect(uuids).toEqual(read.flatMap(() => answer.uuid ?? []))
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
  // biome-ignore lint/correctness/useYield: This request waits without yielding a model chunk.
  await request("turn", async function* () {
    await engine.clock.sleep(A_MINUTE_MS)
    yield* []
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

test("a quote that Claude Code enters only after the model has read its card goes in without the card's words", async () => {
  const { aborted, directory, enters, events, request, run, server, submits } = await startMod({
    append: async ({ message }) => ({
      uuid: "row-1",
      message: { ...message, isMeta: true, role: "user" },
    }),
    submit: async ({ text }) => ({ text }),
  })
  const quoted = (at: number) => enters({ text: submits[at]?.text ?? "", uuid: `quote-${at}` })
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

  expect(await quoted(0)).toContain(WORDS)
  await run("turn.start", { text: "", turnId: "of the quote" })
  await request("of the quote", async function* () {
    yield { kind: "engine", ref: 1 }
  })
  await ends("of the quote", "answer")
  expect(await quoted(1)).not.toContain(WORDS)
  await run("turn.start", { text: "", turnId: "of the second quote" })
  expect(aborted).toEqual([])
  const reported = () => events.filter((e) => e.kind === "append" && e.uuid === "quote-1")
  await until("the report of the second quote", () => reported().length > 0)
  expect(reported()).toMatchObject([{ wrote: "pointer" }])
})

test("a card that comes too late for its turn is read once where a typed prompt waits, and its quote starts one turn without its words", async () => {
  const lines: string[] = []
  const { directory, enters, events, request, run, server, submits } = await startMod({
    clock: heldClock().clock,
    append: async ({ message }) => {
      lines.push(JSON.stringify(message.content))
      return { uuid: "row-1", message: { ...message, isMeta: true, role: "user" } }
    },
    submit: async ({ text }) => ({ text }),
  })
  const ends = (turnId: string) =>
    run("turn.complete", { answer: "", durationMs: 1, isAborted: false, reason: "answer", turnId })
  await run("session.start", { cwd: directory, isInteractive: true })
  await run("turn.start", { text: "go", turnId: "turn" })
  await request("turn", async function* () {
    yield { kind: "text", index: 0, text: "ready" }
    await run("prompt.submit", { text: "typed", origin: { kind: "composer" }, turnId: "turn" })
    await server.request("session.message", {
      content: [{ type: "text", text: WORDS }],
      message: { kind: "card", text: WORDS },
    })
  })
  await ends("turn")
  expect(submits).toHaveLength(1)

  lines.push(await enters({ text: "typed", uuid: "typed", origin: { kind: "composer" } }))
  await run("turn.start", { text: "typed", turnId: "of the person" })
  await request("of the person")
  await ends("of the person")
  lines.push(await enters({ text: submits[0]?.text ?? "", uuid: "quote" }))
  await run("turn.start", { text: "", turnId: "of the quote" })
  await request("of the quote")
  await ends("of the quote")
  await until(
    "the end of the last turn",
    () => events.filter(({ kind }) => kind === "turn-complete").length === 3,
  )
  expect(lines.filter((line) => line.includes(WORDS))).toHaveLength(1)
  expect(submits).toHaveLength(1)
})

test("a card that comes too late for its turn starts the next one at once, though a background agent is still at work", async () => {
  const { directory, request, run, server, submits } = await startMod({
    append: async ({ message }) => ({
      uuid: "row-1",
      message: { ...message, isMeta: true, role: "user" },
    }),
  })
  await run("session.start", { cwd: directory, isInteractive: true })
  await run("turn.start", { text: "go", turnId: "turn" })
  await run("turn.start", { text: "look", turnId: "of the agent", agentId: "agent" })
  await request("turn", async function* () {
    yield { kind: "text", index: 0, text: "ready" }
    await server.request("session.message", {
      content: [{ type: "text", text: WORDS }],
      message: { kind: "card", text: WORDS },
    })
  })
  await run("turn.complete", {
    answer: "ready",
    durationMs: 1,
    isAborted: false,
    reason: "answer",
    turnId: "turn",
  })
  expect(submits).toEqual([{ text: expect.stringContaining(WORDS) }])
})

const PERSON = {
  content: [{ type: "text", text: WORDS }],
  message: { kind: "person", messageId: "m1", text: WORDS },
  eventId: "e1",
  attributionToken: "owned",
} as const

const CARD = {
  content: [{ type: "text", text: WORDS }],
  message: { kind: "card", text: WORDS },
  eventId: "e2",
} as const

test.each(["starts the turn", "enters the running turn"] as const)(
  "a Stop names a message as not run only where no line held its words, as its prompt %s and the save of its line fails",
  async (how) => {
    const stopping = Promise.withResolvers<void>()
    const lines: string[] = []
    let appends = 0
    const { directory, events, request, run, server } = await startMod({
      clock: heldClock().clock,
      attribute: async ({ phase }) => ({ saved: phase !== "before-next" }),
      append: async ({ message }) => {
        appends += 1
        return { uuid: `row-${appends}`, message: { ...message, isMeta: true, role: "user" } }
      },
      submit: async ({ text }, claude) => {
        if (how === "enters the running turn") await stopping.promise
        lines.push(await claude.enters({ text, uuid: "line" }))
        if (how === "starts the turn") await claude.run("turn.start", { text, turnId: "turn" })
        return { text }
      },
    })
    await run("session.start", { cwd: directory, isInteractive: true })
    if (how === "enters the running turn") await run("turn.start", { text: "go", turnId: "turn" })
    expect(await server.request("session.message", PERSON)).toEqual({ as: "prompt", waits: true })
    if (how === "starts the turn") {
      await request("turn")
      await until("the row that follows the line", () => appends > 0)
    }
    expect(
      await server.request("session.withdraw", {
        turnId: "turn",
        token: "stop",
        deadline: Date.now() + A_MINUTE_MS,
        waiting: [],
      }),
    ).toEqual({ armed: true })
    stopping.resolve()
    await until("the line of the prompt", () => lines.length > 0)
    await run("turn.complete", {
      answer: "",
      durationMs: 1,
      isAborted: true,
      reason: "aborted",
      turnId: "turn",
    })
    await until("the end of the turn", () => events.some(({ kind }) => kind === "turn-complete"))
    const notRun = events.flatMap((e) =>
      e.kind === "turn-complete" ? (e.stop?.withdrawn ?? []) : [],
    )
    expect({ hasWords: lines.some((line) => line.includes(WORDS)), notRun }).toEqual({
      hasWords: false,
      notRun: ["m1"],
    })
  },
)

test("the line of a message that a person took back says so, and one that only could not be saved does not", async () => {
  const { clock } = heldClock()
  const lineOf = async (answer: ModRowAttributionAnswer) => {
    const lines: string[] = []
    const { directory, request, run, server } = await startMod({
      clock,
      attribute: async () => answer,
      submit: async ({ text }, claude) => {
        lines.push(await claude.enters({ text, uuid: "line" }))
        await claude.run("turn.start", { text, turnId: "turn" })
        return { text }
      },
    })
    await run("session.start", { cwd: directory, isInteractive: true })
    await server.request("session.message", PERSON)
    await request("turn")
    return lines.join()
  }
  const stopped = await lineOf({ saved: false, ended: true, stopped: true })
  const unsaved = await lineOf({ saved: false, ended: true })
  expect([stopped, unsaved].filter((line) => line.includes(WORDS))).toEqual([])
  expect(stopped).not.toBe(unsaved)
})

test("the line of a message is the message's own where an Escape breaks the wait for it while the server does not answer", async () => {
  const { clock, breaks } = heldClock()
  const { directory, engine, enters, run, server, submits } = await startMod({
    clock,
    submit: async ({ text }) => ({ text }),
  })
  await run("session.start", { cwd: directory, isInteractive: true })
  const written = server.request("session.message", {
    content: [{ type: "text", text: WORDS }],
    message: { kind: "person", messageId: "m1", text: WORDS },
  })
  await until("the message's prompt", () => submits.length > 0)
  await loopTurns()

  const { fetch } = engine.http
  engine.http.fetch = (url, init) =>
    url.endsWith(MOD_ROUTE_HEALTH) ? Promise.reject(new Error("no server")) : fetch(url, init)
  breaks(500)
  await loopTurns()
  engine.http.fetch = fetch
  await enters({ text: WORDS, uuid: "line" })
  expect(await written).toEqual({ as: "row", uuid: "line", waits: true })
})

async function postOfAnotherMod(
  { http }: EngineInterface,
  server: ModLink,
  sessionId = STARTED_SESSION,
): Promise<number> {
  const { status } = await http.fetch(`${MOD_URL_BASE}${MOD_ROUTE_EVENTS}`, {
    method: "POST",
    headers: { [MOD_INSTANCE_HEADER]: "the other process" },
    body: JSON.stringify({ events: [{ kind: "session-id", sessionId }] }),
    socketPath: server.socketPath,
  })
  return status
}

async function afterAnAbsence(isInteractive: boolean) {
  const { clock, passes } = heldClock()
  const entered = Promise.withResolvers<void>()
  const mod = await startMod({
    clock,
    submit: async ({ text }) => {
      await entered.promise
      return { text }
    },
  })
  const { directory, engine, enters, run, server, submits } = mod
  const { fetch } = engine.http
  let sights = 0
  engine.http.fetch = async (url, init) => {
    const response = await fetch(url, init)
    if (url.endsWith(MOD_ROUTE_HEALTH)) sights += 1
    return response
  }
  await run("session.start", { cwd: directory, isInteractive })
  void server.request("session.message", PERSON).catch(() => undefined)
  await until("the message's prompt", () => submits.length > 0)
  await server.close()
  sights = 0
  let hasLine = false
  void enters({ text: WORDS, uuid: "line" }).then(() => {
    hasLine = true
    entered.resolve()
  })
  await until("the mod to stop waiting for its server", () => {
    passes(A_SECOND_MS)
    return hasLine
  })
  passes(A_MINUTE_MS)
  return { ...mod, passes, sights: () => sights }
}

test.each([
  ["a terminal", true],
  ["a headless session", false],
] as const)(
  "the mod of %s takes a server that comes back after over a minute: %p",
  async (_, isInteractive) => {
    const { passes, startServer } = await afterAnAbsence(isInteractive)
    const server = await startServer()
    if (isInteractive) await untilItComes(passes, server.connected)
    else expect(await comesWithinAMinute(passes, server.connected)).toBe(false)
  },
)

test("a mod whose server was away leaves the server of another process on its session to the mod of that process", async () => {
  const { engine, passes, sights, startServer } = await afterAnAbsence(true)
  const server = await startServer()
  await until("the mod to see the server", () => {
    if (sights() === 0) passes(A_SECOND_MS)
    return sights() > 0
  })
  await loopTurns()
  expect(await postOfAnotherMod(engine, server)).toBe(200)
})

test("a message that the mod had not answered when its server went away enters the running turn from the next server", async () => {
  const { passes, run, startServer, submits } = await afterAnAbsence(true)
  await run("turn.start", { text: WORDS, turnId: "turn" })
  const server = await startServer()
  await until("the mod to take the server", () => {
    passes(A_SECOND_MS)
    return server.connected()
  })
  const again = { ...PERSON, attributionToken: "again" }
  expect(await server.request("session.message", again)).toEqual({ as: "prompt", waits: true })
  expect(submits.map(({ text }) => text)).toEqual([WORDS, WORDS])
})

const COMPOSER = { kind: "composer" } as const

const LOOK_MS = 5_000
const LOOKS_OF_A_MINUTE = 24
const NEXT_SESSION = "after-the-switch"
const ANSWERED = { answer: "", durationMs: 1, isAborted: false, reason: "answer" } as const

type TerminalRig = NonNullable<Parameters<typeof startMod>[0]>

async function startWatched(rig: TerminalRig = {}) {
  const { breaks, clock, passes, waiting } = heldClock({ holdsLooks: true })
  const answer = Promise.withResolvers<PromptSubmitResult>()
  let session = STARTED_SESSION
  let read = ""
  const mod = await startMod({
    append: async ({ message }) => ({
      uuid: "row-1",
      message: { ...message, isMeta: true, role: "user" },
    }),
    clock,
    sessionId: () => {
      read = session
      return session
    },
    submit: () => answer.promise,
    ...rig,
  })
  const { directory, engine, events, handoffFile, run, server, startServer } = mod
  const { sleep } = clock
  const { fetch } = engine.http
  const acts = { looks: 0, refusals: 0, waits: 0 }
  const polled: string[] = []
  clock.sleep = (ms, options) => {
    if (!isAnswerLimit(ms)) acts.waits += 1
    return sleep(ms, options)
  }
  engine.http.fetch = async (url, init) => {
    const isFirst = init?.socketPath === server.socketPath
    if (isFirst && url.endsWith(MOD_ROUTE_HEALTH)) acts.looks += 1
    if (url.endsWith(MOD_ROUTE_REQUESTS)) polled.push(init?.socketPath ?? "")
    const response = await fetch(url, init)
    if (response.status === MOD_STATUS_TAKEN) acts.refusals += 1
    return response
  }
  const isBack = (event: ModEvent) => event.kind === "turn-start" && event.turnId === "back"
  const starts = () => run("session.start", { cwd: directory, isInteractive: true })
  const switches = async (
    reason: "clear" | "resume",
    next = NEXT_SESSION,
    ended?: { readonly sessionId: string },
  ) => {
    session = next
    await writeSessionHandoff(handoffFile, next)
    await run("session.end", { reason, ...ended })
    await until("the mod to read the id of its next session", () => read === next)
  }
  return {
    ...mod,
    acts,
    breaks,
    passes,
    polled,
    waiting,
    drops: () => answer.resolve({ drop: "Another plugin dropped it." }),
    starts,
    switches,
    async startsAndClears() {
      await starts()
      await switches("clear")
      await until("the /clear at the first server", () => server.sessionId() === NEXT_SESSION)
    },
    async anotherServer(serves: string, isNamed = true) {
      const file = join(directory, "session-id-of-another-terminal")
      if (isNamed) await writeSessionHandoff(file, serves)
      return await startServer(serves, file)
    },
    async serverCloses() {
      const { looks } = acts
      await server.close()
      await until("a look for the server that closed", () => acts.looks > looks)
    },
    async timeWithoutServer(ms: number) {
      const end = Date.now() + ms
      await until("the time without a server", () => {
        if (waiting() > 0) passes(A_SECOND_MS)
        return Date.now() >= end
      })
      await until("the wait before the next look", () => waiting() > 0)
    },
    async minuteWithoutServer() {
      await server.close()
      const { looks } = acts
      await until("a minute of looks for a server", () => {
        passes(LOOK_MS)
        return acts.looks - looks > LOOKS_OF_A_MINUTE
      })
      await until("the wait before the next look", () => waiting() > 0)
    },
    async nextServer() {
      const first = events.length
      const next = await startServer()
      await until("the mod to take the server", () => {
        passes(LOOK_MS)
        return next.connected()
      })
      await run("turn.start", { text: "now", turnId: "back" })
      await until("the first turn at the next server", () => events.some(isBack))
      return events.slice(first, events.findIndex(isBack))
    },
  }
}

type WatchedMod = Awaited<ReturnType<typeof startWatched>>

interface Meanwhile {
  readonly before?: (mod: WatchedMod) => Promise<unknown>
  readonly happens: (mod: WatchedMod) => Promise<unknown>
  readonly heard: readonly { readonly kind: ModEvent["kind"]; readonly [field: string]: unknown }[]
}

const switched = (reason: "clear" | "resume"): Meanwhile => ({
  happens: ({ switches }) => switches(reason),
  heard: [
    { kind: "session-id", sessionId: STARTED_SESSION },
    { kind: "session-end", reason },
    { kind: "session-id", sessionId: NEXT_SESSION },
  ],
})

const MEANWHILE: readonly (readonly [string, Meanwhile])[] = [
  ["a /clear", switched("clear")],
  ["a resume", switched("resume")],
  [
    "a /clear and more turns than the mod keeps",
    {
      async happens({ run, switches }) {
        await switches("clear")
        await loopTurns()
        for (let turn = 0; turn < 2_048; turn += 1) {
          await run("turn.start", { text: "go", turnId: `turn-${turn}` })
        }
      },
      heard: [{ kind: "session-id", sessionId: NEXT_SESSION }],
    },
  ],
  [
    "a whole turn",
    {
      async happens({ run }) {
        await run("turn.start", { text: "go", turnId: "turn" })
        await run("turn.complete", { ...ANSWERED, turnId: "turn" })
      },
      heard: [
        { kind: "turn-start", turnId: "turn" },
        { kind: "turn-complete", turnId: "turn", stopReason: "answer" },
      ],
    },
  ],
  [
    "a typed line",
    {
      happens: ({ enters }) => enters({ origin: COMPOSER, text: "Go on.", uuid: "typed" }),
      heard: [{ kind: "append", uuid: "typed" }],
    },
  ],
  [
    "a request that carries a card",
    {
      async before({ request, run, server }) {
        await run("turn.start", { text: "go", turnId: "turn" })
        await request("turn")
        await server.request("session.message", {
          content: [{ type: "text", text: WORDS }],
          message: { kind: "card", text: WORDS },
        })
        await run("session.append", TOOL_RESULT)
      },
      happens: ({ request }) => request("turn"),
      heard: [{ kind: "rows-read", uuids: [expect.any(String)] }],
    },
  ],
  [
    "a message that another plugin drops",
    {
      async before({ run, server }) {
        await run("turn.start", { text: "go", turnId: "turn" })
        await server.request("session.message", PERSON)
      },
      async happens({ drops, run }) {
        await run("turn.complete", { ...ANSWERED, turnId: "turn" })
        drops()
      },
      heard: [{ kind: "rows-given-back", messageIds: ["m1"], tokens: ["owned"] }],
    },
  ],
]

test.each(MEANWHILE)(
  "the next server hears of %s that came after over a minute without a server",
  async (_, { before, happens, heard }) => {
    const mod = await startWatched()
    await mod.starts()
    await before?.(mod)
    await mod.minuteWithoutServer()
    await happens(mod)
    await loopTurns()
    const events = await mod.nextServer()
    const isAwaited = ({ kind }: ModEvent) => heard.some((each) => each.kind === kind)
    expect(events.filter(isAwaited)).toMatchObject(heard)
  },
)

test("the next server hears of a /clear that only the server before it heard", async () => {
  const { minuteWithoutServer, nextServer, startsAndClears } = await startWatched()
  await startsAndClears()
  await minuteWithoutServer()
  const events = await nextServer()
  expect(events.filter(({ kind }) => kind === "session-id")).toEqual([
    { kind: "session-id", sessionId: NEXT_SESSION },
  ])
})

test("a session that opens without a server and then writes for minutes tells the next server its start and its whole answer", async () => {
  const { minuteWithoutServer, nextServer, passes, request, run, server, starts } =
    await startWatched()
  await server.close()
  await starts()
  await minuteWithoutServer()
  const answer = "word ".repeat(600)
  await run("turn.start", { text: "go", turnId: "turn" })
  await request("turn", async function* () {
    for (const letter of answer) {
      passes(100)
      yield { kind: "text", index: 0, text: letter }
    }
  })
  await run("turn.complete", { ...ANSWERED, turnId: "turn" })
  const events = await nextServer()
  const kinds = events.map(({ kind }) => kind)
  expect(kinds.filter((kind) => kind !== "step" && kind !== "model")).toEqual([
    "session-id",
    "hello",
    "turn-start",
    "turn-complete",
  ])
  const steps = events.flatMap((event) => (event.kind === "step" ? [event.parts] : []))
  expect(steps).toEqual([[{ type: "text", text: answer }]])
})

test.each([
  ["prompt_input_exit", false],
  ["logout", false],
  ["other", false],
  ["clear", true],
  ["resume", true],
] as const)(
  "a session that ends (%s) while the mod looks for its server goes on with looks and waits: %p",
  async (reason, goesOn) => {
    const { acts, minuteWithoutServer, passes, run, starts, waiting } = await startWatched()
    await starts()
    await minuteWithoutServer()
    const { looks, waits } = acts
    await run("session.end", { reason })
    const held = waiting()
    passes(A_MINUTE_MS)
    await loopTurns()
    expect({
      held: held > 0,
      looks: acts.looks > looks,
      waits: acts.waits > waits,
    }).toEqual({ held: goesOn, looks: goesOn, waits: goesOn })
  },
)

test.each([
  ["one wait is cut off", 1],
  ["every wait ends at once", 0],
] as const)("the mod goes on looking for its server where %s", async (_, waits) => {
  const { acts, breaks, engine, minuteWithoutServer, nextServer, run, starts, waiting } =
    await startWatched()
  await starts()
  await minuteWithoutServer()
  const { sleep } = engine.clock
  const { fetch } = engine.http
  engine.http.fetch = async () => {
    acts.looks += 1
    await new Promise((resolve) => setImmediate(resolve))
    throw new Error("no server is there")
  }
  if (waits === 0) engine.clock.sleep = rejects
  breaks(0)
  for (let round = 0; round < 3; round += 1) await loopTurns()
  const { looks } = acts
  await loopTurns()
  expect({ looks: acts.looks - looks, waits: waiting() }).toEqual({ looks: 0, waits })
  engine.clock.sleep = sleep
  engine.http.fetch = fetch
  await run("turn.start", { text: "go", turnId: "turn" })
  const events = await nextServer()
  expect(events.filter(({ kind }) => kind === "turn-start")).toHaveLength(1)
})

test.each([
  ["11 seconds", "before", 11_000],
  ["11 seconds", "during", 11_000],
  ["46 seconds", "before", 46_000],
  ["46 seconds", "during", 46_000],
] as const)(
  "a server that comes back after %s, with a /clear %s that time, gets the mod of the new session, and a message shows once",
  async (_, when, ms) => {
    const mod = await startWatched()
    const { passes, run, server, startServer, submits, switches, timeWithoutServer } = mod
    await (when === "before" ? mod.startsAndClears() : mod.starts())
    await server.close()
    await timeWithoutServer(ms / 2)
    if (when === "during") await switches("clear")
    await timeWithoutServer(ms / 2)
    const next = await startServer()
    await untilItComes(passes, next.connected)
    await run("turn.start", { text: "go", turnId: "turn" })
    expect(await next.request("session.message", PERSON)).toEqual({ as: "prompt", waits: true })
    expect(submits.map(({ text }) => text)).toEqual([WORDS])
  },
)

test("a mod that loses one post after a /clear goes on with the server that it had", async () => {
  const { engine, events, passes, run, startsAndClears } = await startWatched()
  await startsAndClears()
  const isLost = losesOnePost(engine)
  await run("turn.start", { text: "go", turnId: "lost" })
  await until("the lost post", isLost)
  await run("turn.start", { text: "go", turnId: "heard" })
  const isHeard = () => events.some((e) => e.kind === "turn-start" && e.turnId === "heard")
  await untilItComes(passes, isHeard)
})

test.each([
  ["names that session", true],
  ["names no session", false],
] as const)(
  "a mod that left its first session leaves a server of another terminal there, which %s, to the mod of that terminal",
  async (_, isNamed) => {
    const { anotherServer, engine, passes, serverCloses, startsAndClears } = await startWatched()
    await startsAndClears()
    await serverCloses()
    const another = await anotherServer(STARTED_SESSION, isNamed)
    const isTaken = await comesWithinAMinute(passes, another.connected)
    const status = await postOfAnotherMod(engine, another)
    expect({ isTaken, status }).toEqual({ isTaken: false, status: 200 })
  },
)

const POSTS: readonly (readonly [string, (mod: WatchedMod) => Promise<unknown>])[] = [
  ["a line that waits to enter", ({ enters }) => enters({ text: WORDS, uuid: "line" })],
  ["the answer to a message", async ({ drops }) => drops()],
]

test.each(POSTS)(
  "a mod that looks for its server tells a server of another terminal nothing of %s",
  async (_, happens) => {
    const mod = await startWatched()
    const { anotherServer, engine, passes, server, startsAndClears, submits } = mod
    await startsAndClears()
    void server.request("session.message", PERSON).catch(() => undefined)
    await until("the message's prompt", () => submits.length > 0)
    await mod.serverCloses()
    const another = await anotherServer(STARTED_SESSION)
    void happens(mod).catch(() => undefined)
    const isTaken = await comesWithinAMinute(passes, another.connected)
    const status = await postOfAnotherMod(engine, another)
    expect({ isTaken, status }).toEqual({ isTaken: false, status: 200 })
  },
)

test("a mod takes a server at the socket of its present session that names no session", async () => {
  const { anotherServer, minuteWithoutServer, passes, starts, switches } = await startWatched()
  await starts()
  await minuteWithoutServer()
  await switches("clear")
  const unnamed = await anotherServer(NEXT_SESSION, false)
  await untilItComes(passes, unnamed.connected)
})

test("a mod finds each server that was started again after another /clear", async () => {
  const { passes, server, starts, startServer, switches } = await startWatched()
  await starts()
  let last = server
  for (const session of ["the-second", "the-third"]) {
    await switches("clear", session)
    await until("the /clear at the server", () => last.sessionId() === session)
    await last.close()
    last = await startServer()
    await untilItComes(passes, last.connected)
  }
})

test("a mod finds the server that was started before the /clear in which it is now", async () => {
  const { minuteWithoutServer, passes, starts, startServer, switches } = await startWatched()
  await starts()
  await minuteWithoutServer()
  await switches("clear", "between")
  const next = await startServer()
  await switches("clear")
  await untilItComes(passes, next.connected)
})

const ELSEWHERE = "the-session-of-another-terminal"

test("a mod that resumed a session of another terminal and left it again finds its own server, though the other one answers first", async () => {
  const mod = await startWatched()
  const { anotherServer, minuteWithoutServer, passes, starts, startServer, switches } = mod
  await starts()
  await minuteWithoutServer()
  const another = await anotherServer(ELSEWHERE)
  await switches("resume", ELSEWHERE)
  await switches("clear")
  const own = await startServer()
  await untilItComes(passes, own.connected)
  expect(another.sessionId()).toBeUndefined()
})

const ABSENCES = [
  ["a second", A_SECOND_MS],
  ["a minute", A_MINUTE_MS],
] as const

test.each(ABSENCES)(
  "a mod whose session changes while a server of another terminal answers it, after %s without a server, goes on to its own server",
  async (_, ms) => {
    const mod = await startWatched()
    const { anotherServer, directory, engine, passes, server, starts, startServer, switches } = mod
    await starts()
    await server.close()
    await mod.timeWithoutServer(ms)
    const another = await anotherServer(ELSEWHERE)
    const old = holdsRequest(engine, MOD_ROUTE_EVENTS, another.socketPath)
    const ownPath = sessionModSocket(NEXT_SESSION, { XDG_RUNTIME_DIR: directory })
    const newPost = holdsRequest(engine, MOD_ROUTE_EVENTS, ownPath)
    const heard: string[] = []
    another.onSessionId((sessionId) => heard.push(sessionId))
    try {
      await switches("resume", ELSEWHERE)
      await untilItComes(passes, old.isHeld)
      await switches("clear")
      old.goesOn()
      const own = await startServer()
      expect(own.socketPath).toBe(ownPath)
      await until("the introduction at the other server", () => heard.length > 0)
      expect(another.sessionId()).toBe(STARTED_SESSION)
      passes(2 * LOOK_MS)
      passes(LOOK_MS)
      expect(another.sessionId()).toBeUndefined()
      await untilItComes(passes, newPost.isHeld)
      newPost.goesOn()
      await untilItComes(passes, own.connected)
      expect(heard).toEqual([STARTED_SESSION])
    } finally {
      old.goesOn()
      newPost.goesOn()
    }
  },
)

test("a mod whose session changes between two sockets of one look posts nothing to the server that it saw for the session before", async () => {
  const mod = await startWatched()
  const { anotherServer, directory, engine, passes, server, startServer, switches, waiting } = mod
  await mod.startsAndClears()
  await server.close()
  await mod.timeWithoutServer(A_SECOND_MS)
  const another = await anotherServer(STARTED_SESSION, false)
  const second = sessionModSocket(NEXT_SESSION, { XDG_RUNTIME_DIR: directory })
  const { goesOn, isHeld } = holdsRequest(engine, MOD_ROUTE_HEALTH, second)
  await switches("resume", STARTED_SESSION)
  await untilItComes(passes, isHeld)
  await switches("clear", "the-third")
  goesOn()
  await until("the end of the look", () => waiting() > 0)
  const own = await startServer()
  await untilItComes(passes, own.connected)
  expect(await postOfAnotherMod(engine, another)).toBe(200)
})

test.each(ABSENCES)(
  "a mod whose session changes while its own server answers it, after %s without a server, takes that server at the next look",
  async (_, ms) => {
    const mod = await startWatched()
    const { acts, engine, passes, server, starts, startServer, switches } = mod
    await starts()
    await server.close()
    await mod.timeWithoutServer(ms)
    const own = await startServer()
    const { goesOn, isHeld } = holdsRequest(engine, MOD_ROUTE_EVENTS, own.socketPath)
    await untilItComes(passes, isHeld)
    await switches("clear")
    const { looks } = acts
    goesOn()
    await untilItComes(passes, () => own.sessionId() === NEXT_SESSION)
    expect(acts.looks - looks).toBe(1)
  },
)

test.each([
  ["opened", STARTED_SESSION],
  ["resumed", ELSEWHERE],
] as const)(
  "a mod that another terminal's server refuses in the session that it %s goes on looking, and finds its own server after a /clear",
  async (_, session) => {
    const mod = await startWatched()
    const { acts, anotherServer, engine, minuteWithoutServer, passes } = mod
    const { starts, startServer, switches, waiting } = mod
    await starts()
    await minuteWithoutServer()
    const another = await anotherServer(session)
    await anotherModPolls(engine, another, session)
    if (session !== STARTED_SESSION) await switches("resume", session)
    await untilItComes(passes, () => acts.refusals > 0)
    await loopTurns()
    expect(waiting() > 0).toBe(true)
    await switches("clear")
    const own = await startServer()
    await untilItComes(passes, own.connected)
    expect(acts.refusals).toBe(1)
  },
)

test("a headless session whose server has another mod looks once and waits for nothing", async () => {
  const { acts, directory, engine, run, server } = await startWatched()
  expect(await postOfAnotherMod(engine, server)).toBe(200)
  await run("session.start", { cwd: directory, isInteractive: false })
  await until("the refusal", () => acts.refusals > 0)
  await loopTurns()
  expect(acts).toEqual({ looks: 1, refusals: 1, waits: 0 })
})

const isThere = (path: string): Promise<boolean> =>
  stat(path).then(
    () => true,
    () => false,
  )

const ROUND_TRIPS = 100

async function roundTrips({ http }: EngineInterface, socketPath: string): Promise<void> {
  for (let trip = 0; trip < ROUND_TRIPS; trip += 1) {
    await http.fetch(`${MOD_URL_BASE}${MOD_ROUTE_HEALTH}`, { socketPath }).catch(() => undefined)
  }
}

const mailTo = (server: ModLink, text: string, sessionId?: string) =>
  server.request("session.message", {
    ...PERSON,
    content: [{ type: "text", text }],
    message: { kind: "person", messageId: text, text },
    eventId: text,
    ...(sessionId === undefined ? {} : { sessionId }),
  })

function sends(server: ModLink, text: string, sessionId?: string): void {
  void mailTo(server, text, sessionId).catch(() => undefined)
}

const textsOf = (submits: readonly { readonly text: string }[]): readonly string[] =>
  submits.map(({ text }) => text)

async function anotherModPolls(
  engine: EngineInterface,
  server: ModLink,
  sessionId = STARTED_SESSION,
): Promise<void> {
  const { http } = engine
  expect(await postOfAnotherMod(engine, server, sessionId)).toBe(200)
  const polls = async (): Promise<void> => {
    let isServed = true
    while (isServed) {
      const { ok } = await http.fetch(`${MOD_URL_BASE}${MOD_ROUTE_REQUESTS}`, {
        method: "POST",
        headers: { [MOD_INSTANCE_HEADER]: "the other process" },
        body: "{}",
        socketPath: server.socketPath,
      })
      isServed = ok
    }
  }
  void polls().catch(() => undefined)
  await until("the poll of another mod", server.connected)
}

async function asksToLeave(
  { http }: EngineInterface,
  socketPath: string,
  sessionId = STARTED_SESSION,
): Promise<void> {
  const { status } = await http.fetch(`${MOD_URL_BASE}${MOD_ROUTE_LEAVE}`, {
    method: "POST",
    body: JSON.stringify({ sessionId }),
    socketPath,
  })
  expect(status).toBe(200)
}

async function stopsAtItsNextPoll(
  { engine, run }: Pick<WatchedMod, "engine" | "run">,
  stop: () => Promise<unknown>,
): Promise<void> {
  const { http } = engine
  const { fetch } = http
  let isStopped = false
  http.fetch = async (url, init) => {
    if (url.endsWith(MOD_ROUTE_REQUESTS)) isStopped = true
    if (isStopped) await stop()
    return await fetch(url, init)
  }
  await run("turn.start", { text: "go", turnId: "last" })
  await run("turn.complete", { ...ANSWERED, turnId: "last" })
  await until("the end of the terminal's polls", () => isStopped)
}

const closes = (terminal: Pick<WatchedMod, "engine" | "run">): Promise<void> =>
  stopsAtItsNextPoll(terminal, () => Promise.reject(new Error("the terminal is closed")))

async function sleeps(terminal: Pick<WatchedMod, "engine" | "run">): Promise<() => void> {
  const { promise, resolve } = Promise.withResolvers<void>()
  await stopsAtItsNextPoll(terminal, () => promise)
  return resolve
}

async function startTwoTerminals(
  rig: Pick<TerminalRig, "holdMs"> = {},
  before: (first: WatchedMod) => Promise<unknown> = async () => undefined,
) {
  const warned: string[] = []
  const first = await startWatched({ ...rig, warn: (text) => warned.push(text) })
  const { directory, engine, events, starts } = first
  await starts()
  await until("the first terminal's start", () => events.some(({ kind }) => kind === "hello"))
  await before(first)
  const second = await startMod({
    ...rig,
    beside: first,
    clock: engine.clock,
    warn: () => undefined,
  })
  const { fetch } = second.engine.http
  let refusals = 0
  second.engine.http.fetch = async (url, init) => {
    const response = await fetch(url, init)
    if (response.status === MOD_STATUS_TAKEN) refusals += 1
    return response
  }
  await second.run("session.start", { cwd: directory, isInteractive: true })
  await until("the refusal of the second terminal's mod", () => refusals > 0)
  const socketOf = (session: string) => sessionModSocket(session, { XDG_RUNTIME_DIR: directory })
  return { first, second, refusals: () => refusals, socketOf, warned }
}

type TwoTerminals = Awaited<ReturnType<typeof startTwoTerminals>>

async function visitsTheNextSession({ server, switches }: WatchedMod): Promise<void> {
  await switches("clear")
  await until("the /clear at the server", () => server.sessionId() === NEXT_SESSION)
  await switches("resume", STARTED_SESSION)
  await until("the /resume at the server", () => server.sessionId() === STARTED_SESSION)
}

async function modTakesServerOf(
  { first, second, refusals, socketOf }: TwoTerminals,
  mod: "first" | "second",
  terminal: "first" | "second",
): Promise<ModLink> {
  await first.minuteWithoutServer()
  const other = mod === "first" ? second : first
  const path = socketOf(STARTED_SESSION)
  const { goesOn, isHeld } = holdsRequest(other.engine, MOD_ROUTE_EVENTS, path)
  const server = await (terminal === "first" ? first : second).startServer()
  const isTaken = () => isHeld() && server.connected()
  await untilItComes(first.passes, isTaken)
  const refused = mod === "first" ? refusals : () => first.acts.refusals
  const before = refused()
  goesOn()
  await until("the refusal of the other terminal's mod", () => refused() > before)
  return server
}

test("a second terminal whose mod was refused gets the older session's socket after a /clear in the first one, and a message shows there", async () => {
  useRowGuard(30_000)
  const { first, second, refusals, socketOf } = await startTwoTerminals()
  const server = await second.startServer()
  expect(server.socketPath).toBe("")
  await first.switches("clear")
  const next = socketOf(NEXT_SESSION)
  first.passes(LOOK_MS)
  await until("the first terminal's poll at its next socket", () => first.polled.includes(next))
  await untilItComes(first.passes, server.connected)
  await second.run("turn.start", { text: "go", turnId: "second" })
  await mailTo(server, WORDS)
  expect({
    hasSocket: server.socketPath !== "",
    refusals: refusals(),
    shown: { first: textsOf(first.submits), second: textsOf(second.submits) },
  }).toEqual({
    hasSocket: true,
    refusals: 1,
    shown: { first: [], second: [WORDS] },
  })
})

const inodeOf = (path: string): Promise<number | undefined> =>
  stat(path).then(
    ({ ino }) => ino,
    () => undefined,
  )

test("a terminal that is alone with its session keeps its socket through a /clear, and shows the messages before and after it", async () => {
  useRowGuard(30_000)
  const { engine, passes, run, server, starts, submits, switches } = await startWatched()
  const { socketPath } = server
  const inode = await inodeOf(socketPath)
  await starts()
  await run("turn.start", { text: "go", turnId: "before" })
  await mailTo(server, "before")
  await switches("clear")
  await until("the /clear at the server", () => server.sessionId() === NEXT_SESSION)
  await run("turn.start", { text: "go", turnId: "after" })
  for (let look = 0; look < 3; look += 1) {
    passes(LOOK_MS)
    await roundTrips(engine, socketPath)
  }
  sends(server, "after")
  await untilItComes(passes, () => submits.length > 1)
  expect({ inode: await inodeOf(socketPath), shown: textsOf(submits) }).toEqual({
    inode,
    shown: ["before", "after"],
  })
})

test("a terminal that is alone with its session shows a message while Claude Code still names the older session after a /clear", async () => {
  useRowGuard(30_000)
  const mod = await startWatched()
  const { engine, passes, run, server, starts, submits } = mod
  await starts()
  await until("the start of the session", () => server.sessionId() === STARTED_SESSION)
  await goesOnLate(mod, "clear", [STARTED_SESSION, NEXT_SESSION], A_MINUTE_MS)
  await run("turn.start", { text: "go", turnId: "after" })
  for (let look = 0; look < 3; look += 1) {
    passes(LOOK_MS)
    await roundTrips(engine, server.socketPath)
  }
  sends(server, WORDS)
  await roundTrips(engine, server.socketPath)
  expect({ session: server.sessionId(), shown: textsOf(submits) }).toEqual({
    session: STARTED_SESSION,
    shown: [WORDS],
  })
})

test.each([
  ["in the same session", false],
  ["after a /clear", true],
] as const)(
  "a new mod beside the running server of the one before it shows a message %s",
  async (_, isCleared) => {
    useRowGuard(30_000)
    const terminal = await startWatched({ warn: () => undefined })
    const { engine, loadsMod, passes, runsOn, server, starts, startsAndClears, submits } = terminal
    const { fetch } = engine.http
    await (isCleared ? startsAndClears() : starts())
    await until("the first mod at the server", () => server.sessionId() !== undefined)
    await closes(terminal)
    await loadsMod()
    runsOn({ ...engine, http: { fetch } })
    await starts()
    sends(server, WORDS)
    await untilItComes(passes, () => submits.length > 0)
    expect(textsOf(submits)).toEqual([WORDS])
  },
)

const IN_ORDER: ReadonlySet<string> = new Set(["session-end", "session-id", "turn-start"])

test.each([
  ["the mod of a headless session posts to a server that has given it up", false],
  ["the mod of a terminal posts to a server that has another mod by then", true],
] as const)("the events that %s arrive once and in their order", async (_, isTaken) => {
  useRowGuard(30_000)
  const mod = await startWatched()
  const { acts, directory, engine, events, handoffFile, passes, run, server } = mod
  await run("session.start", { cwd: directory, isInteractive: isTaken })
  await until("the start of the session", () => server.sessionId() === STARTED_SESSION)
  const { fetch } = engine.http
  const awake = Promise.withResolvers<void>()
  let isAsleep = false
  engine.http.fetch = async (url, init) => {
    const isLast = init?.body?.includes("turn-complete") === true
    if (isLast) isAsleep = true
    if (isAsleep && url.endsWith(MOD_ROUTE_REQUESTS)) await awake.promise
    const response = await fetch(url, init)
    if (isLast) await awake.promise
    return response
  }
  await run("turn.start", { text: "go", turnId: "last" })
  await run("turn.complete", { ...ANSWERED, turnId: "last" })
  await until("the last post before the sleep", () => isAsleep)
  await run("turn.start", { text: "go", turnId: "after" })
  if (isTaken) {
    engine.session.id = async () => NEXT_SESSION
    await run("session.end", { reason: "clear" })
  }
  await untilItComes(passes, () => server.sessionId() === undefined)
  if (isTaken) expect(await postOfAnotherMod(engine, server)).toBe(200)
  await roundTrips(engine, server.socketPath)
  const first = events.length
  awake.resolve()
  if (isTaken) {
    await until("the refusal of the poll and the events", () => acts.refusals > 1)
    await server.close()
    await writeSessionHandoff(handoffFile, NEXT_SESSION)
    await mod.startServer(NEXT_SESSION)
  }
  const heard = () => events.slice(first).filter(({ kind }) => IN_ORDER.has(kind))
  const awaited: ModEvent[] = [
    { kind: "session-id", sessionId: STARTED_SESSION },
    { kind: "turn-start", turnId: "after" },
  ]
  if (isTaken) {
    awaited.push(
      { kind: "session-end", reason: "clear", sessionId: STARTED_SESSION },
      { kind: "session-id", sessionId: NEXT_SESSION },
    )
  }
  await untilItComes(passes, () => heard().length >= awaited.length)
  expect(heard()).toEqual(awaited)
})

const SHOWN = { first: ["to the first"], second: ["to the second"] }

test("where the second terminal's mod has the first one's server, each session's message shows in its own terminal after a /clear in the first one", async () => {
  useRowGuard(30_000)
  const terminals = await startTwoTerminals()
  const { first, second } = terminals
  const own = await modTakesServerOf(terminals, "second", "first")
  const other = await second.startServer()
  await first.switches("clear")
  await first.run("turn.start", { text: "go", turnId: "first" })
  await second.run("turn.start", { text: "go", turnId: "second" })
  sends(own, "to the first")
  await untilItComes(first.passes, () => first.submits.length > 0 && other.connected())
  sends(other, "to the second")
  await untilItComes(first.passes, () => second.submits.length > 0)
  expect({ first: textsOf(first.submits), second: textsOf(second.submits) }).toEqual(SHOWN)
})

test("where the first terminal's mod has the second one's server, each session's message shows in its own terminal after a /clear in the first one", async () => {
  useRowGuard(30_000)
  const terminals = await startTwoTerminals({ holdMs: 50 })
  const { first, second } = terminals
  const other = await modTakesServerOf(terminals, "first", "second")
  const own = await first.startServer()
  await first.switches("clear")
  await first.run("turn.start", { text: "go", turnId: "first" })
  await second.run("turn.start", { text: "go", turnId: "second" })
  await until("the /clear at the other server", () => other.sessionId() === NEXT_SESSION)
  sends(other, "to the second")
  await untilItComes(first.passes, own.connected)
  sends(own, "to the first")
  const isShown = () => first.submits.length > 0 && second.submits.length > 0
  await untilItComes(first.passes, isShown)
  expect({ first: textsOf(first.submits), second: textsOf(second.submits) }).toEqual(SHOWN)
})

test("a mod that loses another terminal's server to the mod of that terminal gets no more of its requests, and still answers the one that it has", async () => {
  useRowGuard(30_000)
  const terminals = await startTwoTerminals()
  const { first, second } = terminals
  const other = await modTakesServerOf(terminals, "first", "second")
  const own = await first.startServer()
  const model = Promise.withResolvers<string>()
  let isAsked = false
  first.engine.session.model = () => {
    isAsked = true
    return model.promise
  }
  const answer = other.request("session.model", undefined)
  void answer.catch(() => undefined)
  try {
    await until("the request at the first terminal's mod", () => isAsked)
    await first.switches("clear")
    await until("the /clear at the other server", () => other.sessionId() === NEXT_SESSION)
    await second.run("turn.start", { text: "go", turnId: "second" })
    sends(other, WORDS)
    await untilItComes(first.passes, () => first.submits.length + second.submits.length > 0)
    await untilItComes(first.passes, own.connected)
    model.resolve("a late answer")
    await roundTrips(first.engine, other.socketPath)
    expect({
      answer: await settled("the late model answer at the other server", answer),
      shown: { first: textsOf(first.submits), second: textsOf(second.submits) },
    }).toEqual({
      answer: "a late answer",
      shown: { first: [], second: [WORDS] },
    })
  } finally {
    model.resolve("a late answer")
  }
})

test("a mod that loses another terminal's server to the mod of that terminal still answers that server at its next socket", async () => {
  useRowGuard(30_000)
  const terminals = await startTwoTerminals()
  const { first, second } = terminals
  const own = await modTakesServerOf(terminals, "second", "first")
  const other = await second.startServer()
  const model = Promise.withResolvers<string>()
  let isAsked = false
  second.engine.session.model = () => {
    isAsked = true
    return model.promise
  }
  let holder: ModHolder | undefined
  const answer = own.request("session.model", undefined, {
    takenBy: (mod) => {
      holder = mod
    },
  })
  void answer.catch(() => undefined)
  const older = own.socketPath
  const moved = terminals.socketOf(NEXT_SESSION)
  const { fetch } = second.engine.http
  let redirected = false
  second.engine.http.fetch = async (url, init) => {
    const response = await fetch(url, init)
    if (response.ok && url.endsWith(MOD_ROUTE_REQUESTS) && init?.socketPath === older) {
      redirected ||= response.text.includes(`"socketPath":${JSON.stringify(moved)}`)
    }
    return response
  }
  const result = holdsRequest(second.engine, MOD_ROUTE_RESULTS, moved, '"value":"a late answer"')
  try {
    await until(
      "another poll from the mod that took the model request",
      () => isAsked && (holder?.polls.size ?? 0) > 0,
    )
    await first.switches("clear")
    await asksToLeave(first.engine, older)
    await until("the first server to redirect the second terminal's poll", () => redirected)
    await untilItComes(first.passes, () => own.sessionId() === NEXT_SESSION)
    await untilItComes(first.passes, other.connected)
    model.resolve("a late answer")
    await until("the answer posted to the first terminal's new socket", result.isHeld)
    result.goesOn()
    expect({
      answer: await settled("the late model answer at the first server", answer),
      isMoved: own.socketPath === moved,
    }).toEqual({
      answer: "a late answer",
      isMoved: true,
    })
  } finally {
    result.goesOn()
    model.resolve("a late answer")
    second.engine.http.fetch = fetch
  }
})

test.each([
  ["closes", true, {}],
  ["has no server of its own", false, { holdMs: 50 }],
] as const)(
  "a first terminal gets its mail after a /clear where the second one has its server and %s",
  async (_, isClosed, rig) => {
    useRowGuard(30_000)
    const terminals = await startTwoTerminals(rig)
    const { first, second } = terminals
    const own = await modTakesServerOf(terminals, "second", "first")
    if (isClosed) await closes(second)
    await first.switches("clear")
    await first.run("turn.start", { text: "go", turnId: "first" })
    sends(own, WORDS)
    await untilItComes(first.passes, () => first.submits.length > 0)
    expect({ first: textsOf(first.submits), second: textsOf(second.submits) }).toEqual({
      first: [WORDS],
      second: [],
    })
  },
)

test("a first terminal that sleeps after a /clear finds its own server once it is awake, though the second one's server is at its older socket", async () => {
  useRowGuard(30_000)
  const { first, second } = await startTwoTerminals()
  const { engine, passes, server, submits } = first
  const other = await second.startServer()
  const older = server.socketPath
  await first.switches("clear")
  await until("the /clear at the first server", () => server.sessionId() === NEXT_SESSION)
  const wakes = await sleeps(first)
  const named = holdsRequest(second.engine, MOD_ROUTE_EVENTS, older)
  await untilItComes(passes, () => other.socketPath === older)
  wakes()
  await roundTrips(engine, older)
  await first.run("turn.start", { text: "go", turnId: "first" })
  await second.run("turn.start", { text: "go", turnId: "second" })
  sends(server, "to the first")
  await untilItComes(passes, () => submits.length > 0)
  named.goesOn()
  await untilItComes(passes, other.connected)
  sends(other, "to the second")
  await untilItComes(passes, () => second.submits.length > 0)
  expect({ first: textsOf(submits), second: textsOf(second.submits) }).toEqual(SHOWN)
})

test.each([
  ["clear", "comes after 6 seconds", 6_000],
  ["clear", "comes after 12 seconds", 12_000],
  ["clear", "comes after 20 seconds", 20_000],
  ["resume", "comes after 6 seconds", 6_000],
  ["resume", "comes after 12 seconds", 12_000],
] as const)(
  "beside a second terminal, the first one gets its mail after a /%s whose session id %s",
  async (reason, _, lateMs) => {
    useRowGuard(30_000)
    const { first, second, socketOf } = await startTwoTerminals(
      { holdMs: 50 },
      reason === "resume" ? visitsTheNextSession : undefined,
    )
    const { acts, engine, passes, run, server, submits } = first
    const older = server.socketPath
    const poll = holdsRequest(engine, MOD_ROUTE_REQUESTS, older)
    const answered = Promise.withResolvers<number>()
    let refusedAt = Number.POSITIVE_INFINITY
    const { fetch } = engine.http
    engine.http.fetch = async (url, init) => {
      const wasHeld = poll.isHeld()
      const response = fetch(url, init)
      if (!wasHeld && poll.isHeld()) {
        const { status } = await response
        refusedAt = Date.now()
        answered.resolve(status)
      }
      return await response
    }
    const names = holdsRequest(second.engine, MOD_ROUTE_EVENTS, older)
    const claims = holdsRequest(engine, MOD_ROUTE_EVENTS, older, '"kind":"session-id"')
    try {
      await until("the first terminal's next poll at the older socket", poll.isHeld)
      const other = await second.startServer()
      await goesOnLate(first, reason, [STARTED_SESSION, NEXT_SESSION], lateMs)
      const reads = engine.session.id
      engine.session.id = async () => {
        const id = await reads()
        return Date.now() >= refusedAt + lateMs ? id : STARTED_SESSION
      }
      await run("turn.start", { text: "go", turnId: "after" })
      sends(server, WORDS, NEXT_SESSION)
      await asksToLeave(engine, older)
      await until("the first server at the new socket", () => server.socketPath !== older)
      passes(2 * LOOK_MS)
      await untilItComes(passes, () => other.socketPath === older)
      await untilItComes(passes, names.isHeld)
      names.goesOn()
      await untilItComes(passes, other.connected)
      poll.goesOn()
      expect(await settled("the answer to the old poll", answered.promise)).toBe(MOD_STATUS_TAKEN)
      claims.goesOn()
      await until("the first refusal by the server", () => acts.refusals > 0)
      await untilItComes(passes, () => submits.length > 0)
      expect({ path: server.socketPath, shown: textsOf(submits) }).toEqual({
        path: socketOf(NEXT_SESSION),
        shown: [WORDS],
      })
    } finally {
      poll.goesOn()
      names.goesOn()
      claims.goesOn()
    }
  },
)

test("a first terminal that goes on to a third one's session, before it knew the session of its /clear, gets its mail there", async () => {
  useRowGuard(30_000)
  const { first, second } = await startTwoTerminals()
  const { anotherServer, engine, handoffFile, passes, run, server, submits, switches } = first
  const third = await anotherServer(ELSEWHERE)
  await anotherModPolls(engine, third, ELSEWHERE)
  await second.startServer()
  const older = server.socketPath
  const { id } = engine.session
  engine.session.id = async () => STARTED_SESSION
  await writeSessionHandoff(handoffFile, NEXT_SESSION)
  await run("session.end", { reason: "clear" })
  await untilItComes(passes, () => server.socketPath !== older)
  engine.session.id = id
  await switches("resume", ELSEWHERE, { sessionId: NEXT_SESSION })
  await run("turn.start", { text: "go", turnId: "third" })
  sends(server, WORDS)
  await untilItComes(passes, () => submits.length > 0)
  expect(textsOf(submits)).toEqual([WORDS])
})

test("a server whose next socket a third terminal has keeps its own, says so once, shows its mail, and leaves once that socket is free", async () => {
  useRowGuard(30_000)
  const { first, second, warned } = await startTwoTerminals()
  const { anotherServer, engine, passes, run, server, submits, switches } = first
  const third = await anotherServer(NEXT_SESSION)
  await anotherModPolls(engine, third, NEXT_SESSION)
  const other = await second.startServer()
  const older = server.socketPath
  await switches("clear")
  await until("the /clear at the first server", () => server.sessionId() === NEXT_SESSION)
  await run("turn.start", { text: "go", turnId: "after" })
  for (let look = 0; look < 3; look += 1) {
    passes(LOOK_MS)
    await roundTrips(engine, older)
  }
  const told = warned.filter((text) => text.includes(`stays at ${older}`)).length
  sends(server, "one")
  await untilItComes(passes, () => submits.length > 0)
  sends(server, "two")
  await untilItComes(passes, () => submits.length > 1)
  const shown = textsOf(submits)
  await third.close()
  await untilItComes(passes, other.connected)
  expect({ told, shown }).toEqual({ told: 1, shown: ["one", "two"] })
})

test("a second terminal that closes while its mod has the first one's server leaves that server to the first one's mod, and a message shows there", async () => {
  useRowGuard(30_000)
  const terminals = await startTwoTerminals()
  const { first, second } = terminals
  const own = await modTakesServerOf(terminals, "second", "first")
  await closes(second)
  await first.run("turn.start", { text: "go", turnId: "first" })
  sends(own, WORDS)
  await untilItComes(first.passes, () => first.submits.length > 0)
  expect(textsOf(first.submits)).toEqual([WORDS])
})

test("a turn's end that is being posted while the server leaves the older session's socket arrives once", async () => {
  useRowGuard(30_000)
  const { engine, events, run, server, starts, switches } = await startWatched()
  await starts()
  await until("the start of the session", () => events.some(({ kind }) => kind === "hello"))
  await run("turn.start", { text: "go", turnId: "turn" })
  const older = server.socketPath
  const { goesOn, isHeld } = holdsRequest(engine, MOD_ROUTE_EVENTS, older, "turn-complete")
  await run("turn.complete", { ...ANSWERED, turnId: "turn" })
  await until("the post of the turn's end", isHeld)
  await switches("clear")
  await asksToLeave(engine, older)
  await until("the server at its next socket", () => server.socketPath !== older)
  await roundTrips(engine, server.socketPath)
  const isOpen = await isThere(older)
  goesOn()
  await run("turn.start", { text: "go", turnId: "after" })
  await until("the turn after the /clear", () =>
    events.some((event) => event.kind === "turn-start" && event.turnId === "after"),
  )
  const ends = events.filter(({ kind }) => kind === "turn-complete").length
  expect({ isOpen, ends }).toEqual({ isOpen: true, ends: 1 })
})

test("a save of a line that still runs when the server moves does not keep the mod from the next socket", async () => {
  useRowGuard(30_000)
  const { engine, enters, polled, run, server, starts, switches } = await startWatched()
  await starts()
  await run("turn.start", { text: "go", turnId: "turn" })
  await server.request("session.message", PERSON)
  const save = holdsRequest(engine, MOD_ROUTE_ROW_ATTRIBUTION, server.socketPath)
  void enters({ text: WORDS, uuid: "line" }).catch(() => undefined)
  await until("the save of the line", save.isHeld)
  const older = server.socketPath
  await switches("clear")
  await asksToLeave(engine, older)
  await run("turn.start", { text: "go", turnId: "after" })
  await until("the server at its next socket", () => server.socketPath !== older)
  await roundTrips(engine, server.socketPath)
  const isPolled = polled.includes(server.socketPath)
  save.goesOn()
  expect(isPolled).toBe(true)
})

test("the first terminal gets its mail and its notices through the change of sockets, and its mod looks for no server", async () => {
  useRowGuard(30_000)
  const notices: string[] = []
  const { acts, engine, events, polled, run, server, submits, ...mod } = await startWatched({
    append: async ({ message }) => {
      notices.push(...message.content.map((block) => String(block["text"])))
      return {
        uuid: `notice-${notices.length}`,
        message: { ...message, isMeta: true, role: "user" },
      }
    },
  })
  const notifies = (text: string) =>
    server.request("session.message", {
      content: [{ type: "text", text }],
      message: { kind: "status", text },
    })
  await mod.starts()
  await until("the start of the session", () => events.some(({ kind }) => kind === "hello"))
  await run("turn.start", { text: "go", turnId: "before" })
  await mailTo(server, "mail before")
  await notifies("notice before")
  const older = server.socketPath
  const { looks } = acts
  await mod.switches("clear")
  await run("turn.start", { text: "go", turnId: "after" })
  await asksToLeave(engine, older)
  const during = [mailTo(server, "mail during"), notifies("notice during")]
  void Promise.all(during).catch(() => undefined)
  await until("the mod at the next socket", () => {
    const { socketPath } = server
    return socketPath !== older && polled.includes(socketPath)
  })
  await mailTo(server, "mail after")
  await notifies("notice after")
  expect({ looks: acts.looks - looks, mail: textsOf(submits), notices }).toEqual({
    looks: 0,
    mail: ["mail before", "mail during", "mail after"],
    notices: ["notice before", "notice during", "notice after"],
  })
})

test.each([
  [
    "a first terminal that resumes the older session while the second one has its socket keeps its server where it is, and shows its mail there",
    false,
  ],
  [
    "a first terminal whose mod misses two looks after it resumes the older session, while the second one has its socket, keeps its server where it is, says so once, and shows its mail there",
    true,
  ],
] as const)("%s", async (_, isAway) => {
  useRowGuard(30_000)
  const { first, second, socketOf, warned } = await startTwoTerminals()
  const { engine, passes, run, server, submits, switches } = first
  const next = await second.startServer()
  await switches("clear")
  await untilItComes(passes, next.connected)
  const kept = server.socketPath
  expect(kept).toBe(socketOf(NEXT_SESSION))
  const firstModel = "the first terminal's model"
  engine.session.model = async () => firstModel
  let isWaitingForTake = true
  let poll: ReturnType<typeof holdsRequest> = { isHeld: () => false, goesOn: () => undefined }
  const stays = () => warned.filter((text) => text.includes(`stays at ${kept}`))
  try {
    const [model] = await Promise.all([
      server.request("session.model", undefined, {
        taken: () => {
          if (!isWaitingForTake) return
          isWaitingForTake = false
          poll = holdsRequest(engine, MOD_ROUTE_REQUESTS, kept)
        },
      }),
      untilItComes(
        (ms) => {
          if (isWaitingForTake) passes(ms)
        },
        () => !isWaitingForTake,
      ),
    ])
    expect(model).toBe(firstModel)
    await until("the first terminal's next poll at the kept socket", () => poll.isHeld())
    await switches("resume", STARTED_SESSION)
    await until(
      "the first server to hear the resumed session",
      () => server.sessionId() === STARTED_SESSION,
    )
    passes(2 * LOOK_MS)
    if (isAway) {
      passes(LOOK_MS)
      await until("the occupied socket warning", () => stays().length > 0)
      passes(LOOK_MS)
      poll.goesOn()
    } else {
      poll.goesOn()
      await until("the first terminal's poll at the kept socket", server.connected)
      passes(LOOK_MS)
    }
    await run("turn.start", { text: "go", turnId: "back" })
    sends(server, "beside the second terminal")
    await until("the first terminal's mail beside the second one", () =>
      textsOf(submits).includes("beside the second terminal"),
    )
    const told = stays().length
    await next.close()
    sends(server, "alone")
    await until("the first terminal's mail after the second server closed", () =>
      textsOf(submits).includes("alone"),
    )
    expect({ told, path: server.socketPath }).toEqual({ told: isAway ? 1 : 0, path: kept })
  } finally {
    isWaitingForTake = false
    poll.goesOn()
  }
})

test("a mod finds its own server again beside a server in the same session that has refused it", async () => {
  useRowGuard(30_000)
  const { first, second, socketOf } = await startTwoTerminals()
  const { passes, switches } = first
  const { engine, handoffFile, run, startServer, submits } = second
  const server = await startServer()
  engine.session.id = async () => NEXT_SESSION
  await writeSessionHandoff(handoffFile, NEXT_SESSION)
  await run("session.end", { reason: "clear", sessionId: STARTED_SESSION })
  await untilItComes(passes, server.connected)
  await switches("resume", NEXT_SESSION)
  await until("the resume at the first server", () => first.server.sessionId() === NEXT_SESSION)
  await server.close()
  const again = await startServer(NEXT_SESSION)
  await untilItComes(passes, again.connected)
  sends(again, WORDS, NEXT_SESSION)
  await untilItComes(passes, () => submits.length > 0)
  expect({ first: first.server.socketPath, shown: textsOf(submits) }).toEqual({
    first: socketOf(STARTED_SESSION),
    shown: [WORDS],
  })
})

test("a mod back in an older session ends on its own server, though the server of another terminal there has no mod", async () => {
  useRowGuard(30_000)
  const mod = await startWatched({ warn: () => undefined })
  const { anotherServer, engine, events, passes, polled, run, server, startsAndClears } = mod
  const older = server.socketPath
  await startsAndClears()
  const kept = sessionModSocket(NEXT_SESSION, { XDG_RUNTIME_DIR: mod.directory })
  await asksToLeave(engine, older)
  await until("the mod at the next socket", () => polled.includes(kept))
  await until("the older socket to be free", async () => !(await isThere(older)))
  const another = await anotherServer(STARTED_SESSION)
  await mod.switches("resume", STARTED_SESSION)
  await until("the resume at the server", () => server.sessionId() === STARTED_SESSION)
  const isLost = losesOnePost(engine)
  await run("turn.start", { text: "go", turnId: "lost" })
  await until("the lost post", isLost)
  await run("turn.start", { text: "go", turnId: "heard" })
  await untilItComes(passes, () =>
    events.some((event) => event.kind === "turn-start" && event.turnId === "heard"),
  )
  expect(await postOfAnotherMod(engine, another)).toBe(200)
})

test("a server whose mod is gone gives the older session's socket up 10 seconds after it moved", async () => {
  useRowGuard(30_000)
  const { engine, handoffFile, passes, server } = await startWatched()
  const older = server.socketPath
  expect(await postOfAnotherMod(engine, server)).toBe(200)
  await writeSessionHandoff(handoffFile, NEXT_SESSION)
  await asksToLeave(engine, older)
  await until("the server at its next socket", () => server.socketPath !== older)
  passes(LOOK_MS)
  await roundTrips(engine, server.socketPath)
  const before = await isThere(older)
  passes(LOOK_MS)
  await roundTrips(engine, server.socketPath)
  expect({ before, after: await isThere(older) }).toEqual({ before: true, after: false })
})

test("a server ends at the socket of the last of two quick /clears alone", async () => {
  useRowGuard(30_000)
  const { directory, engine, events, polled, server, starts, switches } = await startWatched()
  const socketOf = (session: string) => sessionModSocket(session, { XDG_RUNTIME_DIR: directory })
  const last = socketOf("the-third")
  await starts()
  await until("the start of the session", () => events.some(({ kind }) => kind === "hello"))
  const second = socketOf("the-second")
  const older = [socketOf(STARTED_SESSION), second]
  await switches("clear", "the-second")
  await asksToLeave(engine, server.socketPath)
  await until("the server at its second socket", () => server.socketPath === second)
  await switches("clear", "the-third")
  await asksToLeave(engine, second, "the-second")
  await until("the mod at the last socket", () => polled.includes(last))
  await roundTrips(engine, last)
  expect(await Promise.all([...older, last].map(isThere))).toEqual([false, false, true])
})

test("a mod that a server refused leaves the next server there to another mod at its first look", async () => {
  useRowGuard(30_000)
  const { acts, anotherServer, engine, minuteWithoutServer, passes, starts, waiting } =
    await startWatched()
  await starts()
  await minuteWithoutServer()
  const another = await anotherServer(STARTED_SESSION)
  await anotherModPolls(engine, another)
  await untilItComes(passes, () => acts.refusals > 0)
  await another.close()
  const next = await anotherServer(STARTED_SESSION)
  const { looks } = acts
  await until("the next look", () => {
    if (acts.looks === looks && waiting() > 0) passes(A_SECOND_MS)
    return acts.looks > looks
  })
  await until("the end of that look", () => waiting() > 0 || next.connected())
  expect(await postOfAnotherMod(engine, next)).toBe(200)
})

test("a server that does not answer one post hears of its session once", async () => {
  const { directory, engine, events, run } = await startMod()
  await run("session.start", { cwd: directory, isInteractive: true })
  await until("the start of the session", () => events.some(({ kind }) => kind === "hello"))
  const isLost = losesOnePost(engine)
  await run("turn.start", { text: "go", turnId: "lost" })
  await until("the lost post", isLost)
  await run("turn.start", { text: "go", turnId: "heard" })
  await until("the turn after it", () =>
    events.some((event) => event.kind === "turn-start" && event.turnId === "heard"),
  )
  expect(events.filter(({ kind }) => kind === "session-id")).toHaveLength(1)
})

interface SendOptions {
  readonly hasRecord?: boolean
  readonly text?: string
  readonly before?: (run: Awaited<ReturnType<typeof startMod>>["run"]) => Promise<void>
}

const startSend = async (
  rig: Parameters<typeof startMod>[0],
  { hasRecord = true, text = WORDS, before = async () => undefined }: SendOptions = {},
) => {
  const mod = await startMod(rig)
  const { directory, run, server } = mod
  await run("session.start", { cwd: directory, isInteractive: true })
  await before(run)
  const token = "guarded"
  const marker = `${RECOVERY_MARKER_PREFIX}${crypto.randomUUID()}`
  const { attributionToken, eventId, message } = PERSON
  const prepared = await server.request("composer.prepare", {
    token,
    deadline: Date.now() + A_MINUTE_MS,
    recovery: {
      ...message,
      text,
      kind: "prompt",
      marker,
      ...(hasRecord ? { attributionToken, eventId } : {}),
    },
  })
  expect(prepared).toEqual({})
  expect(await server.request("composer.ready", { token })).toEqual({ ready: true })
  const end = server.request("composer.finish", { token, sent: true }).then(
    ({ kind }): string => kind,
    () => "not known",
  )
  await run("prompt.submit", { text: marker, origin: COMPOSER })
  return { ...mod, end }
}

test.each([
  ["in time", "prompt"],
  ["beside another plugin's words", "prompt"],
  ["while the deadline passes", "prompt"],
  ["with a save that fails", "refused"],
  ["with a save that outlasts the deadline", "refused"],
  ["after the deadline", "refused"],
  ["after the deadline without a record", "refused"],
  ["after the deadline in a running turn", "refused"],
] as const)(
  "a guarded Send whose line enters %s answers %p, and its line holds the words only where the Send was taken",
  async (when, expected) => {
    const { clock, passes } = heldClock()
    const held = Promise.withResolvers<void>()
    let isHeld = false
    const holds = async () => {
      isHeld = true
      await held.promise
    }
    const attribute = async () => {
      if (when === "with a save that outlasts the deadline") await holds()
      return { saved: when !== "with a save that fails" }
    }
    const hasRecord = when !== "after the deadline without a record"
    const { end, enters, run } = await startSend({ clock, attribute }, { hasRecord })
    const minutePasses = async () => {
      passes(A_MINUTE_MS)
      await loopTurns()
    }
    if (when.startsWith("after the deadline")) await minutePasses()
    const isInTurn = when === "after the deadline in a running turn"
    if (isInTurn) await run("turn.start", { text: "mine", turnId: "of the person" })
    const entered = enters({
      door: isInTurn ? "delivery" : "prompt",
      origin: COMPOSER,
      text: when === "beside another plugin's words" ? `${WORDS}\n\nToday is Monday.` : WORDS,
      uuid: "line",
      ...(when === "while the deadline passes" ? { stores: holds } : {}),
    })
    if (when === "with a save that outlasts the deadline" || when === "while the deadline passes") {
      await until("the line's way into the conversation", () => isHeld)
      await minutePasses()
      held.resolve()
    }
    const line = await entered
    await minutePasses()
    expect({ end: await end, hasWords: line.includes(WORDS) }).toEqual({
      end: expected,
      hasWords: expected === "prompt",
    })
  },
)

const TYPED_LINES = [
  ["look at this", "look at this", "prompt"],
  ["look at this", "look at this\n\nToday is Monday.", "prompt"],
  ["ok", "ok", "not known"],
  ["[Pasted text #1 +2 lines]", "The log\nlooks fine.", "not known"],
] as const

const TYPED_BESIDE_A_SEND = TYPED_LINES.flatMap(([typed, line, inTime]) =>
  (["before", "after"] as const).flatMap((order) => [
    [typed, order, "in time", line, inTime] as const,
    [typed, order, "too late", line, "refused"] as const,
  ]),
)

test.each(TYPED_BESIDE_A_SEND)(
  'a prompt %j that was typed %s a guarded Send of "ok", which enters %s, keeps the words of its line %j and is not that Send, which answers %p',
  async (typed, order, when, line, expected) => {
    const { clock, passes } = heldClock()
    const prompt = { text: typed, origin: COMPOSER }
    const { end, enters, events, run } = await startSend(
      { clock, attribute: async () => ({ saved: true }) },
      {
        text: "ok",
        before: async (runs) => {
          if (order === "after") return
          await runs("turn.start", { text: "go", turnId: "turn" })
          await runs("prompt.submit", { ...prompt, turnId: "turn" })
          await runs("turn.complete", {
            answer: "",
            durationMs: 1,
            isAborted: false,
            reason: "answer",
            turnId: "turn",
          })
        },
      },
    )
    if (when === "too late") {
      passes(A_MINUTE_MS)
      expect(await end).toBe("refused")
    }
    if (order === "after") await run("prompt.submit", prompt)
    const typedLine = await enters({ origin: COMPOSER, text: line, uuid: "typed" })
    const sentLine = await enters({ origin: COMPOSER, text: "ok", uuid: "sent" })
    const reported = () => events.flatMap((event) => (event.kind === "append" ? [event] : []))
    await until("the report of both lines", () => reported().length === 2)
    const messages = reported().filter(({ dispatchMessageId }) => dispatchMessageId !== undefined)
    expect({
      end: await end,
      typedLine,
      isSentLineWhole: sentLine === "ok",
      messages: messages.map(({ uuid }) => uuid),
    }).toEqual({
      end: expected,
      typedLine: line,
      isSentLineWhole: expected !== "refused",
      messages: expected === "prompt" ? ["sent"] : [],
    })
  },
)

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
    const shown = await server.request("session.message", {
      content: [{ type: "text", text: WORDS }],
      message: { kind: "card", text: WORDS },
    })
    await run("session.append", TOOL_RESULT)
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
    expect(ended).toEqual(read.flatMap(() => shown.uuid ?? []))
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
    const shown = await server.request("session.message", {
      content: [{ type: "text", text: WORDS }],
      message: { kind: "card", text: WORDS },
    })
    await run("session.append", TOOL_RESULT)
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
    const uuids = events.flatMap((e) => (e.kind === "rows-read" ? e.uuids : []))
    expect(uuids).toEqual([shown.uuid ?? ""])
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
  let file = ""
  const handoffs: Promise<void>[] = []
  const { directory, events, handoffFile, run, server, submits } = await startMod({
    sessionId: () => {
      reads += 1
      if (arrives !== undefined && reads >= arrives.atRead && session !== arrives.id) {
        session = arrives.id
        handoffs.push(writeSessionHandoff(file, session))
      }
      return session
    },
  })
  file = handoffFile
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
  await until("the start of the session", () => events.some(({ kind }) => kind === "hello"))

  await leaveFor("another")
  expect(await send(STARTED_SESSION)).toBe("answered")
  await leaveFor("a third")
  expect(await send(STARTED_SESSION)).toBe("answered")
  expect(submits).toEqual([])
  await leaveFor(STARTED_SESSION)
  expect(await send(STARTED_SESSION)).toBe("written")
  await Promise.all(handoffs)
})

async function goesOnLate(
  { engine, handoffFile, run }: WatchedMod,
  reason: "clear" | "resume",
  [left, next]: readonly [string, string],
  lateMs: number,
): Promise<void> {
  const at = Date.now()
  let isReadable = lateMs > 0
  engine.session.id = async () => {
    if (!isReadable) {
      isReadable = true
      throw new Error("the id cannot be read")
    }
    return Date.now() < at + lateMs ? left : next
  }
  await writeSessionHandoff(handoffFile, next)
  await run("session.end", { reason, sessionId: left })
}

test.each([
  ["clear", "cannot be read once", 0],
  ["clear", "comes after 6 seconds", 6_000],
  ["clear", "comes after 12 seconds", 12_000],
  ["resume", "cannot be read once", 0],
  ["resume", "comes after 6 seconds", 6_000],
  ["resume", "comes after 8 seconds", 8_000],
  ["resume", "comes after 12 seconds", 12_000],
] as const)(
  "a message right after a /%s shows once, and the server hears of the session that opens, where the id of that session %s",
  async (reason, _, lateMs) => {
    useRowGuard(30_000)
    const mod = await startWatched()
    const { passes, server, starts, submits, switches } = mod
    await starts()
    if (reason === "resume") await switches("clear")
    const left = reason === "clear" ? STARTED_SESSION : NEXT_SESSION
    const next = reason === "clear" ? NEXT_SESSION : STARTED_SESSION
    await until("the session before at the server", () => server.sessionId() === left)
    await goesOnLate(mod, reason, [left, next], lateMs)
    sends(server, WORDS, next)
    await untilItComes(passes, () => submits.length > 0 && server.sessionId() === next)
    expect({ session: server.sessionId(), shown: textsOf(submits) }).toEqual({
      session: next,
      shown: [WORDS],
    })
  },
)

test.each([
  ["stays the same", async (): Promise<string> => STARTED_SESSION],
  ["is asked for and never comes", (): Promise<string> => Promise.withResolvers<string>().promise],
] as const)(
  "a message for the session that a /resume opens again shows after 5 seconds, where the id %s",
  async (_, id) => {
    useRowGuard(30_000)
    const { engine, passes, run, server, starts, submits } = await startWatched()
    await starts()
    await until("the start of the session", () => server.sessionId() === STARTED_SESSION)
    engine.session.id = id
    const at = Date.now()
    await run("session.end", { reason: "resume", sessionId: STARTED_SESSION })
    sends(server, WORDS, STARTED_SESSION)
    while (Date.now() < at + 6_000) {
      passes(100)
      await loopTurns()
    }
    await until("the message at the prompt", () => submits.length > 0)
    expect({ isInTime: Date.now() < at + 7_000, shown: textsOf(submits) }).toEqual({
      isInTime: true,
      shown: [WORDS],
    })
  },
)

test("a message for the session that a /resume opens again shows, where the mod had not read that session's id since the /clear", async () => {
  useRowGuard(30_000)
  const { engine, handoffFile, passes, run, server, starts, submits } = await startWatched()
  await starts()
  await until("the start of the session", () => server.sessionId() === STARTED_SESSION)
  let open = STARTED_SESSION
  engine.session.id = async () => open
  await writeSessionHandoff(handoffFile, NEXT_SESSION)
  await run("session.end", { reason: "clear", sessionId: STARTED_SESSION })
  await run("session.end", { reason: "resume", sessionId: NEXT_SESSION })
  open = NEXT_SESSION
  sends(server, WORDS, NEXT_SESSION)
  await untilItComes(passes, () => submits.length > 0 && server.sessionId() === NEXT_SESSION)
  expect({ session: server.sessionId(), shown: textsOf(submits) }).toEqual({
    session: NEXT_SESSION,
    shown: [WORDS],
  })
})

test.each([
  ["a card", { ...CARD, recordName: "mark" }],
  ["a person's message", PERSON],
] as const)(
  "%s that comes again once the mod knows the session which a /resume opened is written once, and both copies are answered",
  async (_, message) => {
    useRowGuard(30_000)
    const stored = Promise.withResolvers<void>()
    let appends = 0
    const mod = await startWatched({
      append: async ({ message }) => {
        appends += 1
        await stored.promise
        return { uuid: "row-1", message: { ...message, isMeta: true, role: "user" } }
      },
    })
    const { engine, passes, run, server, starts, submits, switches } = mod
    await starts()
    await switches("clear")
    await until("the /clear at the server", () => server.sessionId() === NEXT_SESSION)
    await goesOnLate(mod, "resume", [NEXT_SESSION, STARTED_SESSION], 12_000)
    await run("turn.start", { text: "go", turnId: "after" })
    let isTaken = false
    const comes = () =>
      server.request(
        "session.message",
        { ...message, sessionId: STARTED_SESSION },
        {
          taken: () => {
            isTaken = true
          },
        },
      )
    const first = comes()
    await until("the first copy at the mod", () => isTaken)
    await untilItComes(passes, () => server.sessionId() === STARTED_SESSION)
    void first.then(() => run("session.append", TOOL_RESULT))
    await until("the line of the first copy", () => appends + submits.length > 0)
    const second = comes()
    await roundTrips(engine, server.socketPath)
    stored.resolve()
    const answers = await Promise.all([first, second])
    expect({ answers, lines: appends + submits.length }).toEqual({
      answers: [answers[0], answers[0]],
      lines: 1,
    })
  },
)

test("a card that a session has from an earlier visit is not written again where it comes before the mod knows that a /resume opened that session", async () => {
  useRowGuard(30_000)
  let appends = 0
  const mod = await startWatched({
    append: async ({ message }) => {
      appends += 1
      return { uuid: "row-1", message: { ...message, isMeta: true, role: "user" } }
    },
  })
  const { events, passes, request, run, server, starts, switches } = mod
  const comes = () => server.request("session.message", { ...CARD, sessionId: STARTED_SESSION })
  await starts()
  await until("the start of the session", () => server.sessionId() === STARTED_SESSION)
  await run("turn.start", { text: "go", turnId: "before" })
  await comes()
  await run("session.append", TOOL_RESULT)
  await request("before")
  await request("before")
  await until("the card to be read", () => events.some(({ kind }) => kind === "rows-read"))
  await run("turn.complete", { ...ANSWERED, turnId: "before" })
  await switches("clear")
  await until("the /clear at the server", () => server.sessionId() === NEXT_SESSION)
  await goesOnLate(mod, "resume", [NEXT_SESSION, STARTED_SESSION], 12_000)
  await run("turn.start", { text: "go", turnId: "after" })
  let isAnswered = false
  const again = comes().finally(() => {
    isAnswered = true
  })
  await untilItComes(passes, () => isAnswered)
  expect({ again: await again, appends }).toEqual({
    again: { as: "row", uuid: "row-1" },
    appends: 1,
  })
})

test("a mod asks for the id of its next session about once a second after the first 5 seconds", async () => {
  useRowGuard(30_000)
  const { engine, passes, run, server, starts } = await startWatched()
  await starts()
  await until("the start of the session", () => server.sessionId() === STARTED_SESSION)
  let asks = 0
  engine.session.id = async () => {
    asks += 1
    return STARTED_SESSION
  }
  const at = Date.now()
  await run("session.end", { reason: "resume", sessionId: STARTED_SESSION })
  await until("the first 5 seconds", () => Date.now() >= at + 5_000)
  await loopTurns()
  const before = asks
  for (let second = 0; second < 10; second += 1) {
    passes(A_SECOND_MS)
    await loopTurns()
  }
  expect(asks - before).toBe(10)
})

test("a mod whose waits all end at once rests between its questions for the id of its next session", async () => {
  useRowGuard(30_000)
  const { engine, minuteWithoutServer, run, starts } = await startWatched()
  await starts()
  await minuteWithoutServer()
  let asks = 0
  engine.session.id = async () => {
    asks += 1
    return STARTED_SESSION
  }
  engine.http.fetch = async () => {
    await new Promise((resolve) => setImmediate(resolve))
    throw new Error("no server is there")
  }
  engine.clock.sleep = rejects
  await run("session.end", { reason: "resume", sessionId: STARTED_SESSION })
  for (let round = 0; round < 3; round += 1) await loopTurns()
  const before = asks
  for (let round = 0; round < 3; round += 1) await loopTurns()
  expect({ hasAsked: before > 0, asks: asks - before }).toEqual({ hasAsked: true, asks: 0 })
})

test("a mod whose session changes twice before it could read the first new id ends in the last session", async () => {
  useRowGuard(30_000)
  const { engine, handoffFile, passes, run, server, starts } = await startWatched()
  const poll = holdsRequest(engine, MOD_ROUTE_REQUESTS, server.socketPath)
  const ends = Promise.withResolvers<void>()
  const named = Promise.withResolvers<void>()
  try {
    await starts()
    await until("the start of the session", () => server.sessionId() === STARTED_SESSION)
    await until("the poll at the older socket to wait", poll.isHeld)
    const last = "the-session-after-the-next"
    let asks = 0
    engine.session.id = async () => {
      await ends.promise
      asks += 1
      if (asks <= 2) return NEXT_SESSION
      await named.promise
      return last
    }
    await run("session.end", { reason: "clear", sessionId: STARTED_SESSION })
    await run("session.end", { reason: "clear", sessionId: NEXT_SESSION })
    ends.resolve()
    await until("a question for the id after it named the session that ended", () => asks > 2)
    await writeSessionHandoff(handoffFile, last)
    named.resolve()
    await until("the server to hear the last session", () => server.sessionId() === last)
    passes(2 * LOOK_MS)
    passes(LOOK_MS)
    expect(server.sessionId()).toBeUndefined()
    poll.goesOn()
    await untilItComes(passes, () => server.sessionId() === last)
    expect(server.sessionId()).toBe(last)
  } finally {
    ends.resolve()
    named.resolve()
    poll.goesOn()
  }
})
