import { afterEach, expect, test } from "bun:test"
import type { DispatchDelivery, RenderInboundResult } from "@legion/envoy-client/delivery"
import { type DispatchClient, DispatchServiceError } from "@legion/envoy-client/dispatch-http"
import { actOnAttempt, resetUserTurnAcceptsForTests } from "@legion/pi-shared/accept-user-turn"
import { handledAttemptKey } from "@legion/pi-shared/dispatch-user-turn"
import { temporaryDirectory } from "@legion/test-fixtures/temporary-directories"
import { until } from "@legion/test-fixtures/wait"
import { createCodexUserTurnRouter } from "../src/codex/codex-user-turns"
import { readUserTurnState, userTurnState, userTurnStateFile } from "../src/user-turn-state"

afterEach(resetUserTurnAcceptsForTests)

const directory = temporaryDirectory("codex-handoff-record")

const MESSAGE = "44444444-4444-4444-8444-444444444444"
const LATER = "55555555-5555-4555-8555-555555555555"
const FRESH = "66666666-6666-4666-8666-666666666666"

function frame(id = MESSAGE): RenderInboundResult {
  const delivery = {
    attempt: 1,
    body: `words of ${id}`,
    broadcastId: undefined,
    id,
    issueKey: null,
    mode: "steer",
    resource: "message",
  } as unknown as DispatchDelivery
  return {
    content: delivery.body,
    delivery,
    dispatchActor: { id: "alice", kind: "user" },
    envelope: { event_id: `evt-${id}`, source: "dispatch" },
  } as unknown as RenderInboundResult
}

// A Dispatch stand-in that keeps each attempt's handoff as Dispatch does: an accept that asks for
// it holds it pending, and a record makes it recorded.
async function codexSession(
  name: string,
  record: (asked: number) => Error | undefined,
  nativeReady?: () => Promise<void>,
) {
  const file = userTurnStateFile(directory, name)
  const calls: string[] = []
  const warnings: string[] = []
  const retries: (() => void)[] = []
  const handoffs = new Map<string, "pending" | "recorded">()
  let records = 0
  const stored = (id: string) => {
    const handoff = handoffs.get(id)
    return {
      body: `words of ${id}`,
      delivery: "steer",
      message_id: id,
      write_receipt: "pending",
      ...(handoff === undefined ? {} : { handoff }),
    }
  }
  const client = {
    acceptMessageDelivery: async (
      id: string,
      _attempt: number,
      _input: unknown,
      options?: { readonly handoff?: "required" },
    ) => {
      calls.push(`accept ${id} handoff=${options?.handoff ?? "none"}`)
      if (options?.handoff === "required") handoffs.set(id, "pending")
      return stored(id)
    },
    recoverMessageDelivery: async (id: string) => {
      calls.push(`recover ${id}`)
      return stored(id)
    },
    recordMessageDeliveryHandoff: async (id: string, _attempt: number, input: unknown) => {
      calls.push(`handoff ${id} ${JSON.stringify(input)}`)
      const refusal = record(++records)
      if (refusal !== undefined) throw refusal
      handoffs.set(id, "recorded")
      return stored(id)
    },
    confirmMessageDeliveryWritten: async (id: string) => {
      calls.push(`written ${id}`)
      return { ...stored(id), write_receipt: "written" }
    },
  } as unknown as DispatchClient
  const router = async () =>
    createCodexUserTurnRouter({
      taken: async () => undefined,
      sessionId: () => "s1",
      state: userTurnState(file, await readUserTurnState(file)),
      dispatch: async () => client,
      nativeAdmission: { ready: () => true, held: () => false },
      ...(nativeReady === undefined ? {} : { nativeReady }),
      deliver: async (item) => {
        calls.push(
          `deliver ${item.dispatchMessageId} after handoff ${handoffs.get(item.dispatchMessageId ?? "") ?? "none"}`,
        )
      },
      expect: () => undefined,
      reply: async () => {
        throw new Error("a plain Send posts no reply")
      },
      ask: async () => {
        throw new Error("a Send asks no side question")
      },
      warn: (text) => warnings.push(text),
      retryAfter: (retry) => retries.push(retry),
    })
  return { calls, warnings, retries, router, handoff: (id = MESSAGE) => handoffs.get(id) }
}

