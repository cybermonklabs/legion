/**
 * Launcher delivery routing tests.
 *
 * The launcher contract says: "The launcher serves one Unix socket for
 * each agent, so the socket says which agent asks."  The conversation
 * subscription on this socket delivers THE conversation for this agent.
 *
 * These tests verify:
 *  - conversation state filtering (the state handler ignores events for
 *    conversations that differ from conversationId when no switch is
 *    pending)
 *  - conversation switching after other-conversation (both timing
 *    orders: subscription before refusal, subscription after refusal)
 *  - chained conversation switches
 *  - stopped/closing outcomes cannot become confirmed
 *  - agent identity verification via client.agent()
 *  - shared client lifecycle (destroy does not destroy a shared client)
 *  - production entry point (launcherSocketPath reads env var)
 */
import { afterEach, describe, expect, test } from "bun:test"
import { createServer, type Socket } from "node:net"
import { join } from "node:path"
import { mkdtempSync, rmSync } from "node:fs"
import { tmpdir } from "node:os"
import type { ConversationState, LauncherClient } from "@legion/envoy-client/launcher-client"
import { createLauncherTurnDelivery } from "../src/codex/codex-launcher-delivery"
import type { CodexInboxItem } from "../src/codex/codex-inbox"

// ---------------------------------------------------------------------------
// Fake launcher server
// ---------------------------------------------------------------------------

interface FakeConnection {
  socket: Socket
  streamIds: string[]
}

interface LauncherTestServer {
  readonly socketPath: string
  /** The session that agent responses report.  Defaults to "agent-session". */
  agentSession: string
  nextRequest(): Promise<Record<string, unknown> & { conn: FakeConnection }>
  answer(conn: FakeConnection, id: string, data: Record<string, unknown>): void
  broadcastConversation(fields: Record<string, unknown>): void
  pushConversation(conn: FakeConnection, fields: Record<string, unknown>): void
  cleanup(): void
  readonly connections: FakeConnection[]
}

function launcherServer(): LauncherTestServer {
  const dir = mkdtempSync(join(tmpdir(), "lr-test-"))
  const socketPath = join(dir, "launcher.sock")
  let agentSession = "agent-session"
  const conns: FakeConnection[] = []
  const received: Array<{ text: string; conn: FakeConnection }> = []
  const waiters: Array<(v: { text: string; conn: FakeConnection }) => void> = []
  const server = createServer((raw) => {
    const conn: FakeConnection = { socket: raw, streamIds: [] }
    conns.push(conn)
    let buf = ""
    raw.setEncoding("utf8")
    raw.on("data", (chunk: string) => {
      buf += chunk
      for (let end = buf.indexOf("\n"); end >= 0; end = buf.indexOf("\n")) {
        const text = buf.slice(0, end)
        buf = buf.slice(end + 1)
        try {
          const parsed = JSON.parse(text) as Record<string, unknown>
          if (parsed.kind === "conversation") {
            conn.streamIds.push(parsed.id as string)
            // Auto-respond: handled below as a subscription, not queued.
          } else if (parsed.kind === "agent") {
            // Auto-respond to agent identity requests.
            conn.socket.write(
              `${JSON.stringify({
                id: parsed.id,
                state: "ok",
                session: agentSession,
                role: "agent",
                saved: "/tmp/saved",
              })}\n`,
            )
            // Do not queue — the agent request is consumed here.
            continue
          }
        } catch {
          /* ignore non-JSON */
        }
        const entry = { text, conn }
        const w = waiters.shift()
        if (w) w(entry)
        else received.push(entry)
      }
    })
    raw.on("close", () => {
      const idx = conns.indexOf(conn)
      if (idx >= 0) conns.splice(idx, 1)
    })
  })
  server.listen(socketPath)

  return {
    socketPath,
    get agentSession() { return agentSession },
    set agentSession(v: string) { agentSession = v },
    nextRequest() {
      const e = received.shift()
      if (e) return Promise.resolve({ ...(JSON.parse(e.text) as Record<string, unknown>), conn: e.conn })
      const { promise, resolve } = Promise.withResolvers<
        Record<string, unknown> & { conn: FakeConnection }
      >()
      waiters.push(({ text, conn }) =>
        resolve({ ...(JSON.parse(text) as Record<string, unknown>), conn }),
      )
      return promise
    },
    answer(conn, id, data) {
      conn.socket.write(`${JSON.stringify({ id, ...data })}\n`)
    },
    broadcastConversation(fields) {
      for (const c of conns) {
        for (const streamId of c.streamIds) {
          c.socket.write(
            `${JSON.stringify({ id: streamId, state: "open", ...fields })}\n`,
          )
        }
      }
    },
    pushConversation(conn, fields) {
      for (const streamId of conn.streamIds) {
        conn.socket.write(
          `${JSON.stringify({ id: streamId, state: "open", ...fields })}\n`,
        )
      }
    },
    cleanup() {
      for (const c of conns) c.socket.destroy()
      conns.length = 0
      received.length = 0
      waiters.length = 0
      server.close()
      rmSync(dir, { recursive: true, force: true })
    },
    get connections() {
      return conns
    },
  }
}

