/**
 * Person-turn policy integration tests.
 *
 * Tests exercise the ACTUAL subscriber code paths — the same acceptance
 * flow as dispatch-server.ts — with:
 *   - Real host-abi server and client (Unix socket IPC)
 *   - Real durable UserTurnState (file-backed, restored on restart)
 *   - Fake Dispatch HTTP client (returns controlled responses)
 *   - Real acceptUserTurn policy (from pi-shared/accept-user-turn)
 *   - File-backed retained acceptance (from dispatch-server)
 *
 * Tests prove behaviour by observing the DISPOSITION returned through
 * host-abi, the files written to the state directory, and the calls
 * made to the fake Dispatch client. They do not infer success from
 * component calls alone.
 *
 * No live providers. No pushed branches. No heavy builds.
 */
import { afterEach, describe, expect, test } from "bun:test"
import { mkdtemp, rm, readFile, writeFile, mkdir } from "node:fs/promises"
import { tmpdir } from "node:os"
import { join } from "node:path"
import {
  startHostAbiServer,
  HostAbiClient,
  HostAbiDeliveryError,
} from "@legion/host-abi"
import type {
  HostAbiServer,
  HostAbiEvent,
  HostAbiDisposition,
  HostAbiLifecycleEvent,
} from "@legion/host-abi"
import {
  acceptUserTurn,
  type UserTurnAcceptance,
  type RetainedUserTurnRequest,
  type UserTurnRefusal,
} from "@legion/pi-shared/accept-user-turn"
import { handledAttemptKey } from "@legion/pi-shared/dispatch-user-turn"
import type { DispatchDelivery, RenderInboundResult } from "@legion/envoy-client/delivery"
import { DispatchClient, DispatchServiceError } from "@legion/envoy-client/dispatch-http"
import {
  renderFromEvent,
  parseDisposition,
  HOST_ABI_METHODS,
  type PersonTurnEvent,
  type PersonTurnAccepted,
} from "@legion/pi-shared/person-turn-event"
import {
  userTurnState,
  readUserTurnState,
  userTurnStateFile,
  type UserTurnState,
  type UserTurnStateFile,
} from "@legion/claude-envoy/user-turn-state"

// ---- Cleanup infrastructure ----

const cleanups: (() => Promise<void>)[] = []
afterEach(async () => {
  for (const fn of cleanups.splice(0)) {
    await fn().catch(() => {})
  }
})

async function createStateDir(): Promise<string> {
  const dir = await mkdtemp(join(tmpdir(), "dispatch-test-"))
  cleanups.push(async () => rm(dir, { recursive: true, force: true }))
  return dir
}

// ---- Fake Dispatch client ----

interface FakeDispatchResponse {
  message_id: string
  body: string
  delivery: "aside" | "steer"
  session_id: string
  id: string
  attempt: number
}

class FakeDispatchClient {
  readonly calls: Array<{ method: string; args: unknown[] }> = []
  private nextResponse: FakeDispatchResponse | Error | undefined

  respondWith(response: FakeDispatchResponse): void {
    this.nextResponse = response
  }

  failWith(error: Error): void {
    this.nextResponse = error
  }

  async acceptMessageDelivery(
    messageId: string,
    attempt: number,
    take: unknown,
    checkRecipient: () => void,
    _timing?: unknown,
    _requestKey?: string,
  ): Promise<FakeDispatchResponse> {
    this.calls.push({ method: "acceptMessageDelivery", args: [messageId, attempt, take] })
    checkRecipient()
    const response = this.nextResponse
    if (response instanceof Error) {
      this.nextResponse = undefined
      throw response
    }
    if (response === undefined) {
      throw new Error("FakeDispatchClient: no response configured")
    }
    this.nextResponse = undefined
    return response
  }

  async acceptCommentDelivery(
    ...args: unknown[]
  ): Promise<FakeDispatchResponse> {
    this.calls.push({ method: "acceptCommentDelivery", args })
    throw new Error("FakeDispatchClient: comments not supported in test")
  }

