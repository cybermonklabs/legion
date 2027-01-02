import { expect, onTestFinished, test } from "bun:test"
import { randomUUID } from "node:crypto"
import { until } from "@legion/test-fixtures/wait"
import {
  HOST_STOPPED,
  type ModCallArguments,
  type ModCallName,
  type ModCallResults,
  type ModEvent,
} from "../hooks/mod-protocol"
import { createModSeat } from "../src/mod-holder"
import { ModRequestGoneError, startModLink } from "../src/mod-link"
import {
  ComposerSendRefused,
  ComposerSendUnsure,
  type ModSession,
  modSession,
} from "../src/mod-session"
import { writeSessionHandoff } from "../src/session-identity"
import { settled } from "./channel-session-harness"
import { heldClock, STARTED_SESSION, startMod, untilItComes } from "./started-mod"

const CARD = "Dispatch message from alice: the migration is approved."
const BLOCKS = [{ text: CARD, type: "text" }]
const MESSAGE = "33333333-3333-4333-8333-333333333333"
const EVENT = "evt-42"
const WORDS = "Not that file."

type Answer = (
  args: ModCallArguments["session.message"],
) => ModCallResults["session.message"] | Promise<ModCallResults["session.message"]>

function unanswered<T>(call: ModCallName, timeoutMs: number | undefined): Promise<T> {
  const bound = timeoutMs ?? 0
  const settle = Promise.withResolvers<T>()
  const timer = setTimeout(
    () => settle.reject(new Error(`the mod did not answer ${call} within ${bound} ms`)),
    bound,
  )
  timer.unref()
  return settle.promise
}

function driven(answer?: Answer, showMs = 100) {
  const warned: string[] = []
  const written: ModCallArguments["session.message"][] = []
  const session = modSession({
    link: {
      connected: () => true,
      request<N extends ModCallName>(
        call: N,
        args: ModCallArguments[N],
        options?: { readonly timeoutMs?: number },
      ): Promise<ModCallResults[N]> {
        if (call !== "session.message") {
          return Promise.reject(new Error(`the card path made an unexpected mod call: ${call}`))
        }
        const message = args as ModCallArguments["session.message"]
        written.push(message)
        if (answer !== undefined) {
          return Promise.resolve(answer(message)) as Promise<ModCallResults[N]>
        }
        return unanswered(call, options?.timeoutMs)
      },
    },
    showMs,
    warn: (text) => warned.push(text),
  })
  return { session, warned, written }
}

test("a card is handed to the mod as one message, under its own Envoy event id", async () => {
  const mod = driven(() => ({ as: "prompt" }))

  await mod.session.show({ content: BLOCKS, eventId: EVENT, text: CARD })

  expect(mod.written).toEqual([
    { content: BLOCKS, eventId: EVENT, message: { kind: "card", text: CARD } },
  ])
})

test("a card the mod never answers rejects, so its frame goes unanswered", async () => {
  const stopped = driven()

  await expect(
    stopped.session.show({ content: BLOCKS, eventId: EVENT, text: CARD }),
  ).rejects.toThrow("the mod did not answer session.message within 100 ms")
  expect(stopped.written).toHaveLength(1)
})

test("rows that wait though no further prompt quotes them are named in the log", () => {
  const { session, warned } = driven()
  session.observe({ kind: "rows-read", uuids: ["row-1"] })
  expect(warned).toEqual([])
  session.observe({ kind: "rows-waiting", uuids: ["row-2", "row-3"] })
  expect(warned).toEqual([expect.stringMatching(/row-2.*row-3/)])
})

test("a card the session refused rejects with what it said", async () => {
  const refusing = driven(() => ({ as: "prompt", deny: "the conversation is compacting" }))

  await expect(
    refusing.session.show({ content: BLOCKS, eventId: EVENT, text: CARD }),
  ).rejects.toThrow("the session refused the card: the conversation is compacting")
})

test("a card with no Envoy event of its own is handed over without one", async () => {
  const mod = driven(() => ({ as: "row", uuid: "row-1" }))

  await mod.session.show({ content: BLOCKS, text: CARD })

  expect(mod.written[0]?.eventId).toBeUndefined()
})