// ---------------------------------------------------------------------------
// Helpers
// ---------------------------------------------------------------------------

function inboxItem(text: string, eventId: string): CodexInboxItem {
  return { content: text, eventId }
}

/** Wait for a connection to register its conversation-subscription stream. */
async function waitForStream(
  srv: LauncherTestServer,
): Promise<{ conn: FakeConnection; streamId: string }> {
  const req = await srv.nextRequest()
  expect(req.kind).toBe("conversation")
  return { conn: req.conn, streamId: req.id as string }
}

/** Drain one "turn" (deliver) request from the server. */
async function drainDeliver(
  srv: LauncherTestServer,
): Promise<Record<string, unknown> & { conn: FakeConnection }> {
  const req = await srv.nextRequest()
  expect(req.kind).toBe("turn")
  return req
}

/** Wait for a conversation-state callback that matches a predicate. */
function awaitState(
  delivery: { onConversationState(cb: (s: ConversationState) => void): void },
  predicate: (s: ConversationState) => boolean,
): Promise<ConversationState> {
  const { promise, resolve } = Promise.withResolvers<ConversationState>()
  delivery.onConversationState((s) => {
    if (predicate(s)) resolve(s)
  })
  return promise
}

// ---------------------------------------------------------------------------
// Tests
// ---------------------------------------------------------------------------