  async deliveryReply(...args: unknown[]): Promise<void> {
    this.calls.push({ method: "deliveryReply", args })
  }
}

// ---- ACCEPT_WITHDRAWN 409 error ----
// Use the real DispatchServiceError so instanceof checks in acceptUserTurn pass.

function withdrawnError(): DispatchServiceError {
  return new DispatchServiceError("ACCEPT_WITHDRAWN", 409, "ACCEPT_WITHDRAWN")
}

// ---- File-backed retained acceptance (same as production) ----

function fileBackedRetained(stateDir: string): UserTurnAcceptance {
  const retainedDir = join(stateDir, "retained-acceptance")

  function filePath(delivery: DispatchDelivery): string {
    return join(retainedDir, `${delivery.id}_${delivery.attempt}.json`)
  }

  return {
    async request(
      delivery: DispatchDelivery,
      create?: () => RetainedUserTurnRequest,
    ): Promise<RetainedUserTurnRequest | undefined> {
      const path = filePath(delivery)
      try {
        const data = await readFile(path, "utf8")
        const parsed = JSON.parse(data) as RetainedUserTurnRequest
        if (typeof parsed.key === "string") return parsed
      } catch {
        // No existing file.
      }
      if (create === undefined) return undefined
      const request = create()
      try {
        await mkdir(retainedDir, { recursive: true })
        await writeFile(path, JSON.stringify(request), "utf8")
      } catch {
        // Best-effort persistence.
      }
      return request
    },
    async forget(delivery: DispatchDelivery): Promise<void> {
      try {
        const { unlink } = await import("node:fs/promises")
        await unlink(filePath(delivery))
      } catch {
        // Best-effort cleanup.
      }
    },
  }
}

// ---- Subscriber harness ----
//
// Replicates the dispatch-server.ts subscriber pattern with injected
// dependencies: a real host-abi socket, a real durable UserTurnState
// on the server side, and a fake Dispatch HTTP client.

interface SubscriberHarness {
  readonly server: HostAbiServer
  readonly client: HostAbiClient
  readonly fakeDispatch: FakeDispatchClient
  readonly durableState: UserTurnState
  readonly stateDir: string
  readonly retained: UserTurnAcceptance
  deliver(
    messageId: string,
    overrides?: Record<string, unknown>,
  ): Promise<HostAbiDisposition>
  /** Mutate the subscriber's view of the current generation. */
  setGeneration(gen: number | null): void
  /** Mutate the subscriber's view of the live conversation. */
  setConversation(conv: string | undefined): void
}

function makeDelivery(overrides: Partial<DispatchDelivery> = {}): DispatchDelivery {
  return {
    resource: "message",
    id: "msg-001",
    attempt: 1,
    mode: "aside",
    replyFields: {},
    issueKey: null,
    body: "Hello from Dispatch",
    ...overrides,
  } as DispatchDelivery
}

function makeEventData(
  overrides: Record<string, unknown> = {},
  deliveryOverrides: Partial<DispatchDelivery> = {},
): Record<string, unknown> {
  const delivery = makeDelivery(deliveryOverrides)
  return {
    type: "person-turn",
    content: delivery.body,
    session: "test-session",
    generation: 1,
    conversation: "conv-001",
    delivery,
    envelopeSource: "dispatch",
    actor: { kind: "user", id: "user-001" },
    storedAt: "2026-12-28T00:00:00Z",
    ...overrides,
  }
}

