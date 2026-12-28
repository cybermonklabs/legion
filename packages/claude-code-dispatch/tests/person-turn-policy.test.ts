/**
 * Person-turn policy integration tests.
 *
 * Tests exercise the PRODUCTION subscriber code — the same
 * createSubscriberHandler factory used by dispatch-server.ts — with:
 *   - Real host-abi server and client (Unix socket IPC)
 *   - Real disk-backed UserTurnState (production serialization, restored on restart)
 *   - Fake Dispatch HTTP client (returns controlled responses)
 *   - Real acceptUserTurn policy (from pi-shared/accept-user-turn)
 *   - Production fileBackedRetained (from dispatch-subscriber)
 *   - Production bypassesSubscriber for gate routing
 *
 * No replicated subscriber handler. No live providers.
 */
import { afterEach, describe, expect, test } from "bun:test"
import { mkdtemp, rm, readFile, writeFile, mkdir } from "node:fs/promises"
import { tmpdir } from "node:os"
import { join } from "node:path"
import {
  startHostAbiServer,
  HostAbiClient,
} from "@legion/host-abi"
import type {
  HostAbiServer,
  HostAbiDisposition,
} from "@legion/host-abi"
import { handledAttemptKey } from "@legion/pi-shared/dispatch-user-turn"
import type { DispatchDelivery } from "@legion/envoy-client/delivery"
import { DispatchClient, DispatchServiceError } from "@legion/envoy-client/dispatch-http"
import {
  parseDisposition,
  bypassesSubscriber,
  type PersonTurnAccepted,
} from "@legion/pi-shared/person-turn-event"
// Test-only relative import of the production disk-backed state.
// Not a production cross-package dependency — the test reads the
// source directly so it can prove restart from the same state file.
import {
  userTurnState,
  readUserTurnState,
  type UserTurnState,
  type UserTurnStateFile,
} from "../../claude-envoy/src/user-turn-state"
import {
  createSubscriberHandler,
  fileBackedRetained,
  type SubscriberState,
} from "../src/dispatch-subscriber"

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
  accepted_at: string
  accepted_as: "user_turn"
}