test("show returns the row uuid when the mod appended the card as a row", async () => {
  const mod = driven(() => ({ as: "row", uuid: "row-receipt-1" }))

  const answer = await mod.session.show({ content: BLOCKS, eventId: EVENT, text: CARD })

  expect(answer).toEqual({ as: "row", uuid: "row-receipt-1" })
})

test("show returns a prompt answer when the mod submitted the card as a prompt", async () => {
  const mod = driven(() => ({ as: "prompt" }))

  const answer = await mod.session.show({ content: BLOCKS, eventId: EVENT, text: CARD })

  expect(answer).toEqual({ as: "prompt" })
})

// If this test fails because it is brittle, delete it.
test("the rows the mod stamped are claimed by their uuids", () => {
  const mod = driven(() => ({ as: "row", uuid: "row-card" }))

  mod.session.observe({
    door: "note",
    kind: "append",
    message: { content: BLOCKS, role: "user", type: "user" },
    origin: { kind: "plugin", name: "claude-envoy" },
    uuid: "row-card",
    wrote: "message",
  })
  mod.session.observe({
    door: "prompt",
    kind: "append",
    message: { content: [{ text: "quoting row-card", type: "text" }], role: "user", type: "user" },
    origin: { kind: "plugin", name: "claude-envoy" },
    uuid: "row-pointer",
    wrote: "pointer",
  })
  mod.session.observe({
    door: "note",
    kind: "append",
    message: {
      content: [{ text: "another mod's context", type: "text" }],
      role: "user",
      type: "user",
    },
    origin: { kind: "plugin", name: "spike-mod2" },
    uuid: "row-elsewhere",
  })

  expect(mod.session.appendedRow("row-card")).toBe(true)
  expect(mod.session.appendedRow("row-elsewhere")).toBe(false)
  expect(mod.session.appendedRow("row-pointer")).toBe(false)
  expect(mod.session.runsUnreadPrompt("row-pointer")).toBe(true)
  expect(mod.session.runsUnreadPrompt("row-card")).toBe(false)
})

const GIVEN_UP = [
  { when: "while its line waits for a request", isUnanswered: false, isLeft: false },
  { when: "before that mod has answered", isUnanswered: true, isLeft: false },
  {
    when: "after its terminal has left the session in which its line waits",
    isUnanswered: false,
    isLeft: true,
  },
] as const

test.each([
  ...GIVEN_UP.map((at) => ({ ...at, what: "card" })),
  ...GIVEN_UP.map((at) => ({ ...at, what: "status line" })),
])(
  "a $what is not shown where the mod that took it is given up $when, and the next mod's $what waits on",
  async ({ what, isUnanswered, isLeft }) => {
    const seat = createModSeat(() => session.modGivenUp())
    let asked = 0
    const session: ModSession = modSession({
      link: {
        connected: () => true,
        async request(_call, _args, options) {
          asked += 1
          options?.taken?.(0)
          options?.takenBy?.(seat.holder)
          if (isUnanswered && asked === 1) seat.givesUp()
          return { as: "row", uuid: `row-${asked}`, waits: true } as never
        },
      },
      warn: () => undefined,
    })
    const ends: unknown[] = []
    const shows = async (eventId: string): Promise<void> => {
      const { end } =
        what === "card"
          ? await session.show({ content: BLOCKS, eventId, text: CARD })
          : await session.showLine(eventId)
      end?.then(
        (taken) => ends.push(taken),
        (error: unknown) => ends.push(error),
      )
    }
    await shows(EVENT)
    if (isLeft) session.observe({ kind: "session-end", reason: "clear" })
    if (!isUnanswered) seat.givesUp()
    await shows("evt-43")
    await settled()
    expect(ends).toEqual([expect.any(ModRequestGoneError)])
  },
)