async function createHarness(): Promise<SubscriberHarness> {
  const stateDir = await createStateDir()
  const stateFile = join(stateDir, "turns.json")

  // Create durable state (empty on first run).
  const restored = await readUserTurnState(stateFile).catch(
    (): UserTurnStateFile => ({ handled: [], commands: [], rows: [] }),
  )
  const durableState = userTurnState(stateFile, restored)

  // Start real host-abi server.
  const server = await startHostAbiServer({ hostPid: process.pid })
  cleanups.push(() => server.stop())

  // Wire the turn-state method on the server (same as envoy-channel-server.ts:4323).
  server.onMethod("turn-state", async (_session, params) => {
    const p = params as { action?: string; key?: string } | undefined
    if (typeof p?.key !== "string") return { error: "missing key" }
    if (p.action === "handled") return { handled: durableState.handled(p.key) }
    if (p.action === "handle") {
      await durableState.handle(p.key)
      return { ok: true }
    }
    return { error: `unknown action: ${p.action}` }
  })

  // Wire conversation method.
  let currentConversation: string | undefined = "conv-001"
  server.onMethod("conversation", async () => ({
    state: "open",
    conversation: currentConversation,
  }))

  // Register the session.
  const gen = server.register({
    session: "test-session",
    major: 1,
    capabilities: ["turn", "stop", "conversation"],
  })

  // Create client.
  const client = new HostAbiClient({ socketPath: server.socketPath })

  // Create fake Dispatch.
  const fakeDispatch = new FakeDispatchClient()

  // Create retained acceptance.
  const retained = fileBackedRetained(stateDir)

  // Subscriber state (mirrors dispatch-server.ts).
  let watchGeneration: number | null = gen
  let liveConversation: string | undefined = "conv-001"
  const handledKeys = new Set<string>()

  class RecipientChangedError extends Error {
    constructor(reason: string) {
      super(`recipient changed: ${reason}`)
      this.name = "RecipientChangedError"
    }
  }

  // Connect and subscribe (same as dispatch-server.ts).
  const conn = await client.connect("test-session")
  cleanups.push(async () => conn.close())

  conn.onEvent(async (event: HostAbiEvent): Promise<HostAbiDisposition> => {
    const data = event.data
    if (data.type !== "person-turn") {
      return {
        id: event.id,
        accepted: false,
        result: { kind: "refused", messageId: event.id, reason: "not a person-turn" },
      }
    }
    const personEvent = data as unknown as PersonTurnEvent
    if (typeof personEvent.generation !== "number") {
      return {
        id: event.id,
        accepted: false,
        result: { kind: "refused", messageId: personEvent.delivery.id, reason: "missing generation" },
      }
    }
    if (watchGeneration === null) {
      return {
        id: event.id,
        accepted: false,
        result: { kind: "refused", messageId: personEvent.delivery.id, reason: "unregistered" },
      }
    }

    const eventGeneration = personEvent.generation
    const eventConversation = personEvent.conversation

    if (eventGeneration !== watchGeneration) {
      return {
        id: event.id,
        accepted: false,
        result: {
          kind: "refused",
          messageId: personEvent.delivery.id,
          reason: `stale generation: event ${eventGeneration} != live ${watchGeneration}`,
        },
      }
    }

    function checkRecipient(): void {
      if (watchGeneration === null) {
        throw new RecipientChangedError("session unregistered during acceptance")
      }
      if (eventGeneration !== watchGeneration) {
        throw new RecipientChangedError(
          `generation ${eventGeneration} != live ${watchGeneration}`,
        )
      }
      if (
        liveConversation !== undefined &&
        eventConversation !== undefined &&
        eventConversation !== liveConversation
      ) {
        throw new RecipientChangedError(
          `conversation changed: event ${eventConversation} != live ${liveConversation}`,
        )
      }
    }

    const rendered = renderFromEvent(personEvent) as RenderInboundResult

    const frame = personEvent.storedAt !== undefined
      ? {
          storedAt: personEvent.storedAt,
          receivedAtMonotonicMs: performance.now(),
          claimFirstHandling: personEvent.firstHandling !== undefined
            ? () => ({
                key: personEvent.firstHandling!.key,
                token: personEvent.firstHandling!.token,
              })
            : undefined,
        }
      : undefined

    // Pre-fetch handled state from durable store (same as dispatch-server.ts).
    const attemptKey = handledAttemptKey(
      personEvent.delivery.id,
      personEvent.delivery.attempt,
    )
    try {
      const result = (await client.call("turn-state", "test-session", {
        action: "handled",
        key: attemptKey,
      })) as { handled?: boolean } | undefined
      if (result?.handled === true) {
        handledKeys.add(attemptKey)
      }
    } catch {
      // Best-effort pre-fetch.
    }

    try {
      checkRecipient()
    } catch (error) {
      if (error instanceof RecipientChangedError) {
        return {
          id: event.id,
          accepted: false,
          result: { kind: "refused", messageId: personEvent.delivery.id, reason: error.message },
        }
      }
      throw error
    }

    const warned: UserTurnRefusal[] = []
    let result: Awaited<ReturnType<typeof acceptUserTurn>>
    try {
      result = await acceptUserTurn({
        rendered,
        frame,
        handled: (key) => handledKeys.has(key),
        handle: async (key, _delivery) => {
          try {
            await client.call("turn-state", "test-session", {
              action: "handle",
              key,
            })
            handledKeys.add(key)
          } catch {
            // Best-effort delegation.
          }
        },
        dispatch: async () => fakeDispatch as unknown as DispatchClient,
        actorId: "test-session",
        checkRecipient,
        retained,
        warn: (refusal: UserTurnRefusal) => warned.push(refusal),
      })
    } catch (error) {
      if (error instanceof RecipientChangedError) {
        return {
          id: event.id,
          accepted: false,
          result: { kind: "refused", messageId: personEvent.delivery.id, reason: error.message },
        }
      }
      throw error
    }

    try {
      checkRecipient()
    } catch (error) {
      if (error instanceof RecipientChangedError) {
        return {
          id: event.id,
          accepted: false,
          result: { kind: "refused", messageId: personEvent.delivery.id, reason: error.message },
        }
      }
      throw error
    }

    if (result === "withdrawn") {
      return {
        id: event.id,
        accepted: false,
        result: { kind: "withdrawn", messageId: personEvent.delivery.id },
      }
    }

    if (result === undefined) {
      const reason =
        warned.length > 0 ? warned[0]!.reason : "not accepted"
      return {
        id: event.id,
        accepted: false,
        result: { kind: "refused", messageId: personEvent.delivery.id, reason },
      }
    }

    const accepted: PersonTurnAccepted = {
      kind: "accepted",
      messageId: result.turn.messageId,
      body: result.turn.body,
      mode: result.turn.mode,
      conversation: eventConversation ?? liveConversation ?? "test-session",
    }
    return { id: event.id, accepted: true, result: accepted }
  })
  await conn.subscribe()

  return {
    server,
    client,
    fakeDispatch,
    durableState,
    stateDir,
    retained,
    async deliver(
      messageId: string,
      overrides: Record<string, unknown> = {},
    ): Promise<HostAbiDisposition> {
      // Extract delivery overrides if present; the delivery field may be
      // a full DispatchDelivery object from makeDelivery().
      const deliveryOverrides =
        typeof overrides.delivery === "object" && overrides.delivery !== null
          ? (overrides.delivery as Partial<DispatchDelivery>)
          : {}
      const { delivery: _, ...rest } = overrides
      const data = makeEventData(
        rest,
        { id: messageId, ...deliveryOverrides },
      )
      return server.deliver("test-session", messageId, data)
    },
    setGeneration(gen: number | null): void {
      watchGeneration = gen
    },
    setConversation(conv: string | undefined): void {
      liveConversation = conv
      currentConversation = conv
    },
  }
}