class FakeDispatchClient {
  readonly calls: Array<{ method: string; args: unknown[] }> = []
  private nextResponse: FakeDispatchResponse | Error | undefined
  /** If set, called during acceptMessageDelivery BEFORE returning.
   *  Allows mutating generation/conversation while the subscriber is blocked. */
  onAccept: (() => void) | undefined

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
    // Fire the mutation hook before returning the response.
    // This simulates a concurrent lifecycle event during the HTTP call.
    if (this.onAccept !== undefined) {
      this.onAccept()
      this.onAccept = undefined
    }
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

function withdrawnError(): DispatchServiceError {
  return new DispatchServiceError("ACCEPT_WITHDRAWN", 409, "ACCEPT_WITHDRAWN")
}

function fakeResponse(
  messageId: string,
  body: string,
  delivery: "aside" | "steer" = "aside",
  attempt = 1,
): FakeDispatchResponse {
  return {
    message_id: messageId,
    body,
    delivery,
    session_id: "test-session",
    id: messageId,
    attempt,
    accepted_at: "2026-12-28T00:00:01Z",
    accepted_as: "user_turn",
  }
}

// ---- Subscriber harness ----
//
// Uses the production createSubscriberHandler factory from
// dispatch-subscriber.ts with injected dependencies: a real host-abi
// socket, real disk-backed UserTurnState, and a fake Dispatch client.

interface SubscriberHarness {
  readonly server: HostAbiServer
  readonly client: HostAbiClient
  readonly fakeDispatch: FakeDispatchClient
  readonly durableState: UserTurnState
  readonly stateDir: string
  readonly stateFile: string
  readonly state: SubscriberState
  deliver(
    messageId: string,
    overrides?: Record<string, unknown>,
  ): Promise<HostAbiDisposition>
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

interface HarnessOptions {
  /** If true, disables retained (passes undefined for retained dep). */
  disableRetained?: boolean
  /** Provide an existing stateDir to reuse (for restart tests). */
  stateDir?: string
  /** Provide an existing stateFile to reuse (for restart tests). */
  stateFile?: string
}

async function createHarness(opts: HarnessOptions = {}): Promise<SubscriberHarness> {
  const stateDir = opts.stateDir ?? await createStateDir()
  const stateFile = opts.stateFile ?? join(stateDir, "turns.json")

  // Create disk-backed durable state from the real production serialization.
  const restored = await readUserTurnState(stateFile).catch(
    (): UserTurnStateFile => ({ handled: [], commands: [], rows: [] }),
  )
  const durableState = userTurnState(stateFile, restored)

  // Start real host-abi server.
  const server = await startHostAbiServer({ hostPid: process.pid })
  cleanups.push(() => server.stop())

  // Wire the turn-state method (same as envoy-channel-server.ts).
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
  server.onMethod("conversation", async () => ({
    state: "open",
    conversation: "conv-001",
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

  // Production retained acceptance (or disabled for control test).
  const retained = opts.disableRetained
    ? undefined
    : fileBackedRetained(stateDir)

  // Production subscriber state.
  const subscriberState: SubscriberState = {
    generation: gen,
    conversation: "conv-001",
    acceptedCount: 0,
    lastAccepted: undefined,
    lastRefused: undefined,
  }

  // Production subscriber handler via factory.
  const handlePersonTurn = createSubscriberHandler({
    session: "test-session",
    hostAbi: client,
    dispatch: async () => fakeDispatch as unknown as DispatchClient,
    retained,
    state: subscriberState,
  })

  // Connect and subscribe using the production handler.
  const conn = await client.connect("test-session")
  cleanups.push(async () => conn.close())
  conn.onEvent(handlePersonTurn)
  await conn.subscribe()

  return {
    server,
    client,
    fakeDispatch,
    durableState,
    stateDir,
    stateFile,
    state: subscriberState,
    async deliver(
      messageId: string,
      overrides: Record<string, unknown> = {},
    ): Promise<HostAbiDisposition> {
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
  }
}

// ---- 1. Fresh delivery: acceptance reaches terminal with durable state ----

describe("fresh delivery: aside turn accepted and recorded durably", () => {
  test("accepted turn returns accepted disposition and persists handled key on disk", async () => {
    const h = await createHarness()
    h.fakeDispatch.respondWith(fakeResponse("msg-001", "Hello from Dispatch"))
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

    // Verify the state file was written to disk.
    const diskContent = await readFile(h.stateFile, "utf8")
    const parsed = JSON.parse(diskContent) as UserTurnStateFile
    expect(parsed.handled).toContain(key)

    // Verify Dispatch was called exactly once.
    expect(h.fakeDispatch.calls.filter((c) => c.method === "acceptMessageDelivery")).toHaveLength(1)

    // Verify subscriber state was updated.
    expect(h.state.acceptedCount).toBe(1)
    expect(h.state.lastAccepted?.messageId).toBe("msg-001")
  })
})

// ---- 2. Process restart: destroy handler, recreate from same disk path ----

describe("process restart: disk-backed state survives handler destruction", () => {
  test("destroy old handler/client, recreate from same state file, retry with retained", async () => {
    const stateDir = await createStateDir()
    const stateFile = join(stateDir, "turns.json")

    // Phase 1: First handler accepts a delivery.
    const h1 = await createHarness({ stateDir, stateFile })
    h1.fakeDispatch.respondWith(fakeResponse("msg-R01", "First run"))
    const d1 = await h1.deliver("msg-R01", {
      delivery: makeDelivery({ id: "msg-R01", body: "First run" }),
      content: "First run",
    })
    expect(d1.accepted).toBe(true)

    // Key persisted on disk.
    const key = handledAttemptKey("msg-R01", 1)
    expect(h1.durableState.handled(key)).toBe(true)
    const diskContent1 = await readFile(stateFile, "utf8")
    expect(JSON.parse(diskContent1).handled).toContain(key)

    // Retained file exists on disk.
    const retainedPath = join(stateDir, "retained-acceptance", "msg-R01_1.json")
    const retainedContent = await readFile(retainedPath, "utf8")
    expect(JSON.parse(retainedContent).key).toBeTruthy()

    // Phase 2: Destroy old server. Simulate process crash.
    // Server.stop() closes all connections and invalidates the subscriber.
    await h1.server.stop()

    // Phase 3: Recreate from same state file — proves restart.
    const h2 = await createHarness({ stateDir, stateFile })

    // The new handler reads the same durable state file on disk.
    expect(h2.durableState.handled(key)).toBe(true)

    // Re-deliver the same message. The subscriber pre-fetches handled=true
    // from the durable store, finds the retained file, and retries.
    h2.fakeDispatch.respondWith(fakeResponse("msg-R01", "First run"))
    const d2 = await h2.deliver("msg-R01", {
      delivery: makeDelivery({ id: "msg-R01", body: "First run" }),
      content: "First run",
    })
    expect(d2.accepted).toBe(true)
    expect(h2.fakeDispatch.calls.filter((c) => c.method === "acceptMessageDelivery")).toHaveLength(1)
  })

  test("CONTROL: restart WITHOUT retained file — handled but no proof, turn lost", async () => {
    const stateDir = await createStateDir()
    const stateFile = join(stateDir, "turns.json")

    // Phase 1: Handle a key via the durable state directly.
    const restored1 = await readUserTurnState(stateFile).catch(
      (): UserTurnStateFile => ({ handled: [], commands: [], rows: [] }),
    )
    const state1 = userTurnState(stateFile, restored1)
    const key = handledAttemptKey("msg-R02", 1)
    await state1.handle(key)

    // State file on disk has the key.
    const diskContent = await readFile(stateFile, "utf8")
    expect(JSON.parse(diskContent).handled).toContain(key)

    // No retained file written — simulates crash before retained.request().

    // Phase 2: Create handler from same state file.
    const h2 = await createHarness({ stateDir, stateFile })

    // Durable state has the key.
    expect(h2.durableState.handled(key)).toBe(true)

    // Deliver: pre-fetch finds handled=true, no retained file →
    // acceptUserTurn warns "handled", returns undefined → refused.
    const disp = await h2.deliver("msg-R02", {
      delivery: makeDelivery({ id: "msg-R02", body: "No retained" }),
      content: "No retained",
    })
    expect(disp.accepted).toBe(false)
    const result = parseDisposition(disp.result)
    expect(result!.kind).toBe("refused")
    expect(h2.fakeDispatch.calls).toHaveLength(0)
  })

  test("CONTROL: restart WITHOUT persistence (disableRetained) — replay fails", async () => {
    const stateDir = await createStateDir()
    const stateFile = join(stateDir, "turns.json")

    // Phase 1: First handler (with retained disabled) accepts.
    const h1 = await createHarness({ stateDir, stateFile, disableRetained: true })
    h1.fakeDispatch.respondWith(fakeResponse("msg-R03", "First run"))
    const d1 = await h1.deliver("msg-R03", {
      delivery: makeDelivery({ id: "msg-R03", body: "First run" }),
      content: "First run",
    })
    expect(d1.accepted).toBe(true)

    const key = handledAttemptKey("msg-R03", 1)
    expect(h1.durableState.handled(key)).toBe(true)

    // Destroy and recreate.
    await h1.server.stop()

    const h2 = await createHarness({ stateDir, stateFile, disableRetained: true })
    expect(h2.durableState.handled(key)).toBe(true)

    // Re-deliver: handled=true, no retained → turn lost.
    h2.fakeDispatch.respondWith(fakeResponse("msg-R03", "First run"))
    const d2 = await h2.deliver("msg-R03", {
      delivery: makeDelivery({ id: "msg-R03", body: "First run" }),
      content: "First run",
    })
    expect(d2.accepted).toBe(false)
    const result = parseDisposition(d2.result)
    expect(result!.kind).toBe("refused")
  })
})

// ---- 3. Repeat: same-process re-delivery uses retained to retry ----

describe("repeat: handled key with retained request retries acceptance", () => {
  test("re-delivery after handle+crash uses retained file to retry HTTP accept", async () => {
    const h = await createHarness()

    h.fakeDispatch.respondWith(fakeResponse("msg-002", "First attempt"))
    const d1 = await h.deliver("msg-002", {
      delivery: makeDelivery({ id: "msg-002", body: "First attempt" }),
      content: "First attempt",
    })
    expect(d1.accepted).toBe(true)
    expect(h.fakeDispatch.calls.filter((c) => c.method === "acceptMessageDelivery")).toHaveLength(1)

    const key = handledAttemptKey("msg-002", 1)
    expect(h.durableState.handled(key)).toBe(true)

    // Re-delivery: handled=true, retained file exists → retry.
    h.fakeDispatch.respondWith(fakeResponse("msg-002", "First attempt"))
    const d2 = await h.deliver("msg-002", {
      delivery: makeDelivery({ id: "msg-002", body: "First attempt" }),
      content: "First attempt",
    })
    expect(d2.accepted).toBe(true)
    expect(h.fakeDispatch.calls.filter((c) => c.method === "acceptMessageDelivery")).toHaveLength(2)
  })
})

// ---- 4. Generation guard: mutation during blocked I/O ----

describe("generation guard: mutation during blocked I/O", () => {
  test("generation change BEFORE event returns refused", async () => {
    const h = await createHarness()
    h.state.generation = 2

    const disp = await h.deliver("msg-005", {
      delivery: makeDelivery({ id: "msg-005" }),
    })
    expect(disp.accepted).toBe(false)
    const result = parseDisposition(disp.result)
    expect(result!.kind).toBe("refused")
    expect(h.fakeDispatch.calls).toHaveLength(0)
  })

  test("null generation (unregistered) returns refused", async () => {
    const h = await createHarness()
    h.state.generation = null

    const disp = await h.deliver("msg-006", {
      delivery: makeDelivery({ id: "msg-006" }),
    })
    expect(disp.accepted).toBe(false)
    const result = parseDisposition(disp.result)
    expect(result!.kind).toBe("refused")
  })

  test("generation mutation DURING Dispatch HTTP call → post-await refused", async () => {
    const h = await createHarness()

    // Configure the fake Dispatch to mutate the subscriber's generation
    // during the acceptMessageDelivery call. This simulates a lifecycle
    // event arriving while the HTTP call is in flight.
    h.fakeDispatch.respondWith(fakeResponse("msg-GEN", "During I/O"))
    h.fakeDispatch.onAccept = () => {
      h.state.generation = 999
    }

    const disp = await h.deliver("msg-GEN", {
      delivery: makeDelivery({ id: "msg-GEN", body: "During I/O" }),
      content: "During I/O",
    })
    // The post-await checkRecipient detects generation mismatch and refuses.
    expect(disp.accepted).toBe(false)
    const result = parseDisposition(disp.result)
    expect(result!.kind).toBe("refused")
    // Dispatch WAS called — the mutation happened DURING the call.
    expect(h.fakeDispatch.calls.filter((c) => c.method === "acceptMessageDelivery")).toHaveLength(1)
  })
})

// ---- 5. Conversation guard: mutation during blocked I/O ----

describe("conversation guard: mutation during blocked I/O", () => {
  test("conversation change BEFORE event returns refused", async () => {
    const h = await createHarness()
    h.state.conversation = "conv-002"

    const disp = await h.deliver("msg-007", {
      delivery: makeDelivery({ id: "msg-007" }),
      conversation: "conv-001",
    })
    expect(disp.accepted).toBe(false)
    const result = parseDisposition(disp.result)
    expect(result!.kind).toBe("refused")
  })

  test("conversation mutation DURING Dispatch HTTP call → post-await refused", async () => {
    const h = await createHarness()

    h.fakeDispatch.respondWith(fakeResponse("msg-CONV", "During I/O"))
    h.fakeDispatch.onAccept = () => {
      h.state.conversation = "conv-switched"
    }

    const disp = await h.deliver("msg-CONV", {
      delivery: makeDelivery({ id: "msg-CONV", body: "During I/O" }),
      content: "During I/O",
      conversation: "conv-001",
    })
    expect(disp.accepted).toBe(false)
    const result = parseDisposition(disp.result)
    expect(result!.kind).toBe("refused")
    // Dispatch WAS called — mutation happened during the call.
    expect(h.fakeDispatch.calls.filter((c) => c.method === "acceptMessageDelivery")).toHaveLength(1)
  })
})

// ---- 6. Withdrawal: 409 ACCEPT_WITHDRAWN ----

describe("withdrawal: Dispatch 409 returns withdrawn disposition", () => {
  test("withdrawn 409 returns withdrawn disposition", async () => {
    const h = await createHarness()

    h.fakeDispatch.failWith(withdrawnError())

    const disp = await h.deliver("msg-008", {
      delivery: makeDelivery({ id: "msg-008" }),
    })
    expect(disp.accepted).toBe(false)
    const result = parseDisposition(disp.result)
    expect(result!.kind).toBe("withdrawn")

    expect(h.fakeDispatch.calls.filter((c) => c.method === "acceptMessageDelivery")).toHaveLength(1)

    const key = handledAttemptKey("msg-008", 1)
    expect(h.durableState.handled(key)).toBe(true)
  })
})

// ---- 7. Steer mode: same acceptance path as aside ----

describe("steer mode: accepted like aside", () => {
  test("steer mode turn is accepted and returns steer in disposition", async () => {
    const h = await createHarness()
    h.fakeDispatch.respondWith(fakeResponse("msg-009", "Steer message", "steer"))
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

// ---- 8. Gate routing: bypassesSubscriber for commands and btw ----

describe("gate routing: bypassesSubscriber", () => {
  test("command body (starts with /) bypasses subscriber", () => {
    expect(bypassesSubscriber({ body: "/model gpt-4", mode: "aside" })).toBe(true)
    expect(bypassesSubscriber({ body: "/help", mode: "aside" })).toBe(true)
    expect(bypassesSubscriber({ body: "/", mode: "steer" })).toBe(true)
  })

  test("btw mode bypasses subscriber", () => {
    expect(bypassesSubscriber({ body: "hello", mode: "btw" })).toBe(true)
    expect(bypassesSubscriber({ body: "/cmd", mode: "btw" })).toBe(true)
  })

  test("plain aside goes through subscriber (not bypassed)", () => {
    expect(bypassesSubscriber({ body: "hello", mode: "aside" })).toBe(false)
    expect(bypassesSubscriber({ body: "hello", mode: "steer" })).toBe(false)
  })

  test("command through subscriber is accepted (subscriber does not block commands)", async () => {
    const h = await createHarness()
    h.fakeDispatch.respondWith(fakeResponse("msg-011", "/model gpt-4"))
    const disp = await h.deliver("msg-011", {
      delivery: makeDelivery({ id: "msg-011", body: "/model gpt-4" }),
      content: "/model gpt-4",
    })
    expect(disp.accepted).toBe(true)
    const result = parseDisposition(disp.result)
    expect(result!.kind).toBe("accepted")
    expect((result as PersonTurnAccepted).body).toBe("/model gpt-4")
  })

  test("btw through subscriber is refused (isUserTurnCandidate rejects btw)", async () => {
    const h = await createHarness()
    const disp = await h.deliver("msg-010", {
      delivery: makeDelivery({ id: "msg-010", mode: "btw", body: "btw message" }),
      content: "btw message",
    })
    expect(disp.accepted).toBe(false)
    expect(h.fakeDispatch.calls).toHaveLength(0)
  })
})

// ---- 9. parseDisposition: validates all required fields ----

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
    expect(
      parseDisposition({ kind: "accepted", messageId: "m", mode: "aside", conversation: "c" }),
    ).toBeUndefined()
    expect(
      parseDisposition({ kind: "accepted", messageId: "m", body: "b", conversation: "c" }),
    ).toBeUndefined()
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

// ---- 10. Non-person guard: missing envelope source or actor ----

describe("non-person guard: missing source or actor", () => {
  test("missing envelope source returns refused", async () => {
    const h = await createHarness()
    const disp = await h.deliver("msg-013", {
      envelopeSource: undefined,
      delivery: makeDelivery({ id: "msg-013" }),
    })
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

// ---- 11. Stop: generation replacement prevents delivery ----

describe("stop: generation replacement prevents delivery", () => {
  test("re-registration raises generation and old subscriber refuses", async () => {
    const h = await createHarness()

    h.fakeDispatch.respondWith(fakeResponse("msg-015", "Before stop"))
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

    h.state.generation = newGen

    // Re-subscribe on a fresh connection.
    const conn2 = await h.client.connect("test-session")
    cleanups.push(async () => conn2.close())
    conn2.onEvent(createSubscriberHandler({
      session: "test-session",
      hostAbi: h.client,
      dispatch: async () => h.fakeDispatch as unknown as DispatchClient,
      state: h.state,
    }))
    await conn2.subscribe()

    // Event with generation=1 is now stale.
    const d2 = await h.deliver("msg-016", {
      delivery: makeDelivery({ id: "msg-016", body: "After stop" }),
      content: "After stop",
      generation: 1,
    })
    expect(d2.accepted).toBe(false)
    const result = parseDisposition(d2.result)
    expect(result!.kind).toBe("refused")
  })
})

// ---- 12. Retained acceptance file lifecycle ----

describe("retained acceptance file lifecycle", () => {
  test("file is created on first accept and removed after forget", async () => {
    const stateDir = await createStateDir()
    const retained = fileBackedRetained(stateDir)
    const delivery = makeDelivery({ id: "msg-017", attempt: 1 })

    const r1 = await retained.request(delivery)
    expect(r1).toBeUndefined()

    const r2 = await retained.request(delivery, () => ({ key: "proof-001" }))
    expect(r2).not.toBeUndefined()
    expect(r2!.key).toBe("proof-001")

    const filePath = join(stateDir, "retained-acceptance", "msg-017_1.json")
    const content = await readFile(filePath, "utf8")
    expect(JSON.parse(content).key).toBe("proof-001")

    const r3 = await retained.request(delivery)
    expect(r3!.key).toBe("proof-001")

    await retained.forget(delivery)
    const r4 = await retained.request(delivery)
    expect(r4).toBeUndefined()
  })
})