test("a person's message answers with the row an append wrote, and with none for a prompt", async () => {
  const stored = driven(() => ({ as: "row", uuid: "row-person" }))
  const delivered = { content: BLOCKS, eventId: EVENT, messageId: MESSAGE, text: "ship it" }

  expect(await stored.session.deliver(delivered)).toEqual({ row: "row-person" })
  expect(stored.written).toEqual([
    {
      content: BLOCKS,
      eventId: EVENT,
      message: { kind: "person", messageId: MESSAGE, text: "ship it" },
    },
  ])

  const prompted = driven(() => ({ as: "prompt" }))
  expect(await prompted.session.deliver(delivered)).toEqual({})
})

test("a card whose row ended with a hundred others before the mod's answer came is taken", async () => {
  const session: ModSession = modSession({
    link: {
      connected: () => true,
      async request() {
        const uuids = ["row-1", ...Array.from({ length: 99 }, () => randomUUID())]
        session.observe({ kind: "rows-read", uuids })
        return { as: "row", uuid: "row-1", waits: true } as never
      },
    },
    warn: () => undefined,
  })
  const { end } = await session.show({ content: BLOCKS, text: CARD })
  expect(await Promise.race([end, settled().then(() => "never")])).toBe("taken")
})

test("a person's prompt the session dropped is reported, and a refused row throws", async () => {
  const dropped = driven(() => ({ as: "prompt", deny: "a UserPromptSubmit hook blocked it" }))
  const failures: unknown[] = []
  const delivered = { content: BLOCKS, messageId: MESSAGE, text: "ship it" }

  expect(
    await dropped.session.deliver({ ...delivered, failed: (error) => failures.push(error) }),
  ).toEqual({})
  await settled()
  expect(String(failures[0])).toContain("a UserPromptSubmit hook blocked it")

  const refused = driven(() => ({ as: "row", deny: "the conversation is compacting" }))
  await expect(
    refused.session.deliver({ ...delivered, failed: (error) => failures.push(error) }),
  ).rejects.toThrow("the conversation is compacting")
})

// If this test fails because it is brittle, delete it.
test("a cancel reads only a withdrawal the mod committed under its own token", async () => {
  const token = randomUUID()
  const committed = { token, withdrawn: [MESSAGE] }
  const answers: ModCallResults["session.withdraw-cancel"][] = [
    { cancelled: false, stop: committed },
    { cancelled: true },
    { cancelled: false },
    { cancelled: false, stop: { token: randomUUID(), withdrawn: [] } },
  ]
  const bounds: (number | undefined)[] = []
  const warned: string[] = []
  const session = modSession({
    link: {
      connected: () => true,
      request<N extends ModCallName>(
        call: N,
        args: ModCallArguments[N],
        options?: { readonly timeoutMs?: number },
      ): Promise<ModCallResults[N]> {
        if (call !== "session.withdraw-cancel") {
          return Promise.reject(new Error(`the cancel made an unexpected mod call: ${call}`))
        }
        expect(args as ModCallArguments["session.withdraw-cancel"]).toEqual({ token })
        bounds.push(options?.timeoutMs)
        const answer = answers.shift()
        return answer === undefined
          ? Promise.reject(new Error("the mod did not answer session.withdraw-cancel"))
          : (Promise.resolve(answer) as Promise<ModCallResults[N]>)
      },
    },
    warn: (text) => warned.push(text),
  })
  expect(await session.cancelStop(token, 900)).toEqual(committed)
  for (let left = 3; left > 0; left -= 1) {
    expect(await session.cancelStop(token, 900)).toBeUndefined()
  }
  expect(warned).toEqual([])
  expect(await session.cancelStop(token, 900)).toBeUndefined()
  expect(warned).toHaveLength(1)
  expect(warned[0]).toContain(token)
  expect(warned[0]).toContain("the mod did not answer session.withdraw-cancel")
  expect(bounds).toEqual([900, 900, 900, 900, 900])
})