describe("conversation state filtering: foreign states do not redirect delivery", () => {
  let srv: LauncherTestServer | undefined
  afterEach(() => {
    srv?.cleanup()
    srv = undefined
  })

  /**
   * Core scenario: lead and helper both connected. The server broadcasts
   * a helper conversation-state update. Verify the LEAD's deliver still
   * addresses the lead's conversation.
   */
  test("a lead-only message never reaches the helper conversation", async () => {
    srv = launcherServer()
    const ac = new AbortController()
    const warn = (t: string) => void t

    const lead = createLauncherTurnDelivery({
      socketPath: srv.socketPath,
      sessionId: "ses-lead",
      warn,
      signal: ac.signal,
    })
    const helper = createLauncherTurnDelivery({
      socketPath: srv.socketPath,
      sessionId: "ses-helper",
      warn,
      signal: ac.signal,
    })

    // Wait for both conversation-subscription streams to arrive.
    await waitForStream(srv)
    await waitForStream(srv)

    // Set up condition-based waits: each delivery fires its listener
    // when it receives state for its own conversation.
    const leadSaw = awaitState(
      lead,
      (s) => s.state === "open" && s.conversation === "ses-lead",
    )
    const helperSaw = awaitState(
      helper,
      (s) => s.state === "open" && s.conversation === "ses-helper",
    )

    // Broadcast state for BOTH conversations to ALL connections.
    srv.broadcastConversation({
      conversation: "ses-helper",
      cwd: "/work/helper",
      turn: "helper-turn-1",
    })
    srv.broadcastConversation({
      conversation: "ses-lead",
      cwd: "/work/lead",
      turn: "lead-turn-1",
    })

    // Wait for each delivery to process its own state (proves all
    // prior frames, including the foreign one, were also processed).
    await leadSaw
    await helperSaw

    // Verify: each delivery knows only its own conversation.
    expect(lead.conversation).toBe("ses-lead")
    expect(helper.conversation).toBe("ses-helper")

    // Deliver a message from each and inspect the wire request's
    // "conversation" field.
    const leadDeliver = lead.deliver(
      inboxItem("message for lead", "evt-lead-1"),
      ac.signal,
    )
    const helperDeliver = helper.deliver(
      inboxItem("message for helper", "evt-helper-1"),
      ac.signal,
    )

    const d1 = await drainDeliver(srv)
    const d2 = await drainDeliver(srv)

    // Identify requests by wire field "message" (launcher protocol name).
    const leadReq = d1.message === "evt-lead-1" ? d1 : d2
    const helperReq = d1.message === "evt-helper-1" ? d1 : d2

    expect(leadReq.conversation).toBe("ses-lead")
    expect(helperReq.conversation).toBe("ses-helper")

    // Confirm both so the promises resolve.
    srv.answer(leadReq.conn, leadReq.id as string, {
      state: "started",
      turn: "lead-turn-2",
      proof: "turn",
    })
    srv.answer(helperReq.conn, helperReq.id as string, {
      state: "started",
      turn: "helper-turn-2",
      proof: "turn",
    })

    expect((await leadDeliver).outcome).toBe("confirmed")
    expect((await helperDeliver).outcome).toBe("confirmed")

    ac.abort()
    lead.destroy()
    helper.destroy()
  })

  /**
   * Both orders of tool completions: helper completes first, then lead.
   * The helper's end-of-turn broadcast must not contaminate the lead.
   */
  test("helper completing first does not contaminate lead routing", async () => {
    srv = launcherServer()
    const ac = new AbortController()
    const warn = (t: string) => void t

    const lead = createLauncherTurnDelivery({
      socketPath: srv.socketPath,
      sessionId: "ses-lead",
      warn,
      signal: ac.signal,
    })
    const helper = createLauncherTurnDelivery({
      socketPath: srv.socketPath,
      sessionId: "ses-helper",
      warn,
      signal: ac.signal,
    })

    await waitForStream(srv)
    await waitForStream(srv)

    // Helper's initial state arrives; lead must ignore it.
    const helperSaw = awaitState(
      helper,
      (s) => s.state === "open" && s.conversation === "ses-helper",
    )
    srv.broadcastConversation({
      conversation: "ses-helper",
      cwd: "/work/helper",
      turn: "ht-1",
    })
    await helperSaw

    // Helper's turn ends; broadcast that to everyone.
    const helperEnded = awaitState(
      helper,
      (s) => s.state === "open" && s.ended?.turn === "ht-1",
    )
    srv.broadcastConversation({
      conversation: "ses-helper",
      cwd: "/work/helper",
      ended: { turn: "ht-1", reason: "completed" },
    })
    await helperEnded

    // Lead's conversation must still be "ses-lead".
    expect(lead.conversation).toBe("ses-lead")

    // Deliver a message to the lead.
    const p = lead.deliver(inboxItem("urgent for lead", "evt-urgent"), ac.signal)
    const req = await drainDeliver(srv)
    expect(req.conversation).toBe("ses-lead")

    srv.answer(req.conn, req.id as string, {
      state: "started",
      turn: "lt-2",
      proof: "turn",
    })
    expect((await p).outcome).toBe("confirmed")

    ac.abort()
    lead.destroy()
    helper.destroy()
  })

  /**
   * Standalone (single-thread) session: conversation state for
   * the own session is processed normally.
   */
  test("a standalone session tracks its own conversation state", async () => {
    srv = launcherServer()
    const ac = new AbortController()

    const solo = createLauncherTurnDelivery({
      socketPath: srv.socketPath,
      sessionId: "ses-solo",
      warn: () => {},
      signal: ac.signal,
    })

    await waitForStream(srv)

    const saw = awaitState(
      solo,
      (s) => s.state === "open" && s.conversation === "ses-solo",
    )

    srv.broadcastConversation({
      conversation: "ses-solo",
      cwd: "/work",
      turn: "t-1",
    })
    await saw

    expect(solo.conversation).toBe("ses-solo")
    expect(solo.currentTurn).toBe("t-1")

    ac.abort()
    solo.destroy()
  })

  /**
   * Late/stale state: a foreign conversation's state arrives AFTER
   * the lead's delivery is in flight.  The delivery should still
   * target the correct conversation.
   */
  test("a late foreign conversation-state does not redirect an in-flight delivery", async () => {
    srv = launcherServer()
    const ac = new AbortController()

    const lead = createLauncherTurnDelivery({
      socketPath: srv.socketPath,
      sessionId: "ses-lead",
      warn: () => {},
      signal: ac.signal,
    })

    const { conn } = await waitForStream(srv)

    // Start a delivery for the lead.
    const p = lead.deliver(inboxItem("in-flight message", "evt-inflight"), ac.signal)

    // The deliver request arrives at the server.
    const req = await drainDeliver(srv)
    expect(req.conversation).toBe("ses-lead")

    // Now push a stale/late state for a foreign conversation on
    // the same connection.  Since the lead's own state callback
    // filters foreign conversations, we confirm the property
    // directly after the socket has had time to deliver the frame.
    // We know the frame arrived because it was written on the same
    // TCP stream BEFORE the answer, and the answer resolves the
    // deliver promise.
    srv.pushConversation(conn, {
      conversation: "ses-foreign",
      cwd: "/work/foreign",
      turn: "foreign-turn",
    })

    srv.answer(req.conn, req.id as string, {
      state: "started",
      turn: "lt-1",
      proof: "turn",
    })
    expect((await p).outcome).toBe("confirmed")

    // After the answer, the foreign frame has been processed
    // (it preceded the answer on the same socket).
    expect(lead.conversation).toBe("ses-lead")

    ac.abort()
    lead.destroy()
  })

  /**
   * onConversationState listeners only fire for the owning conversation.
   * A foreign state must NOT trigger the codexDelivery turn tracker.
   */
  test("state listeners do not fire for foreign conversations", async () => {
    srv = launcherServer()
    const ac = new AbortController()
    const observed: string[] = []

    const lead = createLauncherTurnDelivery({
      socketPath: srv.socketPath,
      sessionId: "ses-lead",
      warn: () => {},
      signal: ac.signal,
    })
    lead.onConversationState((s) => {
      if (s.state === "open") observed.push(s.conversation)
    })

    await waitForStream(srv)

    // Send the own state AFTER the foreign one; the own state
    // arriving proves the foreign frame was already processed.
    srv.broadcastConversation({
      conversation: "ses-helper",
      cwd: "/work/helper",
      turn: "ht-1",
    })

    const saw = awaitState(
      lead,
      (s) => s.state === "open" && s.conversation === "ses-lead",
    )
    srv.broadcastConversation({
      conversation: "ses-lead",
      cwd: "/work/lead",
      turn: "lt-1",
    })
    await saw

    // The foreign conversation must not appear in the observed list.
    expect(observed).not.toContain("ses-helper")
    expect(observed).toContain("ses-lead")

    ac.abort()
    lead.destroy()
  })
})