const asSession = (id: string) => `handoff ${id} {"actor":{"kind":"session","id":"s1"}}`
const unavailable = () => new DispatchServiceError("UNAVAILABLE", 503, "Dispatch is restarting")

test("a person's Send is recorded handed over in Dispatch before Codex gets it, so a process that ends between Codex's write and the Send's write receipt leaves Dispatch a handed-over record, not a Send it may call not delivered", async () => {
  const session = await codexSession("recorded-before-codex", () => undefined)
  const router = await session.router()
  const prepared = await router.prepare(
    frame(),
    () => undefined,
    () => undefined,
  )
  await prepared?.handoff()
  expect(session.calls).toEqual([
    `accept ${MESSAGE} handoff=required`,
    asSession(MESSAGE),
    `deliver ${MESSAGE} after handoff recorded`,
  ])
  expect(session.handoff()).toBe("recorded")
})

test("a Send whose handoff record Dispatch cannot take yet waits, unwritten and not yet started, so the frames behind it wait too, and goes to Codex once Dispatch takes it", async () => {
  const session = await codexSession("record-held", (asked) =>
    asked === 1 ? unavailable() : undefined,
  )
  const router = await session.router()
  let started = 0
  const prepared = await router.prepare(
    frame(),
    () => undefined,
    () => {
      started++
    },
  )
  const handing = prepared?.handoff()
  await until("the held record's pause", () => session.retries.length === 1)
  expect(session.calls).toEqual([`accept ${MESSAGE} handoff=required`, asSession(MESSAGE)])
  expect(started).toBe(0)
  expect(session.warnings.some((line) => line.includes("waits for its handoff record"))).toBe(true)
  session.retries[0]?.()
  await handing
  expect(started).toBe(1)
  expect(session.calls).toEqual([
    `accept ${MESSAGE} handoff=required`,
    asSession(MESSAGE),
    asSession(MESSAGE),
    `deliver ${MESSAGE} after handoff recorded`,
  ])
})

test("a Send whose handoff record Dispatch refuses for good never goes to Codex, and a later frame of it delivers nothing", async () => {
  const session = await codexSession(
    "record-refused",
    () => new DispatchServiceError("MESSAGE_NOT_FOUND", 404, "message not found"),
  )
  const router = await session.router()
  const prepared = await router.prepare(
    frame(),
    () => undefined,
    () => undefined,
  )
  await prepared?.handoff()
  expect(session.calls).toEqual([`accept ${MESSAGE} handoff=required`, asSession(MESSAGE)])
  expect(session.warnings.some((line) => line.includes("never goes to Codex"))).toBe(true)
  const again = await router.prepare(
    frame(),
    () => undefined,
    () => undefined,
  )
  await again?.handoff()
  expect(session.calls).toEqual([`accept ${MESSAGE} handoff=required`, asSession(MESSAGE)])
})

test("a restarted process's recovery records a reserved Send's handoff before it hands the Send to Codex", async () => {
  const session = await codexSession("recovered-before-codex", () => undefined)
  const first = await session.router()
  expect(
    await first.prepare(
      frame(),
      () => undefined,
      () => undefined,
    ),
  ).toBeDefined()
  resetUserTurnAcceptsForTests()
  const restarted = await session.router()
  await restarted.recover()
  expect(session.calls).toEqual([
    `accept ${MESSAGE} handoff=required`,
    `recover ${MESSAGE}`,
    asSession(MESSAGE),
    `deliver ${MESSAGE} after handoff recorded`,
  ])
})

test("a recovered Send whose handoff record waits holds its place: a later frame's Send goes to Codex only after it", async () => {
  const session = await codexSession("recovered-held-in-order", (asked) =>
    asked === 1 ? unavailable() : undefined,
  )
  const first = await session.router()
  expect(
    await first.prepare(
      frame(),
      () => undefined,
      () => undefined,
    ),
  ).toBeDefined()
  resetUserTurnAcceptsForTests()
  const restarted = await session.router()
  const recovering = restarted.recover()
  await until("the recovered Send's held record", () => session.retries.length === 1)
  const later = await restarted.prepare(
    frame(LATER),
    () => undefined,
    () => undefined,
  )
  const handingLater = later?.handoff()
  await until("the later Send's accept", () =>
    session.calls.includes(`accept ${LATER} handoff=required`),
  )
  expect(session.calls.some((call) => call.startsWith("deliver"))).toBe(false)
  session.retries[0]?.()
  await Promise.all([recovering, handingLater])
  expect(session.calls.filter((call) => call.startsWith("deliver"))).toEqual([
    `deliver ${MESSAGE} after handoff recorded`,
    `deliver ${LATER} after handoff recorded`,
  ])
})

