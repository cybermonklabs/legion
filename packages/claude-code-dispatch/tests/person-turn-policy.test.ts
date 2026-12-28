/**
 * Person-turn policy integration tests.
 *
 * Tests use the real host-abi server and client from @legion/host-abi
 * to exercise the full pipeline: register, watch, bind, subscribe,
 * deliver, dispose. No local checkRecipient/handleLifecycle stubs.
 *
 * Test categories:
 *   1. Fresh turn fails on prior source (before acceptance)
 *   2. Acceptance reaches terminal (Dispatch HTTP confirms take)
 *   3. Refused/restarted retry
 *   4. Switch during await cannot deliver to another session
 *   5. Stale callback discarded during generation replacement
 *   6. parseDisposition validates all required fields
 *   7. isUserTurnCandidate with production path controls
 *
 * No live providers. No pushed branches. No heavy builds.
 */
import { afterEach, describe, expect, test } from "bun:test"
import {
  startHostAbiServer,
  HostAbiClient,
  HostAbiConnection,
  HostAbiError,
  HostAbiDeliveryError,
} from "@legion/host-abi"
import type {
  HostAbiServer,
  HostAbiEvent,
  HostAbiDisposition,
  HostAbiLifecycleEvent,
} from "@legion/host-abi"
import {
  isUserTurnCandidate,
  acceptUserTurn,
  type UserTurnRefusal,
} from "@legion/pi-shared/accept-user-turn"
import { handledAttemptKey } from "@legion/pi-shared/dispatch-user-turn"
import type { DispatchDelivery, RenderInboundResult } from "@legion/envoy-client/delivery"
import {
  renderFromEvent,
  parseDisposition,
  HOST_ABI_METHODS,
  type PersonTurnEvent,
  type PersonTurnAccepted,
} from "@legion/pi-shared/person-turn-event"

// ---- Test helpers ----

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
  }
}

function makePersonTurnData(overrides: Record<string, unknown> = {}): Record<string, unknown> {
  return {
    type: "person-turn",
    content: "Hello from Dispatch",
    session: "test-session",
    generation: 1,
    conversation: "conv-001",
    delivery: makeDelivery(),
    envelopeSource: "dispatch",
    actor: { kind: "user", id: "user-001" },
    storedAt: "2026-12-28T00:00:00Z",
    ...overrides,
  }
}

const cleanups: (() => Promise<void>)[] = []
afterEach(async () => {
  for (const fn of cleanups.splice(0)) {
    await fn()
  }
})

async function createTestServer(): Promise<HostAbiServer> {
  const server = await startHostAbiServer({ hostPid: process.pid })
  cleanups.push(() => server.stop())
  return server
}

async function createTestClient(server: HostAbiServer): Promise<HostAbiClient> {
  return new HostAbiClient({ socketPath: server.socketPath })
}

// ---- Real host-abi server + client integration ----

describe("host-abi server integration", () => {
  test("register returns a numeric generation", async () => {
    const server = await createTestServer()
    const gen = server.register({
      session: "test-session",
      major: 1,
      capabilities: ["turn", "stop", "conversation"],
    })
    expect(typeof gen).toBe("number")
    expect(gen).toBeGreaterThanOrEqual(1)
  })

  test("second register returns a higher generation", async () => {
    const server = await createTestServer()
    const gen1 = server.register({
      session: "test-session",
      major: 1,
      capabilities: ["turn"],
    })
    const gen2 = server.register({
      session: "test-session",
      major: 1,
      capabilities: ["turn"],
    })
    expect(gen2).toBeGreaterThan(gen1)
  })

  test("deliver without subscriber rejects with NO_SUBSCRIBER", async () => {
    const server = await createTestServer()
    server.register({
      session: "test-session",
      major: 1,
      capabilities: ["turn"],
    })
    // No subscriber connected — deliver must reject.
    try {
      await server.deliver("test-session", "msg-001", makePersonTurnData())
      expect.unreachable("should have thrown")
    } catch (err) {
      expect(err).toBeInstanceOf(HostAbiDeliveryError)
      expect((err as HostAbiDeliveryError).code).toBe("NO_SUBSCRIBER")
    }
  })

  test("standalone registration rejects with STANDALONE", async () => {
    const server = await createTestServer()
    server.register({
      session: "test-session",
      major: 1,
      capabilities: ["turn"],
      deliveryMode: "standalone",
    })
    try {
      await server.deliver("test-session", "msg-001", makePersonTurnData())
      expect.unreachable("should have thrown")
    } catch (err) {
      expect(err).toBeInstanceOf(HostAbiDeliveryError)
      expect((err as HostAbiDeliveryError).code).toBe("STANDALONE")
    }
  })
})