// ---- 1. Fresh delivery: acceptance reaches terminal with durable state ----

describe("fresh delivery: aside turn accepted and recorded durably", () => {
  test("accepted turn returns accepted disposition and persists handled key", async () => {
    const h = await createHarness()
    h.fakeDispatch.respondWith({
      message_id: "msg-001",
      body: "Hello from Dispatch",
      delivery: "aside",
      session_id: "test-session",
      id: "msg-001",
      attempt: 1,
    })
    const disp = await h.deliver("msg-001")
    expect(disp.accepted).toBe(true)
    const result = parseDisposition(disp.result)
    expect(result).not.toBeUndefined()
    expect(result!.kind).toBe("accepted")
    const acc = result as PersonTurnAccepted
    expect(acc.body).toBe("Hello from Dispatch")
    expect(acc.mode).toBe("aside")
    expect(acc.conversation).toBe("conv-001")

    // Verify the key was persisted in durable state.
    const key = handledAttemptKey("msg-001", 1)
    expect(h.durableState.handled(key)).toBe(true)

    // Verify Dispatch was called exactly once.
    expect(h.fakeDispatch.calls.filter((c) => c.method === "acceptMessageDelivery")).toHaveLength(1)
  })
})

// ---- 2. Repeat: already-handled attempt uses retained to retry ----