test("a fresh frame's Send waits behind every Send a restarted process recovers, though the first of them waits for its record", async () => {
  const session = await codexSession("recovered-pass-in-order", (asked) =>
    asked === 1 ? unavailable() : undefined,
  )
  const first = await session.router()
  for (const id of [MESSAGE, LATER]) {
    expect(
      await first.prepare(
        frame(id),
        () => undefined,
        () => undefined,
      ),
    ).toBeDefined()
  }
  resetUserTurnAcceptsForTests()
  const restarted = await session.router()
  const recovering = restarted.recover()
  await until("the first recovered Send's held record", () => session.retries.length === 1)
  const fresh = await restarted.prepare(
    frame(FRESH),
    () => undefined,
    () => undefined,
  )
  const handingFresh = fresh?.handoff()
  await until("the fresh Send's accept", () =>
    session.calls.includes(`accept ${FRESH} handoff=required`),
  )
  session.retries[0]?.()
  await Promise.all([recovering, handingFresh])
  expect(session.calls.filter((call) => call.startsWith("deliver"))).toEqual([
    `deliver ${MESSAGE} after handoff recorded`,
    `deliver ${LATER} after handoff recorded`,
    `deliver ${FRESH} after handoff recorded`,
  ])
})

test("a fresh frame that arrives while a restarted process's recovery waits for Codex goes after every Send that recovery restores", async () => {
  // Recovery's own wait for Codex is held; the fresh frame's passes at once, as where recovery's
  // preflight takes longer than a frame's accept.
  const ready = Promise.withResolvers<void>()
  let restarted = false
  let waits = 0
  const session = await codexSession(
    "recovery-preflight-in-order",
    () => undefined,
    () => (restarted && waits++ === 0 ? ready.promise : Promise.resolve()),
  )
  const first = await session.router()
  for (const id of [MESSAGE, LATER]) {
    expect(
      await first.prepare(
        frame(id),
        () => undefined,
        () => undefined,
      ),
    ).toBeDefined()
  }
  resetUserTurnAcceptsForTests()
  restarted = true
  const router = await session.router()
  const recovering = router.recover()
  await until("the recovery's wait for Codex", () => waits === 1)
  const fresh = await router.prepare(
    frame(FRESH),
    () => undefined,
    () => undefined,
  )
  const handingFresh = fresh?.handoff()
  await until("the fresh Send's accept", () =>
    session.calls.includes(`accept ${FRESH} handoff=required`),
  )
  expect(session.calls.some((call) => call.startsWith("deliver"))).toBe(false)
  ready.resolve()
  await Promise.all([recovering, handingFresh])
  expect(session.calls.filter((call) => call.startsWith("deliver"))).toEqual([
    `deliver ${MESSAGE} after handoff recorded`,
    `deliver ${LATER} after handoff recorded`,
    `deliver ${FRESH} after handoff recorded`,
  ])
})

test("a deferred reservation retains its order when the attempt owner leaves", async () => {
  const session = await codexSession("busy-first", () => undefined)
  const first = await session.router()
  for (const id of [MESSAGE, LATER]) {
    await first.prepare(frame(id), () => undefined, () => undefined)
  }
  resetUserTurnAcceptsForTests()
  const router = await session.router()
  const release = Promise.withResolvers<void>()
  const owner = actOnAttempt(handledAttemptKey(MESSAGE, 1), () => release.promise)
  const recovering = router.recover()
  const fresh = await router.prepare(frame(FRESH), () => undefined, () => undefined)
  const handing = fresh?.handoff()
  release.resolve()
  await Promise.all([owner, recovering, handing])
  expect(session.calls.filter((call) => call.startsWith("deliver"))).toEqual([
    `deliver ${MESSAGE} after handoff recorded`,
    `deliver ${LATER} after handoff recorded`,
    `deliver ${FRESH} after handoff recorded`,
  ])
})