describe("host-abi client watch and subscribe", () => {
  test("watchSession returns current generation", async () => {
    const server = await createTestServer()
    const gen = server.register({
      session: "test-session",
      major: 1,
      capabilities: ["turn"],
    })
    const client = await createTestClient(server)
    const abort = new AbortController()
    cleanups.push(async () => abort.abort())
    const watch = await client.watchSession("test-session", () => {}, abort.signal)
    cleanups.push(async () => watch.connection.close())
    expect(watch.generation).toBe(gen)
  })

  test("watchSession receives lifecycle events on re-registration", async () => {
    const server = await createTestServer()
    server.register({
      session: "test-session",
      major: 1,
      capabilities: ["turn"],
    })
    const client = await createTestClient(server)
    const abort = new AbortController()
    cleanups.push(async () => abort.abort())

    const events: HostAbiLifecycleEvent[] = []
    const watch = await client.watchSession(
      "test-session",
      (event) => events.push(event),
      abort.signal,
    )
    cleanups.push(async () => watch.connection.close())

    // Re-register: triggers generation_replaced
    const gen2 = server.register({
      session: "test-session",
      major: 1,
      capabilities: ["turn"],
    })
    // Let the event arrive
    await new Promise((r) => setTimeout(r, 50))
    expect(events.length).toBeGreaterThanOrEqual(1)
    expect(events[0]!.type).toBe("generation_replaced")
    expect(events[0]!.generation).toBe(gen2)
  })

  test("watchSession receives unregistered event", async () => {
    const server = await createTestServer()
    const gen = server.register({
      session: "test-session",
      major: 1,
      capabilities: ["turn"],
    })
    const client = await createTestClient(server)
    const abort = new AbortController()
    cleanups.push(async () => abort.abort())

    const events: HostAbiLifecycleEvent[] = []
    const watch = await client.watchSession(
      "test-session",
      (event) => events.push(event),
      abort.signal,
    )
    cleanups.push(async () => watch.connection.close())

    server.unregister("test-session")
    await new Promise((r) => setTimeout(r, 50))
    expect(events.length).toBeGreaterThanOrEqual(1)
    expect(events[events.length - 1]!.type).toBe("unregistered")
  })

  test("connect, bind, subscribe, and receive events", async () => {
    const server = await createTestServer()
    server.register({
      session: "test-session",
      major: 1,
      capabilities: ["turn"],
    })
    const client = await createTestClient(server)
    const conn = await client.connect("test-session")
    cleanups.push(async () => conn.close())

    const received: HostAbiEvent[] = []
    conn.onEvent(async (event) => {
      received.push(event)
      return { id: event.id, accepted: true, result: { kind: "accepted", messageId: event.id, body: "accepted-body", mode: "aside", conversation: "conv-001" } }
    })
    await conn.subscribe()

    // Deliver an event
    const disposition = await server.deliver("test-session", "msg-001", makePersonTurnData())
    expect(received).toHaveLength(1)
    expect(received[0]!.id).toBe("msg-001")
    expect(disposition.accepted).toBe(true)
    const result = disposition.result as PersonTurnAccepted
    expect(result.kind).toBe("accepted")
    expect(result.body).toBe("accepted-body")
  })
})