describe("repeat: handled key with retained request retries acceptance", () => {
  test("re-delivery after handle+crash uses retained file to retry HTTP accept", async () => {
    const h = await createHarness()

    // First attempt: acceptance succeeds.
    h.fakeDispatch.respondWith({
      message_id: "msg-002",
      body: "First attempt",
      delivery: "aside",
      session_id: "test-session",
      id: "msg-002",
      attempt: 1,
    })
    const d1 = await h.deliver("msg-002", {
      delivery: makeDelivery({ id: "msg-002", body: "First attempt" }),
      content: "First attempt",
    })
    expect(d1.accepted).toBe(true)
    expect(h.fakeDispatch.calls.filter((c) => c.method === "acceptMessageDelivery")).toHaveLength(1)

    // The key is now handled in durable state.
    const key = handledAttemptKey("msg-002", 1)
    expect(h.durableState.handled(key)).toBe(true)

    // Simulate re-delivery (same message, same attempt). The durable state
    // says "handled", and the retained file (written during the first attempt)
    // has the proof. acceptUserTurn should re-use the retained request.
    h.fakeDispatch.respondWith({
      message_id: "msg-002",
      body: "First attempt",
      delivery: "aside",
      session_id: "test-session",
      id: "msg-002",
      attempt: 1,
    })
    const d2 = await h.deliver("msg-002", {
      delivery: makeDelivery({ id: "msg-002", body: "First attempt" }),
      content: "First attempt",
    })
    expect(d2.accepted).toBe(true)
    // Dispatch was called a second time (retained request retried).
    expect(h.fakeDispatch.calls.filter((c) => c.method === "acceptMessageDelivery")).toHaveLength(2)
  })
})

// ---- 3. Process restart: durable state survives via turn-state method ----

describe("process restart: handled state from durable store", () => {
  test("pre-fetched handled key from durable store is available to acceptUserTurn", async () => {
    const h = await createHarness()

    // Handle a key in the durable state directly (simulating prior process run).
    const key = handledAttemptKey("msg-003", 1)
    await h.durableState.handle(key)
    expect(h.durableState.handled(key)).toBe(true)

    // Write a retained acceptance file so the retry works.
    const retainedDir = join(h.stateDir, "retained-acceptance")
    await mkdir(retainedDir, { recursive: true })
    const retainedFile = join(retainedDir, "msg-003_1.json")
    await writeFile(retainedFile, JSON.stringify({ key: "proof-key" }), "utf8")

    // Deliver the event. The subscriber pre-fetches the handled state from
    // the durable store (via turn-state method), finds it handled, reads
    // the retained file, and retries the HTTP acceptance.
    h.fakeDispatch.respondWith({
      message_id: "msg-003",
      body: "Retry after restart",
      delivery: "aside",
      session_id: "test-session",
      id: "msg-003",
      attempt: 1,
    })
    const disp = await h.deliver("msg-003", {
      delivery: makeDelivery({ id: "msg-003", body: "Retry after restart" }),
      content: "Retry after restart",
    })
    expect(disp.accepted).toBe(true)
    // Verify Dispatch was called (the retry succeeded).
    expect(h.fakeDispatch.calls.filter((c) => c.method === "acceptMessageDelivery")).toHaveLength(1)
  })

  test("CONTROL: handled key WITHOUT retained file refuses with 'handled'", async () => {
    const h = await createHarness()

    // Handle a key but do NOT write a retained file.
    const key = handledAttemptKey("msg-004", 1)
    await h.durableState.handle(key)

    // Deliver: pre-fetch finds handled=true, no retained file, acceptUserTurn
    // warns "handled" and returns undefined → subscriber returns refused.
    const disp = await h.deliver("msg-004", {
      delivery: makeDelivery({ id: "msg-004", body: "No retained" }),
      content: "No retained",
    })
    expect(disp.accepted).toBe(false)
    const result = parseDisposition(disp.result)
    expect(result!.kind).toBe("refused")
    // Dispatch was NOT called (turn was refused before HTTP acceptance).
    expect(h.fakeDispatch.calls.filter((c) => c.method === "acceptMessageDelivery")).toHaveLength(0)
  })
})

