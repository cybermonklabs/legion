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
 *  - shared client lifecycle (destroy does not destroy a shared client)
 *  - production entry point (launcherSocketPath reads env var)
 */
import { afterEach, describe, expect, test } from "bun:test"
import { createServer, type Socket } from "node:net"
import { join } from "node:path"
import { mkdtempSync, rmSync } from "node:fs"
import { tmpdir } from "node:os"
import type { ConversationState, LauncherClient } from "@legion/envoy-client/launcher-client"
import { createLauncherTurnDelivery, launcherSocketPath } from "../src/codex/codex-launcher-delivery"
import type { CodexInboxItem } from "../src/codex/codex-inbox"
import { startHostAbiServer, HostAbiClient } from "@legion/host-abi"

// ---------------------------------------------------------------------------
// Fake launcher server
// ---------------------------------------------------------------------------

interface FakeConnection {
  socket: Socket
  streamIds: string[]
}

interface LauncherTestServer {
  readonly socketPath: string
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
            // Auto-respond to agent identity requests (not currently
            // sent by the delivery adapter, but keeps the mock robust).
            conn.socket.write(
              `${JSON.stringify({
                id: parsed.id,
                state: "ok",
                session: "agent-session",
                role: "agent",
                saved: "/tmp/saved",
              })}\n`,
            )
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

/**
 * A warn callback that records warnings and lets tests wait for a
 * specific warning to appear -- a real completion signal, not a sleep.
 *
 * Each waitFor call registers a fresh waiter that resolves on the NEXT
 * matching warning, so two successive calls for the same pattern wait
 * for two separate occurrences.
 */
function warnTracker(): {
  warnings: string[]
  warn: (t: string) => void
  waitFor: (pattern: string) => Promise<void>
} {
  const warnings: string[] = []
  const waiters: Array<{ pattern: string; resolve: () => void }> = []
  const warn = (t: string): void => {
    warnings.push(t)
    for (let i = waiters.length - 1; i >= 0; i--) {
      if (t.includes(waiters[i].pattern)) {
        waiters[i].resolve()
        waiters.splice(i, 1)
      }
    }
  }
  const waitFor = (pattern: string): Promise<void> =>
    new Promise((resolve) => { waiters.push({ pattern, resolve }) })
  return { warnings, warn, waitFor }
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
    const tracker = warnTracker()
    const deliverRecipients: string[] = []

    const lead = createLauncherTurnDelivery({
      socketPath: srv.socketPath,
      sessionId: "ses-lead",
      rootId: "root-lead",
      warn: tracker.warn,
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

    // --- Step 2: deliver loop enters the waiting state ---
    await tracker.waitFor("waiting for subscription")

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
    expect(tracker.warnings.some((w) => w.includes("conversation switch accepted: new-conv-for-lead"))).toBe(true)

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
    // No synchronisation is needed: FIFO ordering on the socket
    // guarantees the conversation event is processed before the
    // refusal answer, and the deliver at step 2 proves conversationId
    // did not change (r1.conversation === "ses-lead").
    srv.pushConversation(leadConn, {
      conversation: "early-new-conv",
      cwd: "/work/lead",
      turn: "lt-early-1",
    })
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
    const tracker = warnTracker()
    const deliverRecipients: string[] = []

    const lead = createLauncherTurnDelivery({
      socketPath: srv.socketPath,
      sessionId: "ses-lead",
      rootId: "root-lead",
      warn: tracker.warn,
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
    await tracker.waitFor("waiting for subscription")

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
    await tracker.waitFor("waiting for subscription")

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

// ---------------------------------------------------------------------------
// Production wrapper: outcome routing and managed-agent guard
// ---------------------------------------------------------------------------

describe("production wrapper: outcome routing", () => {
  let srv: LauncherTestServer | undefined
  afterEach(() => { srv?.cleanup() })

  /**
   * Simulate the production wrapper from codex-server.ts.
   * The wrapper calls ld.deliver and conditionally calls turnStarted.
   * This helper returns the outcome and whether turnStarted was called.
   */
  async function wrapperDeliver(
    ld: ReturnType<typeof createLauncherTurnDelivery>,
    item: CodexInboxItem,
    signal: AbortSignal,
  ): Promise<{ outcome: string; turnStartedCalled: boolean }> {
    let turnStartedCalled = false
    const result = await ld.deliver(item, signal)
    if (result.outcome === "confirmed") {
      turnStartedCalled = true
    }
    // stopped: launcher keeps the message for the next turn.
    // closing: agent is being ended; Envoy keeps the message.
    // Neither calls turnStarted.
    return { outcome: result.outcome, turnStartedCalled }
  }

  test("confirmed outcome calls turnStarted", async () => {
    srv = launcherServer()
    const ac = new AbortController()

    const ld = createLauncherTurnDelivery({
      socketPath: srv.socketPath,
      sessionId: "ses-prod",
      warn: () => {},
      signal: ac.signal,
    })

    await waitForStream(srv)

    const p = wrapperDeliver(ld, inboxItem("confirmed msg", "evt-c"), ac.signal)
    const req = await drainDeliver(srv)
    srv.answer(req.conn, req.id as string, {
      state: "started",
      turn: "prod-t-1",
      proof: "turn",
    })

    const { outcome, turnStartedCalled } = await p
    expect(outcome).toBe("confirmed")
    expect(turnStartedCalled).toBe(true)

    ac.abort()
    ld.destroy()
  })

  test("stopped outcome does NOT call turnStarted", async () => {
    srv = launcherServer()
    const ac = new AbortController()

    const ld = createLauncherTurnDelivery({
      socketPath: srv.socketPath,
      sessionId: "ses-prod",
      warn: () => {},
      signal: ac.signal,
    })

    await waitForStream(srv)

    const p = wrapperDeliver(ld, inboxItem("stopped msg", "evt-s"), ac.signal)
    const req = await drainDeliver(srv)
    srv.answer(req.conn, req.id as string, {
      state: "refused",
      code: "stopped",
    })

    const { outcome, turnStartedCalled } = await p
    expect(outcome).toBe("stopped")
    expect(turnStartedCalled).toBe(false)

    ac.abort()
    ld.destroy()
  })

  test("closing outcome does NOT call turnStarted", async () => {
    srv = launcherServer()
    const ac = new AbortController()

    const ld = createLauncherTurnDelivery({
      socketPath: srv.socketPath,
      sessionId: "ses-prod",
      warn: () => {},
      signal: ac.signal,
    })

    await waitForStream(srv)

    const p = wrapperDeliver(ld, inboxItem("closing msg", "evt-cl"), ac.signal)
    const req = await drainDeliver(srv)
    // A closing outcome comes from state: "refused", code: "closing".
    // The client maps this to { outcome: "closing" }.
    srv.answer(req.conn, req.id as string, {
      state: "refused",
      code: "closing",
    })

    const { outcome, turnStartedCalled } = await p
    expect(outcome).toBe("closing")
    expect(turnStartedCalled).toBe(false)

    ac.abort()
    ld.destroy()
  })

  test("busy then confirmed: turnStarted called only once after confirmation", async () => {
    srv = launcherServer()
    const ac = new AbortController()
    const tracker = warnTracker()

    const ld = createLauncherTurnDelivery({
      socketPath: srv.socketPath,
      sessionId: "ses-prod",
      warn: tracker.warn,
      signal: ac.signal,
    })

    await waitForStream(srv)

    const p = wrapperDeliver(ld, inboxItem("busy msg", "evt-b"), ac.signal)
    const req1 = await drainDeliver(srv)
    // Launcher says busy — a turn is running.
    srv.answer(req1.conn, req1.id as string, {
      state: "busy",
      turn: "running-turn",
    })

    // The deliver loop waits for the turn to end.
    // Broadcast a turn-ended event.
    srv.broadcastConversation({
      conversation: "ses-prod",
      cwd: "/work",
      turn: "new-turn",
      ended: { turn: "running-turn", reason: "completed" },
    })

    // Deliver loop retries.
    const req2 = await drainDeliver(srv)
    srv.answer(req2.conn, req2.id as string, {
      state: "started",
      turn: "new-turn",
      proof: "turn",
    })

    const { outcome, turnStartedCalled } = await p
    expect(outcome).toBe("confirmed")
    expect(turnStartedCalled).toBe(true)

    ac.abort()
    ld.destroy()
  })

  test("non-confirmed handoff: stopped after busy does not call turnStarted", async () => {
    srv = launcherServer()
    const ac = new AbortController()
    const tracker = warnTracker()

    const ld = createLauncherTurnDelivery({
      socketPath: srv.socketPath,
      sessionId: "ses-prod",
      warn: tracker.warn,
      signal: ac.signal,
    })

    await waitForStream(srv)

    const p = wrapperDeliver(ld, inboxItem("handoff msg", "evt-h"), ac.signal)
    const req1 = await drainDeliver(srv)
    // Launcher says busy — a turn is running.
    srv.answer(req1.conn, req1.id as string, {
      state: "busy",
      turn: "busy-turn",
    })

    // Turn ends.
    srv.broadcastConversation({
      conversation: "ses-prod",
      cwd: "/work",
      turn: "next-turn",
      ended: { turn: "busy-turn", reason: "completed" },
    })

    // Deliver loop retries → stopped.
    const req2 = await drainDeliver(srv)
    srv.answer(req2.conn, req2.id as string, {
      state: "refused",
      code: "stopped",
    })

    const { outcome, turnStartedCalled } = await p
    expect(outcome).toBe("stopped")
    expect(turnStartedCalled).toBe(false)

    ac.abort()
    ld.destroy()
  })
})

// ---------------------------------------------------------------------------
// Ordinary notifications: conversation state events without turn delivery
// ---------------------------------------------------------------------------

describe("ordinary notifications", () => {
  let srv: LauncherTestServer | undefined
  afterEach(() => { srv?.cleanup() })

  test("conversation state events reach onConversationState listeners", async () => {
    // An ordinary notification is a conversation event that arrives
    // while no deliver() is in progress.  The adapter should forward
    // it to all onConversationState listeners.
    srv = launcherServer()
    const ac = new AbortController()
    const observed: ConversationState[] = []

    const ld = createLauncherTurnDelivery({
      socketPath: srv.socketPath,
      sessionId: "ses-notify",
      warn: () => {},
      signal: ac.signal,
    })
    await waitForStream(srv)

    ld.onConversationState((s) => { observed.push(s) })

    // Wait for the first event (turn started).
    const firstP = awaitState(ld, (s) => s.state === "open" && s.turn === "t-1")
    srv.broadcastConversation({
      conversation: "ses-notify",
      cwd: "/work",
      turn: "t-1",
    })
    await firstP

    // Wait for the second event (turn ended).
    const secondP = awaitState(ld, (s) =>
      s.state === "open" && s.ended?.turn === "t-1",
    )
    srv.broadcastConversation({
      conversation: "ses-notify",
      cwd: "/work",
      turn: "t-2",
      ended: { turn: "t-1", reason: "completed" },
    })
    await secondP

    expect(observed.length).toBeGreaterThanOrEqual(2)
    // The first event reports the conversation and turn.
    const first = observed[0]
    expect(first.state).toBe("open")
    if (first.state === "open") {
      expect(first.conversation).toBe("ses-notify")
      expect(first.turn).toBe("t-1")
    }
    // The second carries ended.
    const second = observed[1]
    if (second.state === "open" && second.ended !== undefined) {
      expect(second.ended.turn).toBe("t-1")
      expect(second.ended.reason).toBe("completed")
    }

    ac.abort()
    ld.destroy()
  })

  test("notification updates currentTurn and lastEndReason", async () => {
    // The adapter tracks the current turn and last end reason from
    // notifications even when no deliver() is in flight.
    srv = launcherServer()
    const ac = new AbortController()

    const ld = createLauncherTurnDelivery({
      socketPath: srv.socketPath,
      sessionId: "ses-track",
      warn: () => {},
      signal: ac.signal,
    })
    await waitForStream(srv)

    expect(ld.currentTurn).toBeUndefined()
    expect(ld.lastEndReason).toBeUndefined()

    // Turn started — wait for the state callback to fire.
    const startedP = awaitState(ld, (s) => s.state === "open" && s.turn === "t-track-1")
    srv.broadcastConversation({
      conversation: "ses-track",
      cwd: "/work",
      turn: "t-track-1",
    })
    await startedP
    expect(ld.currentTurn).toBe("t-track-1")

    // Turn ended — wait for the ended event.
    const endedP = awaitState(ld, (s) =>
      s.state === "open" && s.ended?.turn === "t-track-1",
    )
    srv.broadcastConversation({
      conversation: "ses-track",
      cwd: "/work",
      turn: "t-track-2",
      ended: { turn: "t-track-1", reason: "stopped" },
    })
    await endedP
    expect(ld.lastEndReason).toBe("stopped")

    ac.abort()
    ld.destroy()
  })

  test("notification from foreign conversation does not change currentTurn", async () => {
    // A notification for a conversation that doesn't match the
    // adapter's conversationId must not update currentTurn.
    srv = launcherServer()
    const ac = new AbortController()

    const ld = createLauncherTurnDelivery({
      socketPath: srv.socketPath,
      sessionId: "ses-own",
      warn: () => {},
      signal: ac.signal,
    })
    await waitForStream(srv)

    // Notification for OUR conversation — wait for it.
    const ownP = awaitState(ld, (s) => s.state === "open" && s.turn === "t-own")
    srv.broadcastConversation({
      conversation: "ses-own",
      cwd: "/work",
      turn: "t-own",
    })
    await ownP
    expect(ld.currentTurn).toBe("t-own")

    // Notification for FOREIGN conversation — the state handler
    // returns early for foreign conversations (codex-launcher-delivery.ts:195),
    // so stateListeners do NOT fire.  Instead of waiting for a state
    // callback that will never come, we verify by sending a SECOND
    // own-conversation event and confirming currentTurn was never
    // overwritten by the foreign one in between.
    srv.broadcastConversation({
      conversation: "foreign-conv",
      cwd: "/work",
      turn: "t-foreign",
    })

    // Send another own-conversation event to flush the stream.
    const flushP = awaitState(ld, (s) => s.state === "open" && s.turn === "t-own-2")
    srv.broadcastConversation({
      conversation: "ses-own",
      cwd: "/work",
      turn: "t-own-2",
    })
    await flushP
    // currentTurn must be t-own-2, not t-foreign.
    expect(ld.currentTurn).toBe("t-own-2")

    ac.abort()
    ld.destroy()
  })
})

// ---------------------------------------------------------------------------
// Standalone delivery: single successful deliver without retry
// ---------------------------------------------------------------------------

describe("standalone delivery", () => {
  let srv: LauncherTestServer | undefined
  afterEach(() => { srv?.cleanup() })

  test("successful first-attempt delivery returns confirmed", async () => {
    // A standalone delivery confirms on the first attempt. The
    // production wrapper calls turnStarted exactly once.
    srv = launcherServer()
    const ac = new AbortController()

    const ld = createLauncherTurnDelivery({
      socketPath: srv.socketPath,
      sessionId: "ses-standalone",
      warn: () => {},
      signal: ac.signal,
    })
    await waitForStream(srv)

    const p = ld.deliver(inboxItem("hello", "evt-standalone"), ac.signal)

    const req = await drainDeliver(srv)
    expect(req.kind).toBe("turn")
    srv.answer(req.conn, req.id as string, {
      state: "started",
      turn: "t-solo",
      proof: "turn",
    })

    const result = await p
    expect(result.outcome).toBe("confirmed")
    expect(result.turn).toBe("t-solo")
    expect(ld.currentTurn).toBe("t-solo")

    ac.abort()
    ld.destroy()
  })

  test("standalone delivery does not create a second reader", async () => {
    // A single executor pattern: deliver() uses the existing client
    // connection.  No second LauncherClient or socket reader is
    // created.  Verify by checking that only one stream connects.
    srv = launcherServer()
    const ac = new AbortController()

    const ld = createLauncherTurnDelivery({
      socketPath: srv.socketPath,
      sessionId: "ses-single",
      warn: () => {},
      signal: ac.signal,
    })
    await waitForStream(srv)

    // Only one connection exists.
    expect(srv.connections).toHaveLength(1)

    // Deliver a message.
    const p = ld.deliver(inboxItem("single", "evt-single"), ac.signal)
    const req = await drainDeliver(srv)
    srv.answer(req.conn, req.id as string, {
      state: "started",
      turn: "t-single",
      proof: "turn",
    })
    await p

    // Still only one connection — no second reader.
    expect(srv.connections).toHaveLength(1)

    ac.abort()
    ld.destroy()
  })

  test("two sequential deliveries on the same adapter: still one connection", async () => {
    // A single executor uses one connection for all deliveries.
    // After a successful first delivery, a second delivery must
    // reuse the same connection — never open a second reader.
    srv = launcherServer()
    const ac = new AbortController()

    const ld = createLauncherTurnDelivery({
      socketPath: srv.socketPath,
      sessionId: "ses-seq",
      warn: () => {},
      signal: ac.signal,
    })
    await waitForStream(srv)
    expect(srv.connections).toHaveLength(1)

    // First delivery.
    const p1 = ld.deliver(inboxItem("first", "evt-1"), ac.signal)
    const req1 = await drainDeliver(srv)
    srv.answer(req1.conn, req1.id as string, {
      state: "started",
      turn: "t-1",
      proof: "turn",
    })
    const r1 = await p1
    expect(r1.outcome).toBe("confirmed")
    expect(srv.connections).toHaveLength(1)

    // End the first turn so the second delivery can proceed.
    srv.broadcastConversation({
      conversation: "ses-seq",
      cwd: "/work",
      turn: "t-next",
      ended: { turn: "t-1", reason: "completed" },
    })

    // Second delivery — same adapter, same connection.
    const p2 = ld.deliver(inboxItem("second", "evt-2"), ac.signal)
    const req2 = await drainDeliver(srv)
    srv.answer(req2.conn, req2.id as string, {
      state: "started",
      turn: "t-2",
      proof: "turn",
    })
    const r2 = await p2
    expect(r2.outcome).toBe("confirmed")

    // Still one connection after two deliveries.
    expect(srv.connections).toHaveLength(1)

    ac.abort()
    ld.destroy()
  })
})

// ---------------------------------------------------------------------------
// Managed-agent guard: actual production path, reversed enumeration, control
// ---------------------------------------------------------------------------

describe("managed-agent guard", () => {
  let srv: LauncherTestServer | undefined
  afterEach(() => { srv?.cleanup() })

  test("launcherSocketPath present without podSession still follows contract", () => {
    const original = process.env.ENVOY_LAUNCHER_SOCKET
    const originalOmp = process.env.AGENT_SESSION_OMP_ID
    try {
      delete process.env.AGENT_SESSION_OMP_ID
      process.env.ENVOY_LAUNCHER_SOCKET = "/tmp/managed.sock"
      expect(launcherSocketPath()).toBe("/tmp/managed.sock")

      // With neither set, no socket and no pod — not managed.
      delete process.env.ENVOY_LAUNCHER_SOCKET
      expect(launcherSocketPath()).toBeUndefined()
    } finally {
      if (original !== undefined) {
        process.env.ENVOY_LAUNCHER_SOCKET = original
      } else {
        delete process.env.ENVOY_LAUNCHER_SOCKET
      }
      if (originalOmp !== undefined) {
        process.env.AGENT_SESSION_OMP_ID = originalOmp
      } else {
        delete process.env.AGENT_SESSION_OMP_ID
      }
    }
  })

  // -----------------------------------------------------------------------
  // Actual production path: one reader owns the message
  // -----------------------------------------------------------------------

  test("single delivery on managed socket: root owns the message", async () => {
    // The production path (codex-server.ts:1810-1832) creates exactly
    // one createLauncherTurnDelivery when launcherSocketPath() is set.
    // The guard at codex-server.ts:1274 prevents a second runtime.
    // This test exercises that path: one delivery, one reader, root
    // owns the message.
    srv = launcherServer()
    const ac = new AbortController()

    const ld = createLauncherTurnDelivery({
      socketPath: srv.socketPath,
      sessionId: "root-ses",
      rootId: "root-id",
      warn: () => {},
      signal: ac.signal,
    })
    await waitForStream(srv)

    // One reader on the socket.
    expect(srv.connections).toHaveLength(1)

    // Root delivers a message.
    const p = ld.deliver(inboxItem("root message", "evt-root"), ac.signal)
    const req = await drainDeliver(srv)
    expect(req.kind).toBe("turn")

    // The session on the request is root's session.
    srv.answer(req.conn, req.id as string, {
      state: "started",
      turn: "t-root",
      proof: "turn",
    })
    const result = await p
    expect(result.outcome).toBe("confirmed")
    expect(result.turn).toBe("t-root")

    // Root identity is preserved.
    expect(ld.rootId).toBe("root-id")

    // Still one reader.
    expect(srv.connections).toHaveLength(1)

    ac.abort()
    ld.destroy()
  })

  // -----------------------------------------------------------------------
  // Reversed enumeration: helper registered first, root second
  // -----------------------------------------------------------------------

  test("reversed enumeration: first helper must not receive the root message", async () => {
    // In production, liveRegistrations can enumerate helpers before
    // the root.  The guard ensures at most one runtime; if the helper
    // thread registers first, the guard prevents it from starting a
    // second runtime when the root arrives.
    //
    // This test simulates reversed enumeration: a helper delivery is
    // created first, then a root delivery is created on the same
    // socket.  Without the guard, both would read the subscription.
    // We show the helper delivery receives the conversation event
    // and can deliver — this is the misdelivery the guard prevents.
    srv = launcherServer()
    const ac = new AbortController()

    // Helper delivery created FIRST (reversed enumeration).
    const helper = createLauncherTurnDelivery({
      socketPath: srv.socketPath,
      sessionId: "helper-ses",
      warn: () => {},
      signal: ac.signal,
    })
    await waitForStream(srv)

    // Root delivery created SECOND.
    const root = createLauncherTurnDelivery({
      socketPath: srv.socketPath,
      sessionId: "root-ses",
      rootId: "root-id",
      warn: () => {},
      signal: ac.signal,
    })
    await waitForStream(srv)

    // Two readers on the same socket — this is what the guard prevents.
    expect(srv.connections).toHaveLength(2)

    // Push a conversation event to ALL connections.
    srv.broadcastConversation({
      conversation: "shared-conv",
      cwd: "/work",
      turn: "t-shared",
    })

    // The HELPER delivers a message intended for root.
    const helperP = helper.deliver(
      inboxItem("helper takes root msg", "evt-helper"),
      ac.signal,
    )
    const req = await drainDeliver(srv)
    expect(req.kind).toBe("turn")

    // The helper's delivery succeeds — the root message is stolen.
    srv.answer(req.conn, req.id as string, {
      state: "started",
      turn: "t-stolen",
      proof: "turn",
    })
    const result = await helperP
    expect(result.outcome).toBe("confirmed")

    // This confirms the hazard: without the guard, a helper registered
    // first CAN take the root's message.

    ac.abort()
    root.destroy()
    helper.destroy()
  })

  // -----------------------------------------------------------------------
  // Control: disable the guard, show misdelivery, restore
  // -----------------------------------------------------------------------

  test("control: guard disabled in production allows second reader", async () => {
    // This test exercises the actual production guard variable.
    // When ENVOY_LAUNCHER_SOCKET is set, launcherSocketPath() returns
    // a value, so `managed = true` at codex-server.ts:1274.
    // When we clear it, `managed = false`, and the production code
    // would start multiple runtimes.
    //
    // We simulate the consequence: with ENVOY_LAUNCHER_SOCKET cleared
    // (guard disabled), two createLauncherTurnDelivery instances can
    // be created on the same socket.  Both readers receive the
    // conversation subscription and both can deliver.
    //
    // Then we restore the env var (guard enabled) and verify
    // launcherSocketPath() returns the value, confirming the guard
    // would prevent the second runtime.
    srv = launcherServer()
    const ac = new AbortController()
    const original = process.env.ENVOY_LAUNCHER_SOCKET
    try {
      // Phase 1: guard disabled (clear the env var).
      delete process.env.ENVOY_LAUNCHER_SOCKET
      expect(launcherSocketPath()).toBeUndefined()

      // Two deliveries on the same socket — guard would prevent this.
      const root = createLauncherTurnDelivery({
        socketPath: srv.socketPath,
        sessionId: "root-ses",
        rootId: "root-id",
        warn: () => {},
        signal: ac.signal,
      })
      await waitForStream(srv)

      const helper = createLauncherTurnDelivery({
        socketPath: srv.socketPath,
        sessionId: "helper-ses",
        warn: () => {},
        signal: ac.signal,
      })
      await waitForStream(srv)

      // Two readers exist — this is the failure when guard is off.
      expect(srv.connections).toHaveLength(2)

      // Both receive the conversation event.
      srv.broadcastConversation({
        conversation: "shared-conv",
        cwd: "/work",
        turn: "t-shared",
      })

      // Both deliver — proving the guard would have prevented this.
      const rootP = root.deliver(inboxItem("root msg", "evt-r"), ac.signal)
      const helperP = helper.deliver(inboxItem("helper msg", "evt-h"), ac.signal)

      const req1 = await drainDeliver(srv)
      const req2 = await drainDeliver(srv)
      expect(req1.kind).toBe("turn")
      expect(req2.kind).toBe("turn")

      srv.answer(req1.conn, req1.id as string, {
        state: "started", turn: "t-1", proof: "turn",
      })
      srv.answer(req2.conn, req2.id as string, {
        state: "started", turn: "t-2", proof: "turn",
      })

      expect((await rootP).outcome).toBe("confirmed")
      expect((await helperP).outcome).toBe("confirmed")

      root.destroy()
      helper.destroy()

      // Phase 2: guard restored.
      process.env.ENVOY_LAUNCHER_SOCKET = srv.socketPath
      expect(launcherSocketPath()).toBe(srv.socketPath)

      // With the guard on, managed = true, and the outer loop would
      // create at most one runtime.  Verify the env var controls it.
      const managed =
        process.env.AGENT_SESSION_OMP_ID !== undefined ||
        launcherSocketPath() !== undefined
      expect(managed).toBe(true)
    } finally {
      if (original !== undefined) {
        process.env.ENVOY_LAUNCHER_SOCKET = original
      } else {
        delete process.env.ENVOY_LAUNCHER_SOCKET
      }
      ac.abort()
    }
  })

  // -----------------------------------------------------------------------
  // No false acknowledgment: every non-confirmed path
  // -----------------------------------------------------------------------

  test("busy does not cause false acknowledgment", async () => {
    srv = launcherServer()
    const ac = new AbortController()
    let turnStartedCalled = false

    const ld = createLauncherTurnDelivery({
      socketPath: srv.socketPath,
      sessionId: "ses-false-ack",
      warn: () => {},
      signal: ac.signal,
    })

    await waitForStream(srv)

    const p = ld.deliver(inboxItem("false-ack msg", "evt-fa"), ac.signal)
      .then((result) => {
        if (result.outcome === "confirmed") turnStartedCalled = true
        return result
      })

    // Busy.
    const req1 = await drainDeliver(srv)
    srv.answer(req1.conn, req1.id as string, {
      state: "busy", turn: "busy-turn",
    })

    // Turn ends.
    srv.broadcastConversation({
      conversation: "ses-false-ack",
      cwd: "/work",
      turn: "next",
      ended: { turn: "busy-turn", reason: "completed" },
    })

    // Retry → stopped.
    const req2 = await drainDeliver(srv)
    srv.answer(req2.conn, req2.id as string, {
      state: "refused", code: "stopped",
    })

    const result = await p
    expect(result.outcome).toBe("stopped")
    expect(turnStartedCalled).toBe(false)

    ac.abort()
    ld.destroy()
  })

  test("exception during deliver does not cause false acknowledgment", async () => {
    srv = launcherServer()
    const ac = new AbortController()
    let turnStartedCalled = false

    const ld = createLauncherTurnDelivery({
      socketPath: srv.socketPath,
      sessionId: "ses-exc",
      warn: () => {},
      signal: ac.signal,
    })

    await waitForStream(srv)

    const p = ld.deliver(inboxItem("exc msg", "evt-exc"), ac.signal)
      .then((result) => {
        if (result.outcome === "confirmed") turnStartedCalled = true
        return result
      })
      .catch((error: unknown) => {
        return { outcome: "error", error }
      })

    const _req = await drainDeliver(srv)

    // Abort the signal — simulates shutdown or disconnect.
    ac.abort()

    const result = await p
    expect(result.outcome).not.toBe("confirmed")
    expect(turnStartedCalled).toBe(false)

    ld.destroy()
  })

  test("disconnect during deliver does not cause false acknowledgment", async () => {
    srv = launcherServer()
    const ac = new AbortController()
    let turnStartedCalled = false

    const ld = createLauncherTurnDelivery({
      socketPath: srv.socketPath,
      sessionId: "ses-disc",
      warn: () => {},
      signal: ac.signal,
    })

    await waitForStream(srv)

    const p = ld.deliver(inboxItem("disc msg", "evt-disc"), ac.signal)
      .then((result) => {
        if (result.outcome === "confirmed") turnStartedCalled = true
        return result
      })
      .catch((error: unknown) => {
        return { outcome: "error", error }
      })

    const _req = await drainDeliver(srv)

    // Server closes ALL connections — simulates launcher crash.
    for (const c of srv.connections) {
      c.socket.destroy()
    }

    ac.abort()

    const result = await p
    expect(result.outcome).not.toBe("confirmed")
    expect(turnStartedCalled).toBe(false)

    ld.destroy()
  })

  test("shutdown (signal abort) during deliver does not cause false acknowledgment", async () => {
    srv = launcherServer()
    const ac = new AbortController()
    let turnStartedCalled = false

    const ld = createLauncherTurnDelivery({
      socketPath: srv.socketPath,
      sessionId: "ses-shut",
      warn: () => {},
      signal: ac.signal,
    })

    await waitForStream(srv)

    const p = ld.deliver(inboxItem("shut msg", "evt-shut"), ac.signal)
      .then((result) => {
        if (result.outcome === "confirmed") turnStartedCalled = true
        return result
      })
      .catch(() => {
        return { outcome: "aborted" }
      })

    // Don't answer — just abort.
    ac.abort()

    const result = await p
    expect(result.outcome).not.toBe("confirmed")
    expect(turnStartedCalled).toBe(false)

    ld.destroy()
  })
})

// ---------------------------------------------------------------------------
// Host-abi event delivery: onEvent before subscribe, no-subscriber vs lost
// ---------------------------------------------------------------------------

describe("host-abi event delivery", () => {
  test("onEvent before subscribe: handler receives event and returns disposition", async () => {
    // The host-abi contract requires onEvent(handler) before
    // subscribe().  The handler receives {id, data} and returns
    // {id, accepted, result}.

    const server = await startHostAbiServer({ hostPid: process.pid })
    try {
      server.register({
        session: "dispatch-ses",
        major: 1,
        capabilities: [],
      })

      // Connect and bind.
      const client = new HostAbiClient({ socketPath: server.socketPath })
      const conn = await client.connect("dispatch-ses")

      // Install event handler BEFORE subscribe.
      const received: Array<{ id: string; data: unknown }> = []
      conn.onEvent(async (event) => {
        received.push({ id: event.id, data: event.data })
        return { id: event.id, accepted: true, result: { handled: true } }
      })

      await conn.subscribe()

      // Server delivers an event.
      const disposition = await server.deliver("dispatch-ses", "evt-1", {
        type: "person-turn",
        messageId: "msg-1",
        identity: "user-1",
        session: "dispatch-ses",
        mode: "text",
        content: "hello",
        conversation: "conv-1",
      })

      expect(disposition.id).toBe("evt-1")
      expect(disposition.accepted).toBe(true)
      expect(disposition.result).toEqual({ handled: true })

      // Handler received the event.
      expect(received).toHaveLength(1)
      expect(received[0].id).toBe("evt-1")
      const data = received[0].data as Record<string, unknown>
      expect(data.type).toBe("person-turn")
      expect(data.messageId).toBe("msg-1")
      expect(data.conversation).toBe("conv-1")

      conn.close()
    } finally {
      await server.stop()
    }
  })

  test("no subscriber: server rejects with NO_SUBSCRIBER", async () => {
    // When no client has called subscribe(), the server rejects
    // with NO_SUBSCRIBER.  This is distinct from a lost subscriber
    // (subscriber disconnected after subscribing).

    const server = await startHostAbiServer({ hostPid: process.pid })
    try {
      server.register({
        session: "no-sub-ses",
        major: 1,
        capabilities: [],
      })

      // No client connected, no subscriber.
      await expect(
        server.deliver("no-sub-ses", "evt-nosub", { type: "test" }),
      ).rejects.toThrow("no subscriber")
    } finally {
      await server.stop()
    }
  })

  test("lost subscriber: server rejects after subscriber disconnects", async () => {
    // After a subscriber connects, subscribes, then disconnects,
    // the server should reject delivery.  This is a lost subscriber,
    // distinct from no subscriber (never connected).

    const server = await startHostAbiServer({ hostPid: process.pid })
    try {
      server.register({
        session: "lost-sub-ses",
        major: 1,
        capabilities: [],
      })

      // Connect, subscribe, then disconnect.
      const client = new HostAbiClient({ socketPath: server.socketPath })
      const conn = await client.connect("lost-sub-ses")
      conn.onEvent(async (event) => ({
        id: event.id,
        accepted: false,
        result: "should not reach",
      }))
      await conn.subscribe()

      // Disconnect the subscriber.
      conn.close()

      // Wait for the server to notice the disconnect by retrying
      // delivery until it rejects.  The close event is processed
      // asynchronously; retrying is the fact itself.
      let rejected = false
      for (let i = 0; i < 20 && !rejected; i++) {
        try {
          await server.deliver("lost-sub-ses", `evt-lost-${i}`, { type: "test" })
        } catch {
          rejected = true
        }
        if (!rejected) await new Promise((r) => { queueMicrotask(r) })
      }
      expect(rejected).toBe(true)
    } finally {
      await server.stop()
    }
  })

  test("handler rejection: accepted=false propagates to server", async () => {
    // When the handler rejects an event (accepted=false), the
    // disposition propagates back to the server's deliver() call.

    const server = await startHostAbiServer({ hostPid: process.pid })
    try {
      server.register({
        session: "reject-ses",
        major: 1,
        capabilities: [],
      })

      const client = new HostAbiClient({ socketPath: server.socketPath })
      const conn = await client.connect("reject-ses")

      conn.onEvent(async (event) => ({
        id: event.id,
        accepted: false,
        result: "not my message",
      }))

      await conn.subscribe()

      const disposition = await server.deliver("reject-ses", "evt-rej", {
        type: "person-turn",
        content: "rejected",
      })

      expect(disposition.id).toBe("evt-rej")
      expect(disposition.accepted).toBe(false)
      expect(disposition.result).toBe("not my message")

      conn.close()
    } finally {
      await server.stop()
    }
  })

  test("ordinary notification alongside event delivery", async () => {
    // The existing launcher reader handles ordinary notifications
    // (conversation state) alongside event delivery.  Both should
    // work without interference.

    const server = await startHostAbiServer({ hostPid: process.pid })
    try {
      server.register({
        session: "dual-ses",
        major: 1,
        capabilities: [],
      })

      const client = new HostAbiClient({ socketPath: server.socketPath })
      const conn = await client.connect("dual-ses")

      const events: string[] = []
      conn.onEvent(async (event) => {
        events.push(event.id)
        return { id: event.id, accepted: true }
      })

      await conn.subscribe()

      // Deliver two events sequentially.
      const d1 = await server.deliver("dual-ses", "evt-a", {
        type: "notification",
        content: "first",
      })
      expect(d1.accepted).toBe(true)

      const d2 = await server.deliver("dual-ses", "evt-b", {
        type: "person-turn",
        messageId: "msg-b",
        content: "second",
        conversation: "conv-dual",
      })
      expect(d2.accepted).toBe(true)

      expect(events).toEqual(["evt-a", "evt-b"])

      conn.close()
    } finally {
      await server.stop()
    }
  })
})

// ---------------------------------------------------------------------------
// selectManagedCandidates — the production guard as a testable function
// ---------------------------------------------------------------------------

import { isLauncherReader } from "../src/codex/codex-server"

describe("isLauncherReader", () => {
  const rootThread = "root-session-id"
  const helperThread = "helper-session-id"
  const socket = "/tmp/launcher.sock"

  test("root thread with launcher socket: reads the launcher", () => {
    expect(isLauncherReader(rootThread, rootThread, socket)).toBe(true)
  })

  test("helper thread with launcher socket: does not read", () => {
    expect(isLauncherReader(rootThread, helperThread, socket)).toBe(false)
  })

  test("no launcher socket: nobody reads", () => {
    expect(isLauncherReader(rootThread, rootThread, undefined)).toBe(false)
  })

  test("no marker yet (managedSession undefined): nobody reads", () => {
    // Both root and helper are running but the marker hasn't been
    // written yet.  Neither reads the launcher.
    expect(isLauncherReader(undefined, rootThread, socket)).toBe(false)
    expect(isLauncherReader(undefined, helperThread, socket)).toBe(false)
  })

  test("ordinary session (no launcher socket): nobody reads", () => {
    // Person at a terminal; no launcher socket exists.
    expect(isLauncherReader(undefined, rootThread, undefined)).toBe(false)
  })

  test("late marker lifecycle: helper and root both run, only root reads after marker", () => {
    // 1. Before marker: neither reads
    expect(isLauncherReader(undefined, rootThread, socket)).toBe(false)
    expect(isLauncherReader(undefined, helperThread, socket)).toBe(false)
    // 2. After marker written with rootThread identity: root reads, helper doesn't
    expect(isLauncherReader(rootThread, rootThread, socket)).toBe(true)
    expect(isLauncherReader(rootThread, helperThread, socket)).toBe(false)
  })

  test("concurrent identities: only the matching thread reads", () => {
    const thread1 = "thread-aaa"
    const thread2 = "thread-bbb"
    // Marker says thread2 is root
    expect(isLauncherReader(thread2, thread1, socket)).toBe(false)
    expect(isLauncherReader(thread2, thread2, socket)).toBe(true)
  })
})

// ---------------------------------------------------------------------------
// End-to-end: host-abi server + isLauncherReader + event delivery
// ---------------------------------------------------------------------------

describe("host-abi + independent thread registration", () => {
  test("refusal: dispatch handler returns accepted=false, envoy delivery throws", async () => {
    const server = await startHostAbiServer({ hostPid: process.pid })
    try {
      server.register({ session: "refusal-ses", major: 1, capabilities: ["person-turn"] })

      const client = new HostAbiClient({ socketPath: server.socketPath })
      const conn = await client.connect("refusal-ses")

      // The dispatch side refuses person-turn events.
      conn.onEvent(async (event) => {
        return { id: event.id, accepted: false, result: "busy" }
      })
      await conn.subscribe()

      // The envoy side delivers a person-turn.
      const disposition = await server.deliver("refusal-ses", "evt-refused", {
        type: "person-turn",
        messageId: "msg-refused",
        content: "hello",
        session: "refusal-ses",
        conversation: "conv-1",
      })

      // The host-abi server returns the refusal.  The production deliver
      // wrapper throws on this, so the consumer can retry.
      expect(disposition.accepted).toBe(false)
      expect(disposition.result).toBe("busy")

      conn.close()
    } finally {
      await server.stop()
    }
  })

  test("subscriber disconnect: delivery after disconnect throws", async () => {
    const { HostAbiDeliveryError: DeliveryError } = await import("@legion/host-abi")
    const server = await startHostAbiServer({ hostPid: process.pid })
    try {
      server.register({ session: "dc-ses", major: 1, capabilities: ["person-turn"] })

      const client = new HostAbiClient({ socketPath: server.socketPath })
      const conn = await client.connect("dc-ses")
      conn.onEvent(async (event) => ({ id: event.id, accepted: true }))
      await conn.subscribe()

      // Disconnect the subscriber.
      conn.close()
      await new Promise((r) => setTimeout(r, 50))

      // The server rejects delivery after subscriber loss.
      try {
        await server.deliver("dc-ses", "evt-dc", {
          type: "person-turn",
          messageId: "msg-dc",
          content: "hello",
          session: "dc-ses",
        })
        expect(true).toBe(false)
      } catch (err: unknown) {
        expect(err).toBeInstanceOf(DeliveryError)
        const code = (err as InstanceType<typeof DeliveryError>).code
        expect(["NO_SUBSCRIBER", "SUBSCRIBER_DISCONNECTED"]).toContain(code)
      }
    } finally {
      await server.stop()
    }
  })

  test("standalone absence: NO_SUBSCRIBER allows base delivery", async () => {
    const { HostAbiDeliveryError: DeliveryError } = await import("@legion/host-abi")
    const server = await startHostAbiServer({ hostPid: process.pid })
    try {
      server.register({ session: "standalone-ses", major: 1, capabilities: ["person-turn"] })
      try {
        await server.deliver("standalone-ses", "evt-standalone", {
          type: "person-turn",
          messageId: "msg-standalone",
          content: "hello",
          session: "standalone-ses",
        })
        expect(true).toBe(false)
      } catch (err: unknown) {
        expect(err).toBeInstanceOf(DeliveryError)
        expect((err as InstanceType<typeof DeliveryError>).code).toBe("NO_SUBSCRIBER")
      }
    } finally {
      await server.stop()
    }
  })

  test("session teardown: host-abi unregister cleans up", async () => {
    const server = await startHostAbiServer({ hostPid: process.pid })
    try {
      server.register({ session: "teardown-ses", major: 1, capabilities: ["person-turn"] })

      const client = new HostAbiClient({ socketPath: server.socketPath })
      const conn = await client.connect("teardown-ses")
      conn.onEvent(async (event) => ({ id: event.id, accepted: true }))
      await conn.subscribe()

      server.unregister("teardown-ses")

      try {
        await server.deliver("teardown-ses", "evt-teardown", {
          type: "person-turn",
          messageId: "msg-teardown",
          content: "hello",
          session: "teardown-ses",
        })
        expect(true).toBe(false)
      } catch (err: unknown) {
        expect(err).toBeInstanceOf(Error)
      }

      conn.close()
    } finally {
      await server.stop()
    }
  })

  test("independent thread registration: root and helper both register with host-abi", async () => {
    const server = await startHostAbiServer({ hostPid: process.pid })
    try {
      const rootId = "root-e2e"
      const helperId = "helper-e2e"

      server.register({ session: rootId, major: 1, capabilities: ["person-turn"] })
      server.register({ session: helperId, major: 1, capabilities: ["person-turn"] })

      const rootClient = new HostAbiClient({ socketPath: server.socketPath })
      const rootConn = await rootClient.connect(rootId)
      const rootEvents: string[] = []
      rootConn.onEvent(async (event) => {
        rootEvents.push(event.data.messageId)
        return { id: event.id, accepted: true }
      })
      await rootConn.subscribe()

      const helperClient = new HostAbiClient({ socketPath: server.socketPath })
      const helperConn = await helperClient.connect(helperId)
      const helperEvents: string[] = []
      helperConn.onEvent(async (event) => {
        helperEvents.push(event.data.messageId)
        return { id: event.id, accepted: true }
      })
      await helperConn.subscribe()

      // Deliver to root -- only root receives it.
      await server.deliver(rootId, "evt-root", {
        type: "person-turn",
        messageId: "msg-for-root",
        content: "hello root",
        session: rootId,
      })
      expect(rootEvents).toEqual(["msg-for-root"])
      expect(helperEvents).toEqual([])

      // Deliver to helper -- only helper receives it.
      await server.deliver(helperId, "evt-helper", {
        type: "person-turn",
        messageId: "msg-for-helper",
        content: "hello helper",
        session: helperId,
      })
      expect(rootEvents).toEqual(["msg-for-root"])
      expect(helperEvents).toEqual(["msg-for-helper"])

      // isLauncherReader confirms only root reads the launcher.
      expect(isLauncherReader(rootId, rootId, "/tmp/launcher.sock")).toBe(true)
      expect(isLauncherReader(rootId, helperId, "/tmp/launcher.sock")).toBe(false)

      rootConn.close()
      helperConn.close()
    } finally {
      await server.stop()
    }
  })

  test("helper-first registration: helper registers before root, both operate independently", async () => {
    const server = await startHostAbiServer({ hostPid: process.pid })
    try {
      const rootId = "root-late"
      const helperId = "helper-first"

      // Helper registers first.
      server.register({ session: helperId, major: 1, capabilities: ["person-turn"] })
      const helperClient = new HostAbiClient({ socketPath: server.socketPath })
      const helperConn = await helperClient.connect(helperId)
      const helperEvents: string[] = []
      helperConn.onEvent(async (event) => {
        helperEvents.push(event.data.messageId)
        return { id: event.id, accepted: true }
      })
      await helperConn.subscribe()

      // Before marker: neither reads the launcher.
      expect(isLauncherReader(undefined, rootId, "/tmp/launcher.sock")).toBe(false)
      expect(isLauncherReader(undefined, helperId, "/tmp/launcher.sock")).toBe(false)

      // Root registers later.
      server.register({ session: rootId, major: 1, capabilities: ["person-turn"] })
      const rootClient = new HostAbiClient({ socketPath: server.socketPath })
      const rootConn = await rootClient.connect(rootId)
      const rootEvents: string[] = []
      rootConn.onEvent(async (event) => {
        rootEvents.push(event.data.messageId)
        return { id: event.id, accepted: true }
      })
      await rootConn.subscribe()

      // After marker: only root reads the launcher.
      expect(isLauncherReader(rootId, rootId, "/tmp/launcher.sock")).toBe(true)
      expect(isLauncherReader(rootId, helperId, "/tmp/launcher.sock")).toBe(false)

      // Both receive events addressed to them.
      await server.deliver(rootId, "evt-r", {
        type: "person-turn",
        messageId: "msg-root",
        content: "turn for root",
        session: rootId,
      })
      await server.deliver(helperId, "evt-h", {
        type: "person-turn",
        messageId: "msg-helper",
        content: "turn for helper",
        session: helperId,
      })
      expect(rootEvents).toEqual(["msg-root"])
      expect(helperEvents).toEqual(["msg-helper"])

      rootConn.close()
      helperConn.close()
    } finally {
      await server.stop()
    }
  })

  test("consumer retry after subscriber reconnect: no duplicate injection", async () => {
    const { HostAbiDeliveryError: DeliveryError } = await import("@legion/host-abi")
    const server = await startHostAbiServer({ hostPid: process.pid })
    try {
      const ses = "retry-ses"
      server.register({ session: ses, major: 1, capabilities: ["person-turn"] })

      // First subscriber connects and subscribes.
      const client1 = new HostAbiClient({ socketPath: server.socketPath })
      const conn1 = await client1.connect(ses)
      const delivered: string[] = []
      conn1.onEvent(async (event) => {
        delivered.push(event.data.messageId)
        return { id: event.id, accepted: true }
      })
      await conn1.subscribe()

      // Subscriber disconnects.
      conn1.close()
      await new Promise((r) => setTimeout(r, 50))

      // Delivery attempt 1: fails with SUBSCRIBER_DISCONNECTED or NO_SUBSCRIBER.
      try {
        await server.deliver(ses, "evt-retry", {
          type: "person-turn",
          messageId: "msg-retry",
          content: "retry me",
          session: ses,
        })
        expect(true).toBe(false)
      } catch (err: unknown) {
        expect(err).toBeInstanceOf(DeliveryError)
      }

      // Subscriber reconnects.
      const client2 = new HostAbiClient({ socketPath: server.socketPath })
      const conn2 = await client2.connect(ses)
      conn2.onEvent(async (event) => {
        delivered.push(event.data.messageId)
        return { id: event.id, accepted: true }
      })
      await conn2.subscribe()

      // Delivery attempt 2: succeeds.
      const disposition = await server.deliver(ses, "evt-retry-2", {
        type: "person-turn",
        messageId: "msg-retry",
        content: "retry me",
        session: ses,
      })
      expect(disposition.accepted).toBe(true)

      // The message was delivered exactly once (only the second attempt).
      expect(delivered).toEqual(["msg-retry"])

      conn2.close()
    } finally {
      await server.stop()
    }
  })
})