// ---------------------------------------------------------------------------
// Control: prove misrouting is detectable
// ---------------------------------------------------------------------------

describe("control: the test detects when conversation drifts", () => {
  let srv: LauncherTestServer | undefined
  afterEach(() => {
    srv?.cleanup()
    srv = undefined
  })

  /**
   * With the fix in place, conversationId stays correct even after
   * many foreign broadcasts.  This test ensures the assertion
   * distinguishes "ses-lead" from "ses-wrong": if the fix is
   * reverted, the last broadcast wins and the assertion fails.
   */
  test("conversationId stays correct after repeated foreign broadcasts (control)", async () => {
    srv = launcherServer()
    const ac = new AbortController()

    const lead = createLauncherTurnDelivery({
      socketPath: srv.socketPath,
      sessionId: "ses-lead",
      warn: () => {},
      signal: ac.signal,
    })

    await waitForStream(srv)

    // Broadcast many foreign states, then one for our own session.
    for (let i = 0; i < 5; i++) {
      srv.broadcastConversation({
        conversation: "ses-wrong",
        cwd: "/wrong",
        turn: `wrong-t-${i}`,
      })
    }

    const saw = awaitState(
      lead,
      (s) => s.state === "open" && s.conversation === "ses-lead",
    )
    srv.broadcastConversation({
      conversation: "ses-lead",
      cwd: "/lead",
      turn: "lt-1",
    })
    await saw

    // With the fix: conversation stays correct.
    // Without the fix: this assertion fails because
    // conversationId would be "ses-wrong".
    expect(lead.conversation).toBe("ses-lead")

    // Now deliver and verify the wire request.
    const p = lead.deliver(inboxItem("control message", "evt-ctrl"), ac.signal)
    const req = await drainDeliver(srv)
    expect(req.conversation).toBe("ses-lead")

    srv.answer(req.conn, req.id as string, {
      state: "started",
      turn: "lt-2",
      proof: "turn",
    })
    expect((await p).outcome).toBe("confirmed")

    ac.abort()
    lead.destroy()
  })
})

