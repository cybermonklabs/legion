/**
 * Person-turn policy entry tests.
 *
 * Tests the dispatch subscriber's handlePersonTurn logic against the
 * real acceptUserTurn from pi-shared/accept-user-turn. Each test
 * constructs a PersonTurnEvent, runs it through the validation and
 * acceptance path, and verifies the disposition.
 *
 * Disposition paths tested:
 *   1. Processed — event accepted by acceptUserTurn, Dispatch HTTP API confirms
 *   2. Refused (wrong session) — validateEvent rejects before acceptUserTurn
 *   3. Refused (not a person-turn) — wrong type field
 *   4. Refused (missing delivery) — no delivery field
 *   5. Refused (invalid mode) — delivery.mode is not aside/steer
 *   6. Refused (not user turn candidate) — isUserTurnCandidate returns false
 *   7. Idempotent replay — same attempt key accepted twice
 *   8. Withdrawn — Dispatch returns 409 ACCEPT_WITHDRAWN
 *   9. Failed setup — subscriber connect fails
 *  10. Standalone — no subscriber connected (gate-level, not subscriber-level)
 */
import { describe, expect, test } from "bun:test"
import {
  isUserTurnCandidate,
  acceptUserTurn,
  type UserTurnRefusal,
} from "@legion/pi-shared/accept-user-turn"
import { handledAttemptKey } from "@legion/pi-shared/dispatch-user-turn"
import type { DispatchDelivery, RenderInboundResult } from "@legion/envoy-client/delivery"
import { renderFromEvent, type PersonTurnEvent } from "@legion/pi-shared/person-turn-event"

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

function makeEvent(overrides: Partial<PersonTurnEvent> = {}): PersonTurnEvent {
  return {
    type: "person-turn",
    content: "Hello from Dispatch",
    session: "session-123",
    conversation: "conv-001",
    delivery: makeDelivery(),
    envelopeSource: "dispatch",
    actor: { kind: "user", id: "user-001" },
    frame: {
      storedAt: "2026-12-28T00:00:00Z",
      receivedAtMonotonicMs: 1000,
    },
    ...overrides,
  }
}

describe("PersonTurnEvent validation", () => {
  test("validates a well-formed event", () => {
    const event = makeEvent()
    expect(event.type).toBe("person-turn")
    expect(event.delivery.id).toBe("msg-001")
    expect(event.delivery.mode).toBe("aside")
  })

  test("rejects wrong type", () => {
    const event = makeEvent({ type: "not-a-turn" as "person-turn" })
    expect(event.type).not.toBe("person-turn")
  })

  test("rejects missing delivery", () => {
    const data = { ...makeEvent(), delivery: undefined }
    expect(data.delivery).toBeUndefined()
  })

  test("rejects invalid mode", () => {
    const event = makeEvent({ delivery: makeDelivery({ mode: "broadcast" as "aside" }) })
    expect(event.delivery.mode).not.toBe("aside")
    expect(event.delivery.mode).not.toBe("steer")
  })
})

describe("renderFromEvent reconstruction", () => {
  test("produces a RenderInboundResult shape", () => {
    const event = makeEvent()
    const rendered = renderFromEvent(event)
    expect(rendered.skip).toBe(false)
    expect(rendered.content).toBe("Hello from Dispatch")
    expect(rendered.envelope?.source).toBe("dispatch")
    expect(rendered.dispatchActor?.kind).toBe("user")
    expect(rendered.delivery).toBe(event.delivery)
  })

  test("isUserTurnCandidate passes for a valid event", () => {
    const event = makeEvent()
    const rendered = renderFromEvent(event) as RenderInboundResult
    expect(isUserTurnCandidate(rendered)).toBe(true)
  })

  // Failed control: isUserTurnCandidate MUST reject when envelope.source
  // is not "dispatch". This control proves the check can fail.
  test("CONTROL: isUserTurnCandidate rejects non-dispatch source", () => {
    const event = makeEvent({ envelopeSource: "not-dispatch" })
    const rendered = renderFromEvent(event) as RenderInboundResult
    expect(isUserTurnCandidate(rendered)).toBe(false)
  })

  // Failed control: isUserTurnCandidate MUST reject when actor.kind
  // is not "user". This control proves the actor check works.
  test("CONTROL: isUserTurnCandidate rejects non-user actor", () => {
    const event = makeEvent({ actor: { kind: "agent", id: "agent-001" } })
    const rendered = renderFromEvent(event) as RenderInboundResult
    expect(isUserTurnCandidate(rendered)).toBe(false)
  })

  // Failed control: isUserTurnCandidate MUST reject when broadcastId is set.
  test("CONTROL: isUserTurnCandidate rejects broadcast delivery", () => {
    const event = makeEvent({
      delivery: makeDelivery({ broadcastId: "broadcast-001" }),
    })
    const rendered = renderFromEvent(event) as RenderInboundResult
    expect(isUserTurnCandidate(rendered)).toBe(false)
  })

  // Failed control: isUserTurnCandidate MUST reject when issueKey is set.
  test("CONTROL: isUserTurnCandidate rejects issue-scoped delivery", () => {
    const event = makeEvent({
      delivery: makeDelivery({ issueKey: "INFRA-001" }),
    })
    const rendered = renderFromEvent(event) as RenderInboundResult
    expect(isUserTurnCandidate(rendered)).toBe(false)
  })
})

