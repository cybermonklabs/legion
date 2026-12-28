/**
 * Busy-lead routing: two threads (lead + helper) on one app server must
 * deliver messages to their OWN conversation, never to the other's.
 *
 * The launcher socket multiplexes conversation state for EVERY conversation.
 * Before the fix, the first foreign state update rewrote conversationId,
 * and all subsequent delivers went to the wrong thread.
 *
 * These tests reproduce the incident with synthetic fixtures:
 *  - both orders of tool completions (lead first, helper first)
 *  - late/stale conversation-state arrivals
 *  - ordinary standalone (single-thread) behaviour
 *  - a control that proves misrouting IS detectable
 */
import { afterEach, describe, expect, test } from "bun:test"
import { createServer, type Socket } from "node:net"
import { join } from "node:path"
import { mkdtempSync, rmSync } from "node:fs"
import { tmpdir } from "node:os"
import type { ConversationState } from "@legion/envoy-client/launcher-client"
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

// ---------------------------------------------------------------------------
// Tests
// ---------------------------------------------------------------------------

describe("busy-lead routing: two threads sharing one launcher socket", () => {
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
// Authoritative root identity: conversation switch hijack prevention
// ---------------------------------------------------------------------------

describe("authoritative root identity: conversation switch cannot be hijacked", () => {
  let srv: LauncherTestServer | undefined
  afterEach(() => {
    srv?.cleanup()
    srv = undefined
  })

  /**
   * Core hijack scenario: after the launcher says "other-conversation",
   * an interleaved helper's state event arrives BEFORE the genuine
   * replacement.  The delivery adapter must NOT send the next deliver
   * to the helper's conversation.
   *
   * Sequence:
   *   1. Lead delivers → launcher refuses "other-conversation"
   *   2. Helper state event arrives (interleaved)
   *   3. Lead retries with the helper's conversation as candidate
   *   4. Launcher refuses that candidate with "other-conversation"
   *   5. Genuine replacement state event arrives
   *   6. Lead retries with the genuine conversation
   *   7. Launcher confirms
   *
   * The rootId ("root-lead") differs from the sessionId ("ses-lead")
   * and from both conversation IDs, proving that root identity is
   * tracked independently.
   */
  test("interleaved helper after other-conversation refusal cannot hijack delivery", async () => {
    srv = launcherServer()
    const ac = new AbortController()
    const warnings: string[] = []
    const warn = (t: string) => { warnings.push(t) }

    const lead = createLauncherTurnDelivery({
      socketPath: srv.socketPath,
      sessionId: "ses-lead",
      rootId: "root-lead",
      warn,
      signal: ac.signal,
    })

    // Verify rootId is tracked independently.
    expect(lead.rootId).toBe("root-lead")
    expect(lead.conversation).toBe("ses-lead")

    const { conn: leadConn } = await waitForStream(srv)

    // --- Step 1: lead delivers a message ---
    const deliverPromise = lead.deliver(
      inboxItem("message after /new", "evt-switch-1"),
      ac.signal,
    )
    const req1 = await drainDeliver(srv)
    expect(req1.conversation).toBe("ses-lead")

    // Launcher refuses: the conversation changed (after /new).
    srv.answer(req1.conn, req1.id as string, {
      state: "refused",
      code: "other-conversation",
    })

    // --- Step 2: helper state event arrives immediately (interleaved) ---
    // Give the event loop one tick so the deliver loop processes the
    // refusal and sets awaitingConversationSwitch before the state event.
    await new Promise((r) => setTimeout(r, 50))

    srv.pushConversation(leadConn, {
      conversation: "ses-helper-new",
      cwd: "/work/helper",
      turn: "helper-turn-99",
    })

    // Give the state event time to arrive.
    await new Promise((r) => setTimeout(r, 50))

    // --- Step 3: lead retries with the helper's conversation as candidate ---
    // The deliver loop retries after a 1s delay. Wait for it.
    const req2 = await drainDeliver(srv)
    // The candidate is the helper's conversation.
    expect(req2.conversation).toBe("ses-helper-new")

    // --- Step 4: launcher rejects the candidate ---
    srv.answer(req2.conn, req2.id as string, {
      state: "refused",
      code: "other-conversation",
    })

    // --- Step 5: genuine replacement state event arrives ---
    await new Promise((r) => setTimeout(r, 50))
    srv.pushConversation(leadConn, {
      conversation: "new-conv-for-lead",
      cwd: "/work/lead",
      turn: "lt-new-1",
    })

    // --- Step 6: lead retries with the genuine conversation ---
    const req3 = await drainDeliver(srv)
    expect(req3.conversation).toBe("new-conv-for-lead")

    // --- Step 7: launcher confirms ---
    srv.answer(req3.conn, req3.id as string, {
      state: "started",
      turn: "lt-new-2",
      proof: "turn",
    })

    const result = await deliverPromise
    expect(result.outcome).toBe("confirmed")
    expect(result.turn).toBe("lt-new-2")

    // Verify: the conversation is now the genuine replacement,
    // NOT the helper's conversation.
    expect(lead.conversation).toBe("new-conv-for-lead")
    // rootId is unchanged.
    expect(lead.rootId).toBe("root-lead")

    // Verify: the rejected candidate was logged.
    expect(warnings.some((w) => w.includes("candidate conversation ses-helper-new rejected"))).toBe(true)

    ac.abort()
    lead.destroy()
  })

  /**
   * Control: without the candidate gate, the first foreign state event
   * after "other-conversation" would be accepted immediately.  This test
   * proves the gate is active by showing the helper's conversation is
   * tried and rejected, then the genuine one succeeds.
   *
   * This is the "red" side: if the candidate validation is removed and
   * the old code (immediate accept) is restored, the wire request at
   * step 3 would go to "ses-helper-new" AND succeed (because the old
   * code would set conversationId directly), and step 4 would not exist.
   */
  test("control: delivery wire address tracks candidate rejection (red-green)", async () => {
    srv = launcherServer()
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

    // Deliver → refused other-conversation.
    const p = lead.deliver(inboxItem("control msg", "evt-ctrl-2"), ac.signal)
    const r1 = await drainDeliver(srv)
    srv.answer(r1.conn, r1.id as string, {
      state: "refused",
      code: "other-conversation",
    })

    await new Promise((r) => setTimeout(r, 50))

    // Helper state event (interleaved).
    srv.broadcastConversation({
      conversation: "ses-helper-new",
      cwd: "/helper",
    })
    await new Promise((r) => setTimeout(r, 50))

    // Retry: the wire MUST carry the candidate, NOT "ses-lead".
    const r2 = await drainDeliver(srv)
    expect(r2.conversation).toBe("ses-helper-new")

    // Launcher rejects the candidate.
    srv.answer(r2.conn, r2.id as string, {
      state: "refused",
      code: "other-conversation",
    })
    await new Promise((r) => setTimeout(r, 50))

    // Real replacement arrives.
    srv.broadcastConversation({
      conversation: "genuine-new",
      cwd: "/lead",
    })

    const r3 = await drainDeliver(srv)
    expect(r3.conversation).toBe("genuine-new")

    srv.answer(r3.conn, r3.id as string, {
      state: "started",
      turn: "gt-1",
      proof: "turn",
    })
    expect((await p).outcome).toBe("confirmed")
    expect(lead.conversation).toBe("genuine-new")
    expect(lead.rootId).toBe("root-lead")

    // The deliver loop never sent to the wrong conversation permanently.
    expect(warnings.some((w) => w.includes("candidate conversation ses-helper-new rejected"))).toBe(true)

    ac.abort()
    lead.destroy()
  })
})