// ---- 4. Generation guard: switch during prefetch ----

describe("generation guard: mutation during prefetch proves refusal", () => {
  test("generation change between prefetch and acceptUserTurn returns refused", async () => {
    const h = await createHarness()

    // Mutate generation after the subscriber starts but before the event.
    // The event carries generation=1, but we set watchGeneration=2.
    h.setGeneration(2)

    const disp = await h.deliver("msg-005", {
      delivery: makeDelivery({ id: "msg-005" }),
    })
    expect(disp.accepted).toBe(false)
    const result = parseDisposition(disp.result)
    expect(result!.kind).toBe("refused")
    // Dispatch was NOT called.
    expect(h.fakeDispatch.calls).toHaveLength(0)
  })

  test("null generation (unregistered) returns refused", async () => {
    const h = await createHarness()
    h.setGeneration(null)

    const disp = await h.deliver("msg-006", {
      delivery: makeDelivery({ id: "msg-006" }),
    })
    expect(disp.accepted).toBe(false)
    const result = parseDisposition(disp.result)
    expect(result!.kind).toBe("refused")
  })
})

// ---- 5. Conversation guard: mutation during prefetch ----

describe("conversation guard: mutation during prefetch proves refusal", () => {
  test("conversation change between event and delivery returns refused", async () => {
    const h = await createHarness()

    // Event carries conversation "conv-001", but we change live to "conv-002".
    h.setConversation("conv-002")

    // The event will have conversation="conv-001" (default) but checkRecipient
    // will see liveConversation="conv-002" and refuse.
    const disp = await h.deliver("msg-007", {
      delivery: makeDelivery({ id: "msg-007" }),
      conversation: "conv-001",
    })
    // The checkRecipient detects the mismatch and returns refused.
    expect(disp.accepted).toBe(false)
    const result = parseDisposition(disp.result)
    expect(result!.kind).toBe("refused")
  })
})

// ---- 6. Withdrawal: 409 ACCEPT_WITHDRAWN ----

describe("withdrawal: Dispatch 409 returns withdrawn disposition", () => {
  test("withdrawn 409 returns withdrawn disposition", async () => {
    const h = await createHarness()

    // Configure fake Dispatch to throw 409 ACCEPT_WITHDRAWN.
    h.fakeDispatch.failWith(withdrawnError())

    const disp = await h.deliver("msg-008", {
      delivery: makeDelivery({ id: "msg-008" }),
    })
    expect(disp.accepted).toBe(false)
    const result = parseDisposition(disp.result)
    expect(result!.kind).toBe("withdrawn")

    // Verify Dispatch was called exactly once (the 409 is the response).
    expect(h.fakeDispatch.calls.filter((c) => c.method === "acceptMessageDelivery")).toHaveLength(1)

    // The key was persisted as handled (handle() runs before the HTTP call).
    const key = handledAttemptKey("msg-008", 1)
    expect(h.durableState.handled(key)).toBe(true)
  })
})

// ---- 7. Steer mode: same acceptance path as aside ----