// If this test fails because it is brittle, delete it.
test("a cancel the mod does not answer within its bound is warned, naming its token", async () => {
  const token = randomUUID()
  const warned: string[] = []
  const session = modSession({
    link: {
      connected: () => true,
      request<N extends ModCallName>(
        call: N,
        args: ModCallArguments[N],
        options?: { readonly timeoutMs?: number },
      ): Promise<ModCallResults[N]> {
        if (call !== "session.withdraw-cancel") {
          return Promise.reject(new Error(`the cancel made an unexpected mod call: ${call}`))
        }
        expect(args as ModCallArguments["session.withdraw-cancel"]).toEqual({ token })
        return unanswered(call, options?.timeoutMs)
      },
    },
    warn: (text) => warned.push(text),
  })
  expect(await session.cancelStop(token, 50)).toBeUndefined()
  expect(warned).toHaveLength(1)
  expect(warned[0]).toContain(token)
  expect(warned[0]).toContain("the mod did not answer session.withdraw-cancel within 50 ms")
})

test("a state answer that lands during a Send's guarded Enter does not refuse the Send", async () => {
  const answers: { readonly [N in ModCallName]?: ModCallResults[N] } = {
    "session.message": { as: "prompt", deny: HOST_STOPPED },
    "composer.prepare": {},
    "composer.ready": { ready: true },
    "composer.finish": { kind: "prompt", uuid: "recovered-row" },
    "session.state": { interactive: true, idle: true, unread: [] },
  }
  const recovered: string[] = []
  const session = modSession({
    link: {
      connected: () => true,
      request<N extends ModCallName>(call: N): Promise<ModCallResults[N]> {
        const answer = answers[call]
        return answer === undefined
          ? Promise.reject(new Error(`the Send made an unexpected mod call: ${call}`))
          : Promise.resolve(answer as ModCallResults[N])
      },
    },
    pane: {
      verify: async () => undefined,
      key: async (_, { ready, current, beforeWrite }) => {
        if (!(await ready())) return false
        session.refreshStopState()
        await settled()
        if (!current()) return false
        beforeWrite()
        return true
      },
    },
    warn: () => undefined,
  })
  await session.deliver({
    text: CARD,
    messageId: MESSAGE,
    content: BLOCKS,
    recordRecovered: async (uuid) => {
      recovered.push(uuid)
    },
  })
  expect(recovered).toEqual(["recovered-row"])
})

const NO_ANSWER = new Error("the mod did not answer in time")

async function guardedEnd(
  isTyped: boolean,
  finish: (sent: boolean) => ModCallResults["composer.finish"] | Error,
  recordRecovered: () => Promise<void> = async () => undefined,
): Promise<unknown> {
  const answers: { readonly [N in ModCallName]?: ModCallResults[N] } = {
    "session.message": { as: "prompt", deny: HOST_STOPPED },
    "composer.prepare": {},
    "composer.ready": { ready: true },
  }
  const session = modSession({
    link: {
      connected: () => true,
      async request<N extends ModCallName>(
        call: N,
        args: ModCallArguments[N],
      ): Promise<ModCallResults[N]> {
        if (call !== "composer.finish") return answers[call] as never
        const finished = finish((args as ModCallArguments["composer.finish"]).sent)
        if (finished instanceof Error) throw finished
        return finished as never
      },
    },
    pane: {
      verify: async () => undefined,
      key: async (_key, { ready, current, beforeWrite }) => {
        if (!isTyped || !(await ready()) || !current()) return false
        beforeWrite()
        return true
      },
    },
    warn: () => undefined,
  })
  const sent = session.deliver({
    text: CARD,
    messageId: MESSAGE,
    content: BLOCKS,
    recordRecovered,
  })
  return await sent.then(
    () => "taken",
    (error: Error) => error.constructor,
  )
}

test.each([
  ["was typed and never answered", true, NO_ANSWER, ComposerSendUnsure],
  [
    "was typed and called off in time",
    true,
    { kind: "refused", reason: "cancelled" },
    ComposerSendRefused,
  ],
  ["was typed and had already gone in", true, { kind: "prompt", uuid: "recovered-row" }, "taken"],
  ["was never typed and never answered", false, NO_ANSWER, ComposerSendRefused],
] as const)(
  "a guarded Send whose Enter %s is refused only where its words did not go in",
  async (_, isTyped, last, expected) => {
    expect(await guardedEnd(isTyped, (sent) => (sent ? NO_ANSWER : last))).toBe(expected)
  },
)