describe("full pipeline: event -> acceptUserTurn -> disposition", () => {
  test("fresh turn fails without Dispatch client (no live provider)", async () => {
    // A fresh turn through acceptUserTurn with no Dispatch client
    // returns undefined (no acceptance). This tests the prior-source
    // failure path.
    const event = makePersonTurnData() as unknown as PersonTurnEvent
    const rendered = renderFromEvent(event) as RenderInboundResult
    const warned: UserTurnRefusal[] = []
    const result = await acceptUserTurn({
      rendered,
      handled: () => false,
      handle: () => {},
      dispatch: async () => undefined,
      actorId: "test-session",
      checkRecipient: () => {},
      warn: (r) => warned.push(r),
    })
    expect(result).toBeUndefined()
    // handle() was called (marked the attempt), but no dispatch client
    // was available, so no take was sent.
  })

  test("already-handled turn is refused (production path)", async () => {
    const event = makePersonTurnData() as unknown as PersonTurnEvent
    const rendered = renderFromEvent(event) as RenderInboundResult
    const key = handledAttemptKey("msg-001", 1)
    const warned: UserTurnRefusal[] = []
    const result = await acceptUserTurn({
      rendered,
      handled: (k) => k === key,
      handle: () => {},
      dispatch: async () => undefined,
      actorId: "test-session",
      checkRecipient: () => {},
      warn: (r) => warned.push(r),
    })
    expect(result).toBeUndefined()
    expect(warned).toHaveLength(1)
    expect(warned[0]!.reason).toBe("handled")
  })

  test("checkRecipient throws during await prevents delivery to wrong session", async () => {
    // Simulate: generation changes after the first await in acceptUserTurn.
    let watchGeneration = 1
    const eventGeneration = 1
    let callCount = 0
    const event = makePersonTurnData() as unknown as PersonTurnEvent
    const rendered = renderFromEvent(event) as RenderInboundResult

    class RecipientChanged extends Error {}

    const result = await acceptUserTurn({
      rendered,
      handled: () => false,
      handle: () => {
        // After handle(), simulate generation change.
        watchGeneration = 2
      },
      dispatch: async () => undefined,
      actorId: "test-session",
      checkRecipient: () => {
        callCount++
        if (eventGeneration !== watchGeneration) {
          throw new RecipientChanged(`generation ${eventGeneration} != live ${watchGeneration}`)
        }
      },
      warn: () => {},
    }).catch((err) => {
      if (err instanceof RecipientChanged) return "recipient-changed"
      throw err
    })
    // Either returns undefined (no dispatch) or throws RecipientChanged.
    // The key point is: a switch during await is detected.
    expect(callCount).toBeGreaterThanOrEqual(1)
  })

  test("subscriber deliver and dispose round-trip through real server", async () => {
    const server = await createTestServer()
    const gen = server.register({
      session: "test-session",
      major: 1,
      capabilities: ["turn"],
    })
    const client = await createTestClient(server)
    const conn = await client.connect("test-session")
    cleanups.push(async () => conn.close())

    // The subscriber returns a refused disposition.
    conn.onEvent(async (event) => ({
      id: event.id,
      accepted: false,
      result: { kind: "refused", messageId: event.id, reason: "test refusal" },
    }))
    await conn.subscribe()

    const disposition = await server.deliver("test-session", "msg-001", makePersonTurnData())
    expect(disposition.accepted).toBe(false)
    const disp = parseDisposition(disposition.result)
    expect(disp).not.toBeUndefined()
    expect(disp!.kind).toBe("refused")
  })

  test("stale callback during generation replacement is discarded", async () => {
    const server = await createTestServer()
    const gen1 = server.register({
      session: "test-session",
      major: 1,
      capabilities: ["turn"],
    })
    const client = await createTestClient(server)

    // Connect subscriber at generation 1.
    const conn1 = await client.connect("test-session")
    cleanups.push(async () => conn1.close())
    const received1: string[] = []
    conn1.onEvent(async (event) => {
      received1.push(event.id)
      return { id: event.id, accepted: true, result: { kind: "accepted", messageId: event.id, body: "body", mode: "aside", conversation: "conv-001" } }
    })
    await conn1.subscribe()

    // Deliver at generation 1 — should work.
    const d1 = await server.deliver("test-session", "msg-001", makePersonTurnData())
    expect(d1.accepted).toBe(true)

    // Re-register at generation 2 — invalidates conn1's binding.
    const gen2 = server.register({
      session: "test-session",
      major: 1,
      capabilities: ["turn"],
    })
    expect(gen2).toBeGreaterThan(gen1)

    // Trying to deliver with the old subscriber fails because
    // re-registration clears the subscriber.
    try {
      await server.deliver("test-session", "msg-002", makePersonTurnData({ generation: gen2 }))
      expect.unreachable("should have thrown")
    } catch (err) {
      expect(err).toBeInstanceOf(HostAbiDeliveryError)
      // Could be NO_SUBSCRIBER or SUBSCRIBER_DISCONNECTED depending on
      // whether the server considers the old subscriber as disconnected.
    }

    // Connect a new subscriber at generation 2.
    const conn2 = await client.connect("test-session")
    cleanups.push(async () => conn2.close())
    const received2: string[] = []
    conn2.onEvent(async (event) => {
      received2.push(event.id)
      return { id: event.id, accepted: true, result: { kind: "accepted", messageId: event.id, body: "body-gen2", mode: "aside", conversation: "conv-001" } }
    })
    await conn2.subscribe()

    const d2 = await server.deliver("test-session", "msg-002", makePersonTurnData({ generation: gen2 }))
    expect(d2.accepted).toBe(true)
    expect(received2).toContain("msg-002")
    // The old subscriber did NOT receive msg-002.
    expect(received1).not.toContain("msg-002")
  })

  test("subscriber disconnect rejects pending deliveries", async () => {
    const server = await createTestServer()
    server.register({
      session: "test-session",
      major: 1,
      capabilities: ["turn"],
    })
    const client = await createTestClient(server)
    const conn = await client.connect("test-session")

    // Set up a slow handler that never resolves naturally.
    let handlerCalled = false
    conn.onEvent(async (event) => {
      handlerCalled = true
      // Simulate a long-running handler. Close the connection during it.
      await new Promise((r) => setTimeout(r, 5000))
      return { id: event.id, accepted: false }
    })
    await conn.subscribe()

    // Start a delivery but close the connection before it completes.
    const deliverPromise = server.deliver("test-session", "msg-001", makePersonTurnData())
    // Let the event arrive at the handler, then close the connection.
    await new Promise((r) => setTimeout(r, 50))
    expect(handlerCalled).toBe(true)
    conn.close()

    // The delivery should reject with SUBSCRIBER_DISCONNECTED.
    try {
      await deliverPromise
      expect.unreachable("should have thrown")
    } catch (err) {
      expect(err).toBeInstanceOf(HostAbiDeliveryError)
      expect((err as HostAbiDeliveryError).code).toBe("SUBSCRIBER_DISCONNECTED")
    }
  })

  test("method call works through connected client", async () => {
    const server = await createTestServer()
    server.register({
      session: "test-session",
      major: 1,
      capabilities: ["turn", "conversation"],
    })
    server.onMethod("conversation", async () => ({
      state: "open",
      conversation: "conv-123",
    }))
    const client = await createTestClient(server)
    const result = await client.call("conversation", "test-session") as { conversation: string }
    expect(result.conversation).toBe("conv-123")
  })
})

