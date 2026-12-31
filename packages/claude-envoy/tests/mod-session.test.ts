import { expect, test } from "bun:test"
import { randomUUID } from "node:crypto"
import {
  HOST_STOPPED,
  type ModCallArguments,
  type ModCallName,
  type ModCallResults,
} from "../hooks/mod-protocol"
import { modSession } from "../src/mod-session"
import { settled } from "./channel-session-harness"

const CARD = "Dispatch message from alice: the migration is approved."
const BLOCKS = [{ text: CARD, type: "text" }]
const MESSAGE = "33333333-3333-4333-8333-333333333333"
const EVENT = "evt-42"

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
    warn: () => undefined,
  })
  return { session, written }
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
  expect(await session.takeBack({ eventId: EVENT, text: CARD })).toBe("withdrawn")
  await settled()
  expect(end).toBe("withdrawn")
  expect(asked).toEqual([{ eventId: EVENT }, { eventId: EVENT }, { eventId: EVENT }])
})