test("a guarded Send that went in is not called refused where its row cannot be recorded", async () => {
  const end = await guardedEnd(
    true,
    () => ({ kind: "prompt", uuid: "recovered-row" }),
    () => Promise.reject(new Error("no space left")),
  )
  expect(end).toBe(ComposerSendUnsure)
})

test.each([
  ["nothing", "before", false],
  ["a /clear", "before", true],
  ["a /clear", "after", true],
] as const)(
  "a person's message that a server sends before the mod finds it ends once the model has it, with %s kept from before, which the server reads %s the mod's answer",
  async (_, when, isCleared) => {
    const { clock, passes } = heldClock()
    let session = STARTED_SESSION
    let read = ""
    const { directory, events, handoffFile, request, run, server } = await startMod({
      clock,
      sessionId: () => {
        read = session
        return session
      },
      submit: async ({ text }, terminal) => {
        await terminal.enters({ text, uuid: "line" })
        await terminal.run("turn.start", { text, turnId: "turn" })
        return { text }
      },
    })
    await run("session.start", { cwd: directory, isInteractive: true })
    await until("the start of the session", () => events.some(({ kind }) => kind === "hello"))
    await server.close()
    if (isCleared) {
      session = "after-the-clear"
      await writeSessionHandoff(handoffFile, session)
      await run("session.end", { reason: "clear" })
      await until("the mod to read its next session", () => read === session)
    }
    const next = await startModLink({
      sessionId: session,
      env: { XDG_RUNTIME_DIR: directory },
      handoffFile,
      attribute: (row) => claude.attributeRow(row),
    })
    onTestFinished(() => next.close())
    const claude: ModSession = modSession({ link: next, warn: () => undefined })
    const heard: ModEvent[] = []
    const reads = async () => {
      for await (const event of next.events) {
        heard.push(event)
        claude.observe(event)
      }
    }
    if (when === "before") void reads()
    const delivered = claude.deliver({
      text: WORDS,
      messageId: MESSAGE,
      content: [{ type: "text", text: WORDS }],
      eventId: EVENT,
      saveAttempt: async () => undefined,
      attribute: async () => undefined,
    })
    await untilItComes(passes, next.connected)
    const { end } = await delivered
    if (when === "after") void reads()
    await request("turn")
    await until("the read of the message's row", () =>
      heard.some((event) => event.kind === "rows-read" && event.uuids.includes("line")),
    )
    let ended = "never"
    void end?.then((as) => {
      ended = as
    })
    await settled()
    expect({ waited: end !== undefined, ended }).toEqual({ waited: true, ended: "taken" })
  },
)

test.each(["no sending", "a sending"] as const)(
  "a person's message that comes again as a card, while %s of this process waits for its line, takes that line only where none does",
  async (waits) => {
    const { session } = driven(() => ({ as: "prompt", waits: true }))
    const delivered = { content: BLOCKS, eventId: EVENT, messageId: MESSAGE, text: WORDS }
    if (waits === "a sending") await session.deliver(delivered)
    const taken: string[] = []
    const { end } = await session.show({
      content: BLOCKS,
      text: CARD,
      dispatchMessageId: delivered.messageId,
      attribute: async (row) => {
        taken.push(row)
      },
    })
    let ended = "never"
    void end?.then((as) => {
      ended = as
    })
    session.observe({
      kind: "append",
      uuid: "line",
      door: "delivery",
      origin: { kind: "plugin", name: "claude-envoy" },
      message: { content: [{ text: WORDS, type: "text" }], role: "user", type: "user" },
      wrote: "message",
      dispatchMessageId: delivered.messageId,
    })
    session.observe({ kind: "rows-read", uuids: ["line"] })
    await settled()
    expect({ taken, ended }).toEqual(
      waits === "a sending" ? { taken: [], ended: "never" } : { taken: ["line"], ended: "taken" },
    )
  },
)