// ---------------------------------------------------------------------------
// Conversation switch: per-agent socket model
// ---------------------------------------------------------------------------
//
// The launcher contract says: "The launcher serves one Unix socket for
// each agent, so the socket says which agent asks."  The conversation
// subscription on this socket delivers THE conversation for this agent.
// After other-conversation, the subscription delivers the new one.
//
// These tests verify conversation switching in both timing orders:
//   (a) subscription delivers the new conversation BEFORE the refusal
//   (b) subscription delivers the new conversation AFTER the refusal
//
// In both cases, the deliver loop must:
//   - never send payload to an unverified conversation
//   - switch to the new conversation from the subscription
//   - retry the deliver with the correct conversation
//
// rootId stays constant across switches (from agent identity).
// ---------------------------------------------------------------------------

describe("conversation switch: per-agent socket model", () => {
  let srv: LauncherTestServer | undefined
  afterEach(() => {
    srv?.cleanup()
    srv = undefined
  })

  /**
   * Subscription delivers the new conversation AFTER the refusal.
   *
   * Sequence:
   *   1. Lead delivers → launcher refuses other-conversation
   *   2. Deliver loop sets awaitingConversationSwitch, waits
   *   3. Subscription delivers new conversation
   *   4. State handler accepts it (commitConversationSwitch)
   *   5. Deliver loop retries with new conversationId
   *   6. Launcher confirms
   *
   * Every deliver wire address is counted.  The deliver loop sends
   * ONLY to conversationId before and after the switch.
   */
  test("other-conversation then subscription: switches to the new conversation", async () => {
    srv = launcherServer()
    const ac = new AbortController()
    const warnings: string[] = []
    const warn = (t: string) => { warnings.push(t) }
    const deliverRecipients: string[] = []

    const lead = createLauncherTurnDelivery({
      socketPath: srv.socketPath,
      sessionId: "ses-lead",
      rootId: "root-lead",
      warn,
      signal: ac.signal,
    })

    expect(lead.rootId).toBe("root-lead")
    expect(lead.conversation).toBe("ses-lead")

    const { conn: leadConn } = await waitForStream(srv)

    // --- Step 1: lead delivers a message ---
    const deliverPromise = lead.deliver(
      inboxItem("message after /new", "evt-switch-1"),
      ac.signal,
    )
    const req1 = await drainDeliver(srv)
    deliverRecipients.push(req1.conversation as string)
    expect(req1.conversation).toBe("ses-lead")

    // Launcher refuses: the conversation changed (after /new).
    srv.answer(req1.conn, req1.id as string, {
      state: "refused",
      code: "other-conversation",
    })

    // --- Step 2: deliver loop waits ---
    await new Promise((r) => setTimeout(r, 30))

    // --- Step 3: subscription delivers new conversation ---
    // Per the contract, this is THE new conversation for this agent.
    srv.pushConversation(leadConn, {
      conversation: "new-conv-for-lead",
      cwd: "/work/lead",
      turn: "lt-new-1",
    })

    // --- Steps 4-5: state handler accepts, deliver loop retries ---
    const req2 = await drainDeliver(srv)
    deliverRecipients.push(req2.conversation as string)
    expect(req2.conversation).toBe("new-conv-for-lead")

    // --- Step 6: launcher confirms ---
    srv.answer(req2.conn, req2.id as string, {
      state: "started",
      turn: "lt-new-2",
      proof: "turn",
    })

    const result = await deliverPromise
    expect(result.outcome).toBe("confirmed")
    expect(result.turn).toBe("lt-new-2")
    expect(lead.conversation).toBe("new-conv-for-lead")
    expect(lead.rootId).toBe("root-lead")

    // Every deliver wire address.
    expect(deliverRecipients).toEqual(["ses-lead", "new-conv-for-lead"])

    // The switch was accepted from the subscription.
    expect(warnings.some((w) => w.includes("conversation switch accepted: new-conv-for-lead"))).toBe(true)

    ac.abort()
    lead.destroy()
  })

  /**
   * Subscription delivers the new conversation BEFORE the refusal.
   *
   * This is Main's gap scenario: the genuine replacement state
   * arrives on the subscription before the deliver loop processes
   * the other-conversation refusal.  With a foreign-set approach,
   * the new conversation would enter the foreign set (since
   * awaitingConversationSwitch is false) and be rejected when the
   * gate opens.
   *
   * With latestConversation tracking, the deliver loop sees
   * latestConversation !== conversationId after the refusal and
   * switches immediately — no waiting.
   *
   * Sequence:
   *   1. Subscription delivers new conversation (before refusal)
   *      → latestConversation = "new-conv", conversationId = "ses-lead"
   *   2. Lead delivers → launcher refuses other-conversation
   *   3. Deliver loop sees latestConversation !== conversationId
   *   4. Switches immediately (no awaitingConversationSwitch needed)
   *   5. Retries with new conversationId
   *   6. Launcher confirms
   */
  test("subscription then other-conversation: switches immediately without waiting", async () => {
    srv = launcherServer()
    const ac = new AbortController()
    const warnings: string[] = []
    const deliverRecipients: string[] = []

    const lead = createLauncherTurnDelivery({
      socketPath: srv.socketPath,
      sessionId: "ses-lead",
      rootId: "root-lead",
      warn: (t) => { warnings.push(t) },
      signal: ac.signal,
    })

    const { conn: leadConn } = await waitForStream(srv)

    // --- Step 1: subscription delivers new conversation BEFORE refusal ---
    // The state handler records it in latestConversation but does
    // NOT switch conversationId (awaitingConversationSwitch is false).
    srv.pushConversation(leadConn, {
      conversation: "early-new-conv",
      cwd: "/work/lead",
      turn: "lt-early-1",
    })
    await new Promise((r) => setTimeout(r, 30))

    // conversationId is still "ses-lead" (the state handler did not
    // switch because awaitingConversationSwitch was false).
    expect(lead.conversation).toBe("ses-lead")

    // --- Step 2: lead delivers → other-conversation ---
    const p = lead.deliver(inboxItem("early msg", "evt-early-1"), ac.signal)
    const r1 = await drainDeliver(srv)
    deliverRecipients.push(r1.conversation as string)
    expect(r1.conversation).toBe("ses-lead")

    srv.answer(r1.conn, r1.id as string, {
      state: "refused",
      code: "other-conversation",
    })

    // --- Steps 3-5: deliver loop switches immediately ---
    // latestConversation ("early-new-conv") !== conversationId ("ses-lead")
    // → switches without waiting for the subscription.
    const r2 = await drainDeliver(srv)
    deliverRecipients.push(r2.conversation as string)
    expect(r2.conversation).toBe("early-new-conv")

    // --- Step 6: launcher confirms ---
    srv.answer(r2.conn, r2.id as string, {
      state: "started",
      turn: "lt-early-2",
      proof: "turn",
    })
    expect((await p).outcome).toBe("confirmed")
    expect(lead.conversation).toBe("early-new-conv")
    expect(lead.rootId).toBe("root-lead")

    // Wire addresses: only ses-lead and early-new-conv.
    expect(deliverRecipients).toEqual(["ses-lead", "early-new-conv"])

    // The switch was immediate (no "waiting for subscription" warning).
    expect(warnings.some((w) => w.includes("conversation switched to early-new-conv"))).toBe(true)
    expect(warnings.some((w) => w.includes("waiting for subscription"))).toBe(false)

    ac.abort()
    lead.destroy()
  })

  /**
   * The launcher re-refuses with other-conversation if the deliver
   * loop sends to a stale conversation after a second switch.
   * The deliver loop must handle chained switches.
   */
  test("chained conversation switches: two other-conversation refusals", async () => {
    srv = launcherServer()
    const ac = new AbortController()
    const deliverRecipients: string[] = []

    const lead = createLauncherTurnDelivery({
      socketPath: srv.socketPath,
      sessionId: "ses-lead",
      rootId: "root-lead",
      warn: () => {},
      signal: ac.signal,
    })

    const { conn: leadConn } = await waitForStream(srv)

    // Deliver → first other-conversation.
    const p = lead.deliver(inboxItem("chain msg", "evt-chain-1"), ac.signal)
    const r1 = await drainDeliver(srv)
    deliverRecipients.push(r1.conversation as string)
    srv.answer(r1.conn, r1.id as string, {
      state: "refused",
      code: "other-conversation",
    })
    await new Promise((r) => setTimeout(r, 30))

    // Subscription delivers first new conversation.
    srv.pushConversation(leadConn, {
      conversation: "conv-2",
      cwd: "/work",
      turn: "t-2",
    })

    // Deliver loop retries with conv-2 → second other-conversation.
    const r2 = await drainDeliver(srv)
    deliverRecipients.push(r2.conversation as string)
    expect(r2.conversation).toBe("conv-2")
    srv.answer(r2.conn, r2.id as string, {
      state: "refused",
      code: "other-conversation",
    })
    await new Promise((r) => setTimeout(r, 30))

    // Subscription delivers second new conversation.
    srv.pushConversation(leadConn, {
      conversation: "conv-3",
      cwd: "/work",
      turn: "t-3",
    })

    // Deliver loop retries with conv-3 → confirmed.
    const r3 = await drainDeliver(srv)
    deliverRecipients.push(r3.conversation as string)
    expect(r3.conversation).toBe("conv-3")
    srv.answer(r3.conn, r3.id as string, {
      state: "started",
      turn: "t-3-new",
      proof: "turn",
    })

    expect((await p).outcome).toBe("confirmed")
    expect(lead.conversation).toBe("conv-3")
    expect(deliverRecipients).toEqual(["ses-lead", "conv-2", "conv-3"])

    ac.abort()
    lead.destroy()
  })

  /**
   * Stopped outcome: the launcher refused with "stopped" (a person
   * stopped the turn before the model read the message).  The deliver
   * loop must NOT return "confirmed" — it must return "stopped" so
   * the caller keeps the message for the next turn.
   */
  test("stopped refusal returns stopped outcome, not confirmed", async () => {
    srv = launcherServer()
    const ac = new AbortController()

    const lead = createLauncherTurnDelivery({
      socketPath: srv.socketPath,
      sessionId: "ses-lead",
      warn: () => {},
      signal: ac.signal,
    })

    await waitForStream(srv)

    const p = lead.deliver(inboxItem("stopped msg", "evt-stopped"), ac.signal)
    const req = await drainDeliver(srv)
    srv.answer(req.conn, req.id as string, {
      state: "refused",
      code: "stopped",
    })

    const result = await p
    expect(result.outcome).toBe("stopped")
    // Must NOT be "confirmed".
    expect(result.outcome).not.toBe("confirmed")

    ac.abort()
    lead.destroy()
  })

  /**
   * Closing refusal: the agent is being ended.  The deliver loop
   * must return "closing" so the caller does not confirm the message.
   */
  test("closing refusal returns closing outcome, not confirmed", async () => {
    srv = launcherServer()
    const ac = new AbortController()

    const lead = createLauncherTurnDelivery({
      socketPath: srv.socketPath,
      sessionId: "ses-lead",
      warn: () => {},
      signal: ac.signal,
    })

    await waitForStream(srv)

    const p = lead.deliver(inboxItem("closing msg", "evt-closing"), ac.signal)
    const req = await drainDeliver(srv)
    srv.answer(req.conn, req.id as string, {
      state: "refused",
      code: "closing",
    })

    const result = await p
    expect(result.outcome).toBe("closing")
    expect(result.outcome).not.toBe("confirmed")

    ac.abort()
    lead.destroy()
  })

  /**
   * Agent identity verification: the delivery adapter calls
   * client.agent() at construction and waits for the response before
   * the first deliver.  Verify the mock server responds correctly
   * and the agent identity is available.
   */
  test("agent identity is verified before the first deliver", async () => {
    srv = launcherServer()
    srv.agentSession = "verified-root"
    const ac = new AbortController()
    const warnings: string[] = []

    const lead = createLauncherTurnDelivery({
      socketPath: srv.socketPath,
      sessionId: "ses-lead",
      rootId: "root-lead",
      warn: (t) => { warnings.push(t) },
      signal: ac.signal,
    })

    await waitForStream(srv)

    // The agent session differs from rootId — a warning is logged.
    // The deliver still works (agent verification is non-fatal).
    const p = lead.deliver(inboxItem("verified msg", "evt-verified"), ac.signal)
    const req = await drainDeliver(srv)
    srv.answer(req.conn, req.id as string, {
      state: "started",
      turn: "vt-1",
      proof: "turn",
    })

    expect((await p).outcome).toBe("confirmed")
    // The warning about differing session should be present.
    expect(warnings.some((w) =>
      w.includes("agent session verified-root differs from rootId root-lead"),
    )).toBe(true)

    ac.abort()
    lead.destroy()
  })
})

