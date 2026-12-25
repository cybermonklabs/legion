import { afterEach, expect, test } from "bun:test"
import type { DispatchDelivery, RenderInboundResult } from "@legion/envoy-client/delivery"
import { type DispatchClient, DispatchServiceError } from "@legion/envoy-client/dispatch-http"
import { resetUserTurnAcceptsForTests } from "@legion/pi-shared/accept-user-turn"
import { temporaryDirectory } from "@legion/test-fixtures/temporary-directories"
import { until } from "@legion/test-fixtures/wait"
import { createCodexUserTurnRouter } from "../src/codex/codex-user-turns"
import { readUserTurnState, userTurnState, userTurnStateFile } from "../src/user-turn-state"

afterEach(resetUserTurnAcceptsForTests)

const directory = temporaryDirectory("codex-handoff-record")

const MESSAGE = "44444444-4444-4444-8444-444444444444"
const BODY = "check the dashboard"

function frame(): RenderInboundResult {
  const delivery = {
    attempt: 1,
    body: BODY,
    broadcastId: undefined,
    id: MESSAGE,
    issueKey: null,
    mode: "steer",
    resource: "message",
  } as unknown as DispatchDelivery
  return {
    content: BODY,
    delivery,
    dispatchActor: { id: "alice", kind: "user" },
    envelope: { event_id: "evt-1", source: "dispatch" },
  } as unknown as RenderInboundResult
}

// A Dispatch stand-in that keeps the attempt's handoff as Dispatch does: an accept that asks for
// it holds it pending, and a record makes it recorded.
async function codexSession(name: string, record: (asked: number) => Error | undefined) {
  const file = userTurnStateFile(directory, name)
  const calls: string[] = []
  const warnings: string[] = []
  const retries: (() => void)[] = []
  let handoff: "pending" | "recorded" | undefined
  let records = 0
  const stored = () => ({
    body: BODY,
    delivery: "steer",
    message_id: MESSAGE,
    write_receipt: "pending",
    ...(handoff === undefined ? {} : { handoff }),
  })
  const client = {
    acceptMessageDelivery: async (
      _id: string,
      _attempt: number,
      _input: unknown,
      options?: { readonly handoff?: "required" },
    ) => {
      calls.push(`accept handoff=${options?.handoff ?? "none"}`)
      if (options?.handoff === "required") handoff = "pending"
      return stored()
    },
    recoverMessageDelivery: async () => {
      calls.push("recover")
      return stored()
    },
    recordMessageDeliveryHandoff: async (_id: string, _attempt: number, input: unknown) => {
      calls.push(`handoff ${JSON.stringify(input)}`)
      const refusal = record(++records)
      if (refusal !== undefined) throw refusal
      handoff = "recorded"
      return stored()
    },
    confirmMessageDeliveryWritten: async () => {
      calls.push("written")
      return { ...stored(), write_receipt: "written" }
    },
  } as unknown as DispatchClient
  const router = async () =>
    createCodexUserTurnRouter({
      taken: async () => undefined,
      sessionId: () => "s1",
      state: userTurnState(file, await readUserTurnState(file)),
      dispatch: async () => client,
      nativeAdmission: { ready: () => true, held: () => false },
      deliver: async () => {
        calls.push(`deliver after handoff ${handoff ?? "none"}`)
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
  return { calls, warnings, retries, router, handoff: () => handoff }
}

const AS_SESSION = 'handoff {"actor":{"kind":"session","id":"s1"}}'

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
    "accept handoff=required",
    AS_SESSION,
    "deliver after handoff recorded",
  ])
  expect(session.handoff()).toBe("recorded")
  expect(session.calls).not.toContain("written")
})

test("a Send whose handoff record Dispatch cannot take yet waits, unwritten, and goes to Codex once Dispatch takes it", async () => {
  const session = await codexSession("record-held", (asked) =>
    asked === 1
      ? new DispatchServiceError("UNAVAILABLE", 503, "Dispatch is restarting")
      : undefined,
  )
  const router = await session.router()
  const prepared = await router.prepare(
    frame(),
    () => undefined,
    () => undefined,
  )
  const handing = prepared?.handoff()
  await until("the held record's pause", () => session.retries.length === 1)
  expect(session.calls).toEqual(["accept handoff=required", AS_SESSION])
  expect(session.warnings.some((line) => line.includes("waits for its handoff record"))).toBe(true)
  session.retries[0]?.()
  await handing
  expect(session.calls).toEqual([
    "accept handoff=required",
    AS_SESSION,
    AS_SESSION,
    "deliver after handoff recorded",
  ])
})

test("a Send whose handoff record Dispatch refuses for good never goes to Codex", async () => {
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
  expect(session.calls).toEqual(["accept handoff=required", AS_SESSION])
  expect(session.warnings.some((line) => line.includes("never goes to Codex"))).toBe(true)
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
    "accept handoff=required",
    "recover",
    AS_SESSION,
    "deliver after handoff recorded",
  ])
})