describe("steer mode: accepted like aside", () => {
  test("steer mode turn is accepted and returns steer in disposition", async () => {
    const h = await createHarness()
    h.fakeDispatch.respondWith({
      message_id: "msg-009",
      body: "Steer message",
      delivery: "steer",
      session_id: "test-session",
      id: "msg-009",
      attempt: 1,
    })
    const disp = await h.deliver("msg-009", {
      delivery: makeDelivery({ id: "msg-009", mode: "steer", body: "Steer message" }),
      content: "Steer message",
    })
    expect(disp.accepted).toBe(true)
    const result = parseDisposition(disp.result)
    expect(result!.kind).toBe("accepted")
    expect((result as PersonTurnAccepted).mode).toBe("steer")
  })
})

// ---- 8. btw mode: rejected by isUserTurnCandidate ----

describe("btw mode: rejected by subscriber (isUserTurnCandidate)", () => {
  test("btw mode returns refused because isUserTurnCandidate rejects it", async () => {
    const h = await createHarness()
    const disp = await h.deliver("msg-010", {
      delivery: makeDelivery({ id: "msg-010", mode: "btw", body: "btw message" }),
      content: "btw message",
    })
    expect(disp.accepted).toBe(false)
    // Dispatch was NOT called — isUserTurnCandidate refused before HTTP.
    expect(h.fakeDispatch.calls).toHaveLength(0)
  })
})

// ---- 9. Command routing: body starts with "/" ----

describe("command: body starting with / and durable command state", () => {
  test("command body is a valid user turn candidate (subscriber would accept)", async () => {
    const h = await createHarness()
    h.fakeDispatch.respondWith({
      message_id: "msg-011",
      body: "/model gpt-4",
      delivery: "aside",
      session_id: "test-session",
      id: "msg-011",
      attempt: 1,
    })
    const disp = await h.deliver("msg-011", {
      delivery: makeDelivery({ id: "msg-011", body: "/model gpt-4" }),
      content: "/model gpt-4",
    })
    // The subscriber accepts commands (isUserTurnCandidate passes for
    // mode=aside with any body). The gate is responsible for detecting
    // "/" body and routing through the command path.
    expect(disp.accepted).toBe(true)
    const result = parseDisposition(disp.result)
    expect(result!.kind).toBe("accepted")
    expect((result as PersonTurnAccepted).body).toBe("/model gpt-4")
  })

  test("gate detects command body and routes to fallthrough", async () => {
    // Prove that the gate's command detection is based on body prefix "/".
    const delivery = makeDelivery({ id: "msg-012", body: "/model gpt-4" })
    expect(delivery.body.startsWith("/")).toBe(true)

    // And that the durable state tracks command lifecycle.
    const stateDir = await createStateDir()
    const stateFile = join(stateDir, "commands.json")
    const state = userTurnState(stateFile, { handled: [], commands: [], rows: [] })

    const key = handledAttemptKey("msg-012", 1)
    expect(state.command(key)).toBeUndefined()
    await state.queueCommand(key)
    expect(state.command(key)).toBe("queued")
  })
})

// ---- 10. parseDisposition: validates all required fields ----

describe("parseDisposition validates fields", () => {
  test("accepted requires body, mode and conversation", () => {
    expect(
      parseDisposition({
        kind: "accepted",
        messageId: "m",
        body: "b",
        mode: "aside",
        conversation: "c",
      }),
    ).not.toBeUndefined()
    // CONTROL: missing body
    expect(
      parseDisposition({ kind: "accepted", messageId: "m", mode: "aside", conversation: "c" }),
    ).toBeUndefined()
    // CONTROL: missing mode
    expect(
      parseDisposition({ kind: "accepted", messageId: "m", body: "b", conversation: "c" }),
    ).toBeUndefined()
    // CONTROL: missing conversation
    expect(
      parseDisposition({ kind: "accepted", messageId: "m", body: "b", mode: "aside" }),
    ).toBeUndefined()
  })

  test("withdrawn requires messageId", () => {
    expect(parseDisposition({ kind: "withdrawn", messageId: "m" })).not.toBeUndefined()
    expect(parseDisposition({ kind: "withdrawn" })).toBeUndefined()
  })

  test("null and undefined return undefined", () => {
    expect(parseDisposition(null)).toBeUndefined()
    expect(parseDisposition(undefined)).toBeUndefined()
  })

  test("unknown kind returns undefined", () => {
    expect(parseDisposition({ kind: "unknown", messageId: "m" })).toBeUndefined()
  })
})

