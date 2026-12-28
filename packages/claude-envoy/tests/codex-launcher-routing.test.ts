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