test.each(["card", "person's message"] as const)(
  "a %s keeps its end through a session's end that is older than its request, read before or after its answer, and not through a later one",
  async (kind) => {
    const endAfter = async (readBefore: number, readAfter: number) => {
      const endsSessions = (count: number) => {
        for (let ended = 0; ended < count; ended += 1) {
          session.observe({ kind: "session-end", reason: "clear" })
        }
      }
      const session: ModSession = modSession({
        link: {
          connected: () => true,
          async request(_call, _args, requestOptions) {
            requestOptions?.taken?.(1)
            endsSessions(readBefore)
            return { as: "row", uuid: "row-1", waits: true } as never
          },
        },
        warn: () => undefined,
      })
      const input = { content: BLOCKS, text: CARD }
      const { end } = await (kind === "card"
        ? session.show(input)
        : session.deliver({ ...input, messageId: MESSAGE }))
      endsSessions(readAfter)
      session.observe({ kind: "rows-read", uuids: ["row-1"] })
      return await Promise.race([end, settled().then(() => "never")])
    }
    expect({
      after: [await endAfter(0, 1), await endAfter(0, 2)],
      before: [await endAfter(1, 0), await endAfter(1, 1)],
    }).toEqual({ after: ["taken", "never"], before: ["taken", "never"] })
  },
)

test.each([
  { sentTo: "the session that ends", session: "session-a", ended: "never" },
  { sentTo: "the session after it", session: "session-b", ended: "taken" },
  { sentTo: "an id set by hand", session: "qa", followsSessionId: false, ended: "never" },
])("the end of a session leaves only its own cards behind: $sentTo", async (row) => {
  const session = modSession({
    link: {
      connected: () => true,
      async request(_call, _args, requestOptions) {
        requestOptions?.taken?.(0)
        return { as: "row", uuid: "row-1", waits: true } as never
      },
    },
    sessionId: () => row.session,
    followsSessionId: row.followsSessionId ?? true,
    warn: () => undefined,
  })
  session.observe({
    claudeVersion: "2.1.355",
    interactive: true,
    kind: "hello",
    sessionId: "session-a",
  })
  const { end } = await session.show({ content: BLOCKS, text: CARD })
  session.observe({ kind: "session-end", reason: "clear" })
  session.observe({ kind: "session-id", sessionId: "session-b" })
  session.observe({ kind: "rows-read", uuids: ["row-1"] })
  expect(await Promise.race([end, settled().then(() => "never")])).toBe(row.ended)
})

test("a card for the session after a /clear ends with that session, also where the plugin has not named it yet", async () => {
  const session = modSession({
    link: {
      connected: () => true,
      async request(_call, _args, requestOptions) {
        requestOptions?.taken?.(0)
        return { as: "row", uuid: "row-1", waits: true } as never
      },
    },
    sessionId: () => "session-b",
    warn: () => undefined,
  })
  session.observe({
    claudeVersion: "2.1.355",
    interactive: true,
    kind: "hello",
    sessionId: "session-a",
  })
  const { end } = await session.show({ content: BLOCKS, text: CARD })
  session.observe({ kind: "session-end", reason: "clear", sessionId: "session-b" })
  session.observe({ kind: "session-id", sessionId: "session-c" })
  session.observe({ kind: "rows-read", uuids: ["row-1"] })
  expect(await Promise.race([end, settled().then(() => "never")])).toBe("never")
})

test("a Stop ends the sending that came back of a message sent twice, and leaves the other one open", async () => {
  const tokens: (string | undefined)[] = []
  const session = modSession({
    link: {
      connected: () => true,
      async request(_call, args) {
        tokens.push((args as { readonly attributionToken?: string }).attributionToken)
        return { as: "prompt", waits: true } as never
      },
    },
    warn: () => undefined,
  })
  const attribute = async () => undefined
  const sending = { attribute, content: BLOCKS, messageId: MESSAGE, text: "ship it" }
  const first = await session.deliver({ ...sending, eventId: EVENT })
  const second = await session.deliver({ ...sending, eventId: "evt-43" })
  const [, back] = tokens
  if (back === undefined) throw new Error("the second sending has no token")
  const stop = { token: "turn", withdrawn: [], letGo: [back] }
  session.observe({ kind: "turn-complete", turnId: "turn", stopReason: "aborted", stop })
  expect(await Promise.race([first.end, settled().then(() => "open")])).toBe("open")
  expect(await second.end).toBe("let go")
})