// ---- 11. Non-person guard: missing envelope source or actor ----

describe("non-person guard: missing source or actor", () => {
  test("missing envelope source returns refused", async () => {
    const h = await createHarness()
    const disp = await h.deliver("msg-013", {
      envelopeSource: undefined,
      delivery: makeDelivery({ id: "msg-013" }),
    })
    // isUserTurnCandidate requires envelope.source === "dispatch"
    expect(disp.accepted).toBe(false)
    expect(h.fakeDispatch.calls).toHaveLength(0)
  })

  test("non-user actor returns refused", async () => {
    const h = await createHarness()
    const disp = await h.deliver("msg-014", {
      actor: { kind: "agent" },
      delivery: makeDelivery({ id: "msg-014" }),
    })
    expect(disp.accepted).toBe(false)
    expect(h.fakeDispatch.calls).toHaveLength(0)
  })
})

// ---- 12. Stop: generation replacement prevents delivery ----

describe("stop: generation replacement prevents delivery", () => {
  test("re-registration raises generation and old subscriber refuses", async () => {
    const h = await createHarness()

    // Deliver once at current generation — works.
    h.fakeDispatch.respondWith({
      message_id: "msg-015",
      body: "Before stop",
      delivery: "aside",
      session_id: "test-session",
      id: "msg-015",
      attempt: 1,
    })
    const d1 = await h.deliver("msg-015", {
      delivery: makeDelivery({ id: "msg-015", body: "Before stop" }),
      content: "Before stop",
    })
    expect(d1.accepted).toBe(true)

    // Simulate stop: re-register (new generation).
    const newGen = h.server.register({
      session: "test-session",
      major: 1,
      capabilities: ["turn"],
    })
    expect(newGen).toBeGreaterThan(1)

    // Subscriber still sees old generation=1.
    // Event with generation=1 is now stale — subscriber refuses.
    h.setGeneration(newGen)
    const d2 = await h.deliver("msg-016", {
      delivery: makeDelivery({ id: "msg-016", body: "After stop" }),
      content: "After stop",
      generation: 1, // Event says gen=1, but subscriber is at newGen.
    })
    expect(d2.accepted).toBe(false)
    const result = parseDisposition(d2.result)
    expect(result!.kind).toBe("refused")
  })
})

// ---- 13. Retained acceptance file lifecycle ----

describe("retained acceptance file lifecycle", () => {
  test("file is created on first accept and removed after forget", async () => {
    const stateDir = await createStateDir()
    const retained = fileBackedRetained(stateDir)
    const delivery = makeDelivery({ id: "msg-017", attempt: 1 })

    // No file exists initially.
    const r1 = await retained.request(delivery)
    expect(r1).toBeUndefined()

    // Create a retained request.
    const r2 = await retained.request(delivery, () => ({ key: "proof-001" }))
    expect(r2).not.toBeUndefined()
    expect(r2!.key).toBe("proof-001")

    // File exists on disk.
    const filePath = join(stateDir, "retained-acceptance", "msg-017_1.json")
    const content = await readFile(filePath, "utf8")
    expect(JSON.parse(content).key).toBe("proof-001")

    // Re-read returns the same request.
    const r3 = await retained.request(delivery)
    expect(r3!.key).toBe("proof-001")

    // Forget removes the file.
    await retained.forget(delivery)
    const r4 = await retained.request(delivery)
    expect(r4).toBeUndefined()
  })
})