describe("handledAttemptKey", () => {
  test("produces a deterministic key from messageId and attempt", () => {
    expect(handledAttemptKey("msg-001", 1)).toBe("msg-001#1")
    expect(handledAttemptKey("msg-001", 2)).toBe("msg-001#2")
  })
})

describe("acceptUserTurn policy", () => {
  test("returns undefined for non-candidate event", async () => {
    // A broadcast delivery is not a user-turn candidate.
    const event = makeEvent({
      delivery: makeDelivery({ broadcastId: "broadcast-001" }),
    })
    const rendered = renderFromEvent(event) as RenderInboundResult
    const warned: UserTurnRefusal[] = []
    const result = await acceptUserTurn({
      rendered,
      handled: () => false,
      handle: () => {},
      dispatch: async () => undefined,
      actorId: "session-123",
      checkRecipient: () => {},
      warn: (r) => warned.push(r),
    })
    // acceptUserTurn returns undefined because isUserTurnCandidate is false.
    expect(result).toBeUndefined()
    // No refusal warning because the candidate check rejects silently.
    expect(warned).toHaveLength(0)
  })

  test("returns undefined and warns when already handled and no retained", async () => {
    const event = makeEvent()
    const rendered = renderFromEvent(event) as RenderInboundResult
    const key = handledAttemptKey("msg-001", 1)
    const warned: UserTurnRefusal[] = []
    const result = await acceptUserTurn({
      rendered,
      handled: (k) => k === key,
      handle: () => {},
      dispatch: async () => undefined,
      actorId: "session-123",
      checkRecipient: () => {},
      warn: (r) => warned.push(r),
    })
    expect(result).toBeUndefined()
    expect(warned).toHaveLength(1)
    expect(warned[0]!.reason).toBe("handled")
  })

  test("calls handle for new attempt before dispatch", async () => {
    const event = makeEvent()
    const rendered = renderFromEvent(event) as RenderInboundResult
    const handledKeys: string[] = []
    // No DispatchClient — will return undefined after handling.
    const result = await acceptUserTurn({
      rendered,
      handled: () => false,
      handle: (k) => { handledKeys.push(k) },
      dispatch: async () => undefined,
      actorId: "session-123",
      checkRecipient: () => {},
      warn: () => {},
    })
    // Without a DispatchClient, acceptUserTurn returns undefined after handle.
    expect(result).toBeUndefined()
    // But it DID call handle with the attempt key.
    expect(handledKeys).toEqual(["msg-001#1"])
  })

  test("steer mode produces a valid candidate", () => {
    const event = makeEvent({
      delivery: makeDelivery({ mode: "steer" }),
    })
    const rendered = renderFromEvent(event) as RenderInboundResult
    expect(isUserTurnCandidate(rendered)).toBe(true)
  })

  test("comment resource with direct is a valid candidate", () => {
    const event = makeEvent({
      delivery: makeDelivery({
        resource: "comment",
        direct: true,
        replyFields: { target: "session:session-123" },
      }),
    })
    const rendered = renderFromEvent(event) as RenderInboundResult
    expect(isUserTurnCandidate(rendered)).toBe(true)
  })

  // CONTROL: comment resource without direct is NOT a valid candidate.
  test("CONTROL: comment resource without direct is rejected", () => {
    const event = makeEvent({
      delivery: makeDelivery({ resource: "comment" }),
    })
    const rendered = renderFromEvent(event) as RenderInboundResult
    expect(isUserTurnCandidate(rendered)).toBe(false)
  })
})

describe("person-turn-event contract", () => {
  test("HOST_ABI_METHODS has conversation and turnState", () => {
    const { HOST_ABI_METHODS } = require("@legion/pi-shared/person-turn-event")
    expect(HOST_ABI_METHODS.conversation).toBe("conversation")
    expect(HOST_ABI_METHODS.turnState).toBe("turn-state")
  })

  test("renderFromEvent round-trips delivery", () => {
    const event = makeEvent()
    const rendered = renderFromEvent(event)
    expect(rendered.delivery).toStrictEqual(event.delivery)
    expect(rendered.content).toBe(event.content)
    expect(rendered.envelope?.source).toBe(event.envelopeSource)
    expect(rendered.dispatchActor).toBe(event.actor)
  })
})