test.each([
  { id: "Claude Code's own", followsSessionId: true, named: "session-a" },
  { id: "one set by hand", followsSessionId: false, named: undefined },
])("a command and a side question name their session only by $id", async (row) => {
  const names: (string | undefined)[] = []
  const session = modSession({
    link: {
      connected: () => true,
      async request(_call, _args, requestOptions) {
        names.push(requestOptions?.sessionId)
        return { isAnswered: true, text: "done" } as never
      },
    },
    sessionId: () => "session-a",
    followsSessionId: row.followsSessionId,
    warn: () => undefined,
  })
  await session.runCommand("cost", "")
  await session.fork("Which day is it?")
  expect(names).toEqual([row.named, row.named])
})

test.each(["command", "prompt"] as const)(
  "a %s that is sent again after a Stop names the session that it was for, though a /clear came in between",
  async (kind) => {
    let sessionId = "session-a"
    const names: (string | undefined)[] = []
    const answers: { readonly [Name in ModCallName]?: unknown } = {
      "command.run": { stopped: true },
      "session.message": { as: "prompt", deny: HOST_STOPPED },
      "composer.prepare": {},
      "composer.ready": { ready: true },
      "composer.finish": kind === "command" ? { kind } : { kind, uuid: "recovered-row" },
      "composer.run": { text: "done" },
    }
    const session = modSession({
      link: {
        connected: () => true,
        async request(call, _args, requestOptions) {
          if (call === "composer.prepare" || call === "composer.run")
            names.push(requestOptions?.sessionId)
          return answers[call] as never
        },
      },
      pane: {
        verify: async () => {
          sessionId = "session-b"
        },
        key: async (_, { ready, current, beforeWrite }) => {
          if (!(await ready()) || !current()) return false
          beforeWrite()
          return true
        },
      },
      sessionId: () => sessionId,
      warn: () => undefined,
    })
    const recordRecovered = async (): Promise<void> => undefined
    if (kind === "command") await session.runCommand("cost", "", "/cost")
    else {
      await session.deliver({ content: BLOCKS, messageId: MESSAGE, recordRecovered, text: CARD })
    }
    expect(names).toEqual(kind === "command" ? ["session-a", "session-a"] : ["session-a"])
  },
)

test("a card ends as withdrawn once the mod says that it took the card back, and waits on after any other answer", async () => {
  const ends: ModCallResults["session.take-back"]["end"][] = ["not-known", "seen", "withdrawn"]
  const asked: ModCallArguments["session.take-back"][] = []
  const session = modSession({
    link: {
      connected: () => true,
      request<N extends ModCallName>(call: N, args: ModCallArguments[N]) {
        const answers: { readonly [Name in ModCallName]?: () => unknown } = {
          "session.message": () => ({ as: "row", uuid: "held-row", waits: true }),
          "session.take-back": () => {
            asked.push(args as ModCallArguments["session.take-back"])
            return { end: ends.shift() }
          },
        }
        return Promise.resolve(answers[call]?.()) as Promise<ModCallResults[N]>
      },
    },
    warn: () => undefined,
  })
  const shown = await session.show({ content: BLOCKS, eventId: EVENT, text: CARD })
  let end: string | undefined
  void shown.end?.then((as) => {
    end = as
  })

  expect(await session.takeBack({ eventId: EVENT, text: CARD })).toBe("not-known")
  expect(await session.takeBack({ eventId: EVENT, text: CARD })).toBe("seen")
  await settled()
  expect(end).toBeUndefined()
  expect(await session.takeBack({ eventId: EVENT, sessionId: "earlier", text: CARD })).toBe(
    "withdrawn",
  )
  await settled()
  expect(end).toBe("withdrawn")
  expect(asked).toEqual([
    { eventId: EVENT },
    { eventId: EVENT },
    { eventId: EVENT, sessionId: "earlier" },
  ])
})