// ---------------------------------------------------------------------------
// Production entry point: codex-server wiring
// ---------------------------------------------------------------------------

describe("production entry point: launcher delivery wiring", () => {
  test("launcherSocketPath reads ENVOY_LAUNCHER_SOCKET", () => {
    const { launcherSocketPath } = require("../src/codex/codex-launcher-delivery")
    const original = process.env.ENVOY_LAUNCHER_SOCKET
    try {
      delete process.env.ENVOY_LAUNCHER_SOCKET
      expect(launcherSocketPath()).toBeUndefined()

      process.env.ENVOY_LAUNCHER_SOCKET = ""
      expect(launcherSocketPath()).toBeUndefined()

      process.env.ENVOY_LAUNCHER_SOCKET = "/tmp/test.sock"
      expect(launcherSocketPath()).toBe("/tmp/test.sock")
    } finally {
      if (original !== undefined) {
        process.env.ENVOY_LAUNCHER_SOCKET = original
      } else {
        delete process.env.ENVOY_LAUNCHER_SOCKET
      }
    }
  })

  test("createLauncherTurnDelivery with shared client does not destroy it", async () => {
    // Create a mock client that tracks destroy calls.
    let destroyed = false
    const mockClient: LauncherClient = {
      watchConversation: () => ({ stop: () => {} }),
      agent: () => Promise.resolve({
        id: "req-1",
        state: "ok" as const,
        session: "mock-session",
        role: "agent",
        saved: "/tmp/saved",
      }),
      deliver: () => Promise.resolve({ outcome: "confirmed" as const, turn: "t-1", proof: "turn" as const }),
      stop: () => Promise.resolve({ state: "stopped" as const }),
      startTask: () => Promise.resolve({ state: "none" as const }),
      declareWait: () => Promise.resolve({ state: "saved" as const }),
      destroy: () => { destroyed = true },
    }
    const ac = new AbortController()
    const lead = createLauncherTurnDelivery({
      socketPath: "/unused",
      sessionId: "shared-test",
      client: mockClient,
      warn: () => {},
      signal: ac.signal,
    })

    lead.destroy()
    // With a shared client, destroy must NOT call client.destroy().
    expect(destroyed).toBe(false)

    ac.abort()
  })
})