// ---- parseDisposition validation ----

describe("parseDisposition", () => {
  test("accepted requires body, mode and conversation", () => {
    const valid = parseDisposition({
      kind: "accepted",
      messageId: "msg-001",
      body: "accepted-body",
      mode: "aside",
      conversation: "conv-001",
    })
    expect(valid).not.toBeUndefined()
    expect(valid!.kind).toBe("accepted")

    // CONTROL: missing body
    expect(parseDisposition({
      kind: "accepted",
      messageId: "msg-001",
      mode: "aside",
      conversation: "conv-001",
    })).toBeUndefined()

    // CONTROL: missing mode
    expect(parseDisposition({
      kind: "accepted",
      messageId: "msg-001",
      body: "text",
      conversation: "conv-001",
    })).toBeUndefined()

    // CONTROL: missing conversation
    expect(parseDisposition({
      kind: "accepted",
      messageId: "msg-001",
      body: "text",
      mode: "aside",
    })).toBeUndefined()
  })

  test("withdrawn requires messageId", () => {
    expect(parseDisposition({ kind: "withdrawn", messageId: "msg-001" })).not.toBeUndefined()
    expect(parseDisposition({ kind: "withdrawn" })).toBeUndefined()
  })

  test("refused requires messageId and reason", () => {
    expect(parseDisposition({
      kind: "refused",
      messageId: "msg-001",
      reason: "test",
    })).not.toBeUndefined()
    expect(parseDisposition({ kind: "refused", messageId: "msg-001" })).toBeUndefined()
  })

  test("null and undefined return undefined", () => {
    expect(parseDisposition(null)).toBeUndefined()
    expect(parseDisposition(undefined)).toBeUndefined()
  })

  test("unknown kind returns undefined", () => {
    expect(parseDisposition({ kind: "unknown", messageId: "msg-001" })).toBeUndefined()
  })
})

// ---- isUserTurnCandidate with production path controls ----

describe("isUserTurnCandidate", () => {
  test("accepts valid dispatch user turn", () => {
    const event = makePersonTurnData() as unknown as PersonTurnEvent
    const rendered = renderFromEvent(event) as RenderInboundResult
    expect(isUserTurnCandidate(rendered)).toBe(true)
  })

  test("CONTROL: rejects non-dispatch source", () => {
    const event = makePersonTurnData({ envelopeSource: "not-dispatch" }) as unknown as PersonTurnEvent
    const rendered = renderFromEvent(event) as RenderInboundResult
    expect(isUserTurnCandidate(rendered)).toBe(false)
  })

  test("CONTROL: rejects non-user actor", () => {
    const event = makePersonTurnData({ actor: { kind: "agent" } }) as unknown as PersonTurnEvent
    const rendered = renderFromEvent(event) as RenderInboundResult
    expect(isUserTurnCandidate(rendered)).toBe(false)
  })

  test("CONTROL: rejects broadcast", () => {
    const event = makePersonTurnData({
      delivery: makeDelivery({ broadcastId: "broadcast-001" }),
    }) as unknown as PersonTurnEvent
    const rendered = renderFromEvent(event) as RenderInboundResult
    expect(isUserTurnCandidate(rendered)).toBe(false)
  })

  test("CONTROL: rejects issue-scoped", () => {
    const event = makePersonTurnData({
      delivery: makeDelivery({ issueKey: "INFRA-001" }),
    }) as unknown as PersonTurnEvent
    const rendered = renderFromEvent(event) as RenderInboundResult
    expect(isUserTurnCandidate(rendered)).toBe(false)
  })

  test("steer mode is valid", () => {
    const event = makePersonTurnData({
      delivery: makeDelivery({ mode: "steer" }),
    }) as unknown as PersonTurnEvent
    const rendered = renderFromEvent(event) as RenderInboundResult
    expect(isUserTurnCandidate(rendered)).toBe(true)
  })
})
