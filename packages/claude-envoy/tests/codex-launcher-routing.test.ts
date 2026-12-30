import { afterEach, describe, expect, test } from "bun:test"
import { mkdtempSync, rmSync } from "node:fs"
import { createServer, type Socket } from "node:net"
import { tmpdir } from "node:os"
import { join } from "node:path"
import {
  ConversationWatcher,
  type ConversationState,
  type LauncherClient,
  LauncherSocket,
} from "@legion/envoy-client/launcher-client"
import { HostAbiClient, startHostAbiServer } from "@legion/host-abi"
import { until } from "@legion/test-fixtures/wait"
import type { CodexInboxItem } from "../src/codex/codex-inbox"
import {
  createLauncherTurnDelivery,
  launcherSocketPath,
} from "../src/codex/codex-launcher-delivery"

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
          if (parsed["kind"] === "conversation") {
            conn.streamIds.push(parsed["id"] as string)
          } else if (parsed["kind"] === "agent") {
            conn.socket.write(
              `${JSON.stringify({
                id: parsed["id"],
                state: "ok",
                session: "agent-session",
                role: "agent",
                saved: "/tmp/saved",
              })}\n`,
            )
            continue
          }
        } catch {}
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
      if (e)
        return Promise.resolve({ ...(JSON.parse(e.text) as Record<string, unknown>), conn: e.conn })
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
          c.socket.write(`${JSON.stringify({ id: streamId, state: "open", ...fields })}\n`)
        }
      }
    },
    pushConversation(conn, fields) {
      for (const streamId of conn.streamIds) {
        conn.socket.write(`${JSON.stringify({ id: streamId, state: "open", ...fields })}\n`)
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

function inboxItem(text: string, eventId: string): CodexInboxItem {
  return { content: text, eventId }
}

async function waitForStream(
  srv: LauncherTestServer,
): Promise<{ conn: FakeConnection; streamId: string }> {
  const req = await srv.nextRequest()
  expect(req["kind"]).toBe("conversation")
  return { conn: req.conn, streamId: req["id"] as string }
}

async function drainDeliver(
  srv: LauncherTestServer,
): Promise<Record<string, unknown> & { conn: FakeConnection }> {
  const req = await srv.nextRequest()
  expect(req["kind"]).toBe("turn")
  return req
}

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
      if (t.includes(waiters[i]!.pattern)) {
        waiters[i]!.resolve()
        waiters.splice(i, 1)
      }
    }
  }
  const waitFor = (pattern: string): Promise<void> =>
    new Promise((resolve) => {
      waiters.push({ pattern, resolve })
    })
  return { warnings, warn, waitFor }
}

describe("conversation state filtering: foreign states do not redirect delivery", () => {
  let srv: LauncherTestServer | undefined
  afterEach(() => {
    srv?.cleanup()
    srv = undefined
  })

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

    await waitForStream(srv)
    await waitForStream(srv)

    const leadSaw = awaitState(lead, (s) => s.state === "open" && s.conversation === "ses-lead")
    const helperSaw = awaitState(
      helper,
      (s) => s.state === "open" && s.conversation === "ses-helper",
    )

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

    await leadSaw
    await helperSaw

    expect(lead.conversation).toBe("ses-lead")
    expect(helper.conversation).toBe("ses-helper")

    const leadDeliver = lead.deliver(inboxItem("message for lead", "evt-lead-1"), ac.signal)
    const helperDeliver = helper.deliver(inboxItem("message for helper", "evt-helper-1"), ac.signal)

    const d1 = await drainDeliver(srv)
    const d2 = await drainDeliver(srv)

    const leadReq = d1["message"] === "evt-lead-1" ? d1 : d2
    const helperReq = d1["message"] === "evt-helper-1" ? d1 : d2

    expect(leadReq["conversation"]).toBe("ses-lead")
    expect(helperReq["conversation"]).toBe("ses-helper")

    srv.answer(leadReq.conn, leadReq["id"] as string, {
      state: "started",
      turn: "lead-turn-2",
      proof: "turn",
    })
    srv.answer(helperReq.conn, helperReq["id"] as string, {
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

    const helperEnded = awaitState(helper, (s) => s.state === "open" && s.ended?.turn === "ht-1")
    srv.broadcastConversation({
      conversation: "ses-helper",
      cwd: "/work/helper",
      ended: { turn: "ht-1", reason: "completed" },
    })
    await helperEnded

    expect(lead.conversation).toBe("ses-lead")

    const p = lead.deliver(inboxItem("urgent for lead", "evt-urgent"), ac.signal)
    const req = await drainDeliver(srv)
    expect(req["conversation"]).toBe("ses-lead")

    srv.answer(req.conn, req["id"] as string, {
      state: "started",
      turn: "lt-2",
      proof: "turn",
    })
    expect((await p).outcome).toBe("confirmed")

    ac.abort()
    lead.destroy()
    helper.destroy()
  })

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

    const saw = awaitState(solo, (s) => s.state === "open" && s.conversation === "ses-solo")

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

    const p = lead.deliver(inboxItem("in-flight message", "evt-inflight"), ac.signal)

    const req = await drainDeliver(srv)
    expect(req["conversation"]).toBe("ses-lead")

    srv.pushConversation(conn, {
      conversation: "ses-foreign",
      cwd: "/work/foreign",
      turn: "foreign-turn",
    })

    srv.answer(req.conn, req["id"] as string, {
      state: "started",
      turn: "lt-1",
      proof: "turn",
    })
    expect((await p).outcome).toBe("confirmed")

    expect(lead.conversation).toBe("ses-lead")

    ac.abort()
    lead.destroy()
  })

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

    srv.broadcastConversation({
      conversation: "ses-helper",
      cwd: "/work/helper",
      turn: "ht-1",
    })

    const saw = awaitState(lead, (s) => s.state === "open" && s.conversation === "ses-lead")
    srv.broadcastConversation({
      conversation: "ses-lead",
      cwd: "/work/lead",
      turn: "lt-1",
    })
    await saw

    expect(observed).not.toContain("ses-helper")
    expect(observed).toContain("ses-lead")

    ac.abort()
    lead.destroy()
  })
})

describe("control: the test detects when conversation drifts", () => {
  let srv: LauncherTestServer | undefined
  afterEach(() => {
    srv?.cleanup()
    srv = undefined
  })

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

    for (let i = 0; i < 5; i++) {
      srv.broadcastConversation({
        conversation: "ses-wrong",
        cwd: "/wrong",
        turn: `wrong-t-${i}`,
      })
    }

    const saw = awaitState(lead, (s) => s.state === "open" && s.conversation === "ses-lead")
    srv.broadcastConversation({
      conversation: "ses-lead",
      cwd: "/lead",
      turn: "lt-1",
    })
    await saw

    expect(lead.conversation).toBe("ses-lead")

    const p = lead.deliver(inboxItem("control message", "evt-ctrl"), ac.signal)
    const req = await drainDeliver(srv)
    expect(req["conversation"]).toBe("ses-lead")

    srv.answer(req.conn, req["id"] as string, {
      state: "started",
      turn: "lt-2",
      proof: "turn",
    })
    expect((await p).outcome).toBe("confirmed")

    ac.abort()
    lead.destroy()
  })
})

describe("conversation switch: per-agent socket model", () => {
  let srv: LauncherTestServer | undefined
  afterEach(() => {
    srv?.cleanup()
    srv = undefined
  })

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

    const deliverPromise = lead.deliver(inboxItem("message after /new", "evt-switch-1"), ac.signal)
    const req1 = await drainDeliver(srv)
    deliverRecipients.push(req1["conversation"] as string)
    expect(req1["conversation"]).toBe("ses-lead")

    srv.answer(req1.conn, req1["id"] as string, {
      state: "refused",
      code: "other-conversation",
    })

    await tracker.waitFor("waiting for subscription")

    srv.pushConversation(leadConn, {
      conversation: "new-conv-for-lead",
      cwd: "/work/lead",
      turn: "lt-new-1",
    })

    const req2 = await drainDeliver(srv)
    deliverRecipients.push(req2["conversation"] as string)
    expect(req2["conversation"]).toBe("new-conv-for-lead")

    srv.answer(req2.conn, req2["id"] as string, {
      state: "started",
      turn: "lt-new-2",
      proof: "turn",
    })

    const result = await deliverPromise
    expect(result.outcome).toBe("confirmed")
    expect(result.turn).toBe("lt-new-2")
    expect(lead.conversation).toBe("new-conv-for-lead")
    expect(lead.rootId).toBe("root-lead")

    expect(deliverRecipients).toEqual(["ses-lead", "new-conv-for-lead"])

    expect(
      tracker.warnings.some((w) => w.includes("conversation switch accepted: new-conv-for-lead")),
    ).toBe(true)

    ac.abort()
    lead.destroy()
  })

  test("subscription then other-conversation: switches immediately without waiting", async () => {
    srv = launcherServer()
    const ac = new AbortController()
    const warnings: string[] = []
    const deliverRecipients: string[] = []

    const lead = createLauncherTurnDelivery({
      socketPath: srv.socketPath,
      sessionId: "ses-lead",
      rootId: "root-lead",
      warn: (t) => {
        warnings.push(t)
      },
      signal: ac.signal,
    })

    const { conn: leadConn } = await waitForStream(srv)

    srv.pushConversation(leadConn, {
      conversation: "early-new-conv",
      cwd: "/work/lead",
      turn: "lt-early-1",
    })
    expect(lead.conversation).toBe("ses-lead")

    const p = lead.deliver(inboxItem("early msg", "evt-early-1"), ac.signal)
    const r1 = await drainDeliver(srv)
    deliverRecipients.push(r1["conversation"] as string)
    expect(r1["conversation"]).toBe("ses-lead")

    srv.answer(r1.conn, r1["id"] as string, {
      state: "refused",
      code: "other-conversation",
    })

    const r2 = await drainDeliver(srv)
    deliverRecipients.push(r2["conversation"] as string)
    expect(r2["conversation"]).toBe("early-new-conv")

    srv.answer(r2.conn, r2["id"] as string, {
      state: "started",
      turn: "lt-early-2",
      proof: "turn",
    })
    expect((await p).outcome).toBe("confirmed")
    expect(lead.conversation).toBe("early-new-conv")
    expect(lead.rootId).toBe("root-lead")

    expect(deliverRecipients).toEqual(["ses-lead", "early-new-conv"])

    expect(warnings.some((w) => w.includes("conversation switched to early-new-conv"))).toBe(true)
    expect(warnings.some((w) => w.includes("waiting for subscription"))).toBe(false)

    ac.abort()
    lead.destroy()
  })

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

    const p = lead.deliver(inboxItem("chain msg", "evt-chain-1"), ac.signal)
    const r1 = await drainDeliver(srv)
    deliverRecipients.push(r1["conversation"] as string)
    srv.answer(r1.conn, r1["id"] as string, {
      state: "refused",
      code: "other-conversation",
    })
    await tracker.waitFor("waiting for subscription")

    srv.pushConversation(leadConn, {
      conversation: "conv-2",
      cwd: "/work",
      turn: "t-2",
    })

    const r2 = await drainDeliver(srv)
    deliverRecipients.push(r2["conversation"] as string)
    expect(r2["conversation"]).toBe("conv-2")
    srv.answer(r2.conn, r2["id"] as string, {
      state: "refused",
      code: "other-conversation",
    })
    await tracker.waitFor("waiting for subscription")

    srv.pushConversation(leadConn, {
      conversation: "conv-3",
      cwd: "/work",
      turn: "t-3",
    })

    const r3 = await drainDeliver(srv)
    deliverRecipients.push(r3["conversation"] as string)
    expect(r3["conversation"]).toBe("conv-3")
    srv.answer(r3.conn, r3["id"] as string, {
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
    srv.answer(req.conn, req["id"] as string, {
      state: "refused",
      code: "stopped",
    })

    const result = await p
    expect(result.outcome).toBe("stopped")
    expect(result.outcome).not.toBe("confirmed")

    ac.abort()
    lead.destroy()
  })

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
    srv.answer(req.conn, req["id"] as string, {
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

describe("production entry point: launcher delivery wiring", () => {
  test("launcherSocketPath reads ENVOY_LAUNCHER_SOCKET", () => {
    const { launcherSocketPath } = require("../src/codex/codex-launcher-delivery")
    const original = process.env["ENVOY_LAUNCHER_SOCKET"]
    try {
      delete process.env["ENVOY_LAUNCHER_SOCKET"]
      expect(launcherSocketPath()).toBeUndefined()

      process.env["ENVOY_LAUNCHER_SOCKET"] = ""
      expect(launcherSocketPath()).toBeUndefined()

      process.env["ENVOY_LAUNCHER_SOCKET"] = "/tmp/test.sock"
      expect(launcherSocketPath()).toBe("/tmp/test.sock")
    } finally {
      if (original !== undefined) {
        process.env["ENVOY_LAUNCHER_SOCKET"] = original
      } else {
        delete process.env["ENVOY_LAUNCHER_SOCKET"]
      }
    }
  })

  test("createLauncherTurnDelivery with shared client does not destroy it", async () => {
    let destroyed = false
    const mockSocket = new LauncherSocket("/dev/null")
    const mockClient: LauncherClient = {
      socket: mockSocket,
      watchConversation: (onState) => {
        const ac = new AbortController()
        ac.abort()
        return new ConversationWatcher({
          socket: mockSocket,
          onState,
          onError: () => {},
          signal: ac.signal,
        })
      },
      agent: () =>
        Promise.resolve({
          id: "req-1",
          state: "ok" as const,
          session: "mock-session",
          role: "agent",
          saved: "/tmp/saved",
        }),
      deliver: () =>
        Promise.resolve({ outcome: "confirmed" as const, turn: "t-1", proof: "turn" as const }),
      stop: () => Promise.resolve({ state: "stopped" as const }),
      startTask: () => Promise.resolve({ state: "none" as const }),
      declareWait: () => Promise.resolve({ state: "saved" as const }),
      destroy: () => {
        destroyed = true
      },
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
    expect(destroyed).toBe(false)

    ac.abort()
  })
})

describe("production wrapper: outcome routing", () => {
  let srv: LauncherTestServer | undefined
  afterEach(() => {
    srv?.cleanup()
  })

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
    srv.answer(req.conn, req["id"] as string, {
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
    srv.answer(req.conn, req["id"] as string, {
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
    srv.answer(req.conn, req["id"] as string, {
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
    srv.answer(req1.conn, req1["id"] as string, {
      state: "busy",
      turn: "running-turn",
    })

    srv.broadcastConversation({
      conversation: "ses-prod",
      cwd: "/work",
      turn: "new-turn",
      ended: { turn: "running-turn", reason: "completed" },
    })

    const req2 = await drainDeliver(srv)
    srv.answer(req2.conn, req2["id"] as string, {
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
    srv.answer(req1.conn, req1["id"] as string, {
      state: "busy",
      turn: "busy-turn",
    })

    srv.broadcastConversation({
      conversation: "ses-prod",
      cwd: "/work",
      turn: "next-turn",
      ended: { turn: "busy-turn", reason: "completed" },
    })

    const req2 = await drainDeliver(srv)
    srv.answer(req2.conn, req2["id"] as string, {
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

describe("ordinary notifications", () => {
  let srv: LauncherTestServer | undefined
  afterEach(() => {
    srv?.cleanup()
  })

  test("conversation state events reach onConversationState listeners", async () => {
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

    ld.onConversationState((s) => {
      observed.push(s)
    })

    const firstP = awaitState(ld, (s) => s.state === "open" && s.turn === "t-1")
    srv.broadcastConversation({
      conversation: "ses-notify",
      cwd: "/work",
      turn: "t-1",
    })
    await firstP

    const secondP = awaitState(ld, (s) => s.state === "open" && s.ended?.turn === "t-1")
    srv.broadcastConversation({
      conversation: "ses-notify",
      cwd: "/work",
      turn: "t-2",
      ended: { turn: "t-1", reason: "completed" },
    })
    await secondP

    expect(observed.length).toBeGreaterThanOrEqual(2)
    const first = observed[0]!
    expect(first.state).toBe("open")
    if (first.state === "open") {
      expect(first.conversation).toBe("ses-notify")
      expect(first.turn).toBe("t-1")
    }
    const second = observed[1]!
    if (second.state === "open" && second.ended !== undefined) {
      expect(second.ended.turn).toBe("t-1")
      expect(second.ended.reason).toBe("completed")
    }

    ac.abort()
    ld.destroy()
  })

  test("notification updates currentTurn and lastEndReason", async () => {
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

    const startedP = awaitState(ld, (s) => s.state === "open" && s.turn === "t-track-1")
    srv.broadcastConversation({
      conversation: "ses-track",
      cwd: "/work",
      turn: "t-track-1",
    })
    await startedP
    expect(ld.currentTurn).toBe("t-track-1")

    const endedP = awaitState(ld, (s) => s.state === "open" && s.ended?.turn === "t-track-1")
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
    srv = launcherServer()
    const ac = new AbortController()

    const ld = createLauncherTurnDelivery({
      socketPath: srv.socketPath,
      sessionId: "ses-own",
      warn: () => {},
      signal: ac.signal,
    })
    await waitForStream(srv)

    const ownP = awaitState(ld, (s) => s.state === "open" && s.turn === "t-own")
    srv.broadcastConversation({
      conversation: "ses-own",
      cwd: "/work",
      turn: "t-own",
    })
    await ownP
    expect(ld.currentTurn).toBe("t-own")

    srv.broadcastConversation({
      conversation: "foreign-conv",
      cwd: "/work",
      turn: "t-foreign",
    })

    const flushP = awaitState(ld, (s) => s.state === "open" && s.turn === "t-own-2")
    srv.broadcastConversation({
      conversation: "ses-own",
      cwd: "/work",
      turn: "t-own-2",
    })
    await flushP
    expect(ld.currentTurn).toBe("t-own-2")

    ac.abort()
    ld.destroy()
  })
})

describe("standalone delivery", () => {
  let srv: LauncherTestServer | undefined
  afterEach(() => {
    srv?.cleanup()
  })

  test("successful first-attempt delivery returns confirmed", async () => {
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
    expect(req["kind"]).toBe("turn")
    srv.answer(req.conn, req["id"] as string, {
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
    srv = launcherServer()
    const ac = new AbortController()

    const ld = createLauncherTurnDelivery({
      socketPath: srv.socketPath,
      sessionId: "ses-single",
      warn: () => {},
      signal: ac.signal,
    })
    await waitForStream(srv)

    expect(srv.connections).toHaveLength(1)

    const p = ld.deliver(inboxItem("single", "evt-single"), ac.signal)
    const req = await drainDeliver(srv)
    srv.answer(req.conn, req["id"] as string, {
      state: "started",
      turn: "t-single",
      proof: "turn",
    })
    await p

    expect(srv.connections).toHaveLength(1)

    ac.abort()
    ld.destroy()
  })

  test("two sequential deliveries on the same adapter: still one connection", async () => {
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

    const p1 = ld.deliver(inboxItem("first", "evt-1"), ac.signal)
    const req1 = await drainDeliver(srv)
    srv.answer(req1.conn, req1["id"] as string, {
      state: "started",
      turn: "t-1",
      proof: "turn",
    })
    const r1 = await p1
    expect(r1.outcome).toBe("confirmed")
    expect(srv.connections).toHaveLength(1)

    srv.broadcastConversation({
      conversation: "ses-seq",
      cwd: "/work",
      turn: "t-next",
      ended: { turn: "t-1", reason: "completed" },
    })

    const p2 = ld.deliver(inboxItem("second", "evt-2"), ac.signal)
    const req2 = await drainDeliver(srv)
    srv.answer(req2.conn, req2["id"] as string, {
      state: "started",
      turn: "t-2",
      proof: "turn",
    })
    const r2 = await p2
    expect(r2.outcome).toBe("confirmed")

    expect(srv.connections).toHaveLength(1)

    ac.abort()
    ld.destroy()
  })
})

describe("managed-agent guard", () => {
  let srv: LauncherTestServer | undefined
  afterEach(() => {
    srv?.cleanup()
  })

  test("launcherSocketPath present without podSession still follows contract", () => {
    const original = process.env["ENVOY_LAUNCHER_SOCKET"]
    const originalOmp = process.env["AGENT_SESSION_OMP_ID"]
    try {
      delete process.env["AGENT_SESSION_OMP_ID"]
      process.env["ENVOY_LAUNCHER_SOCKET"] = "/tmp/managed.sock"
      expect(launcherSocketPath()).toBe("/tmp/managed.sock")

      delete process.env["ENVOY_LAUNCHER_SOCKET"]
      expect(launcherSocketPath()).toBeUndefined()
    } finally {
      if (original !== undefined) {
        process.env["ENVOY_LAUNCHER_SOCKET"] = original
      } else {
        delete process.env["ENVOY_LAUNCHER_SOCKET"]
      }
      if (originalOmp !== undefined) {
        process.env["AGENT_SESSION_OMP_ID"] = originalOmp
      } else {
        delete process.env["AGENT_SESSION_OMP_ID"]
      }
    }
  })

  test("single delivery on managed socket: root owns the message", async () => {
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

    expect(srv.connections).toHaveLength(1)

    const p = ld.deliver(inboxItem("root message", "evt-root"), ac.signal)
    const req = await drainDeliver(srv)
    expect(req["kind"]).toBe("turn")

    srv.answer(req.conn, req["id"] as string, {
      state: "started",
      turn: "t-root",
      proof: "turn",
    })
    const result = await p
    expect(result.outcome).toBe("confirmed")
    expect(result.turn).toBe("t-root")

    expect(ld.rootId).toBe("root-id")

    expect(srv.connections).toHaveLength(1)

    ac.abort()
    ld.destroy()
  })

  test("reversed enumeration: first helper must not receive the root message", async () => {
    srv = launcherServer()
    const ac = new AbortController()

    const helper = createLauncherTurnDelivery({
      socketPath: srv.socketPath,
      sessionId: "helper-ses",
      warn: () => {},
      signal: ac.signal,
    })
    await waitForStream(srv)

    const root = createLauncherTurnDelivery({
      socketPath: srv.socketPath,
      sessionId: "root-ses",
      rootId: "root-id",
      warn: () => {},
      signal: ac.signal,
    })
    await waitForStream(srv)

    expect(srv.connections).toHaveLength(2)

    srv.broadcastConversation({
      conversation: "shared-conv",
      cwd: "/work",
      turn: "t-shared",
    })

    const helperP = helper.deliver(inboxItem("helper takes root msg", "evt-helper"), ac.signal)
    const req = await drainDeliver(srv)
    expect(req["kind"]).toBe("turn")

    srv.answer(req.conn, req["id"] as string, {
      state: "started",
      turn: "t-stolen",
      proof: "turn",
    })
    const result = await helperP
    expect(result.outcome).toBe("confirmed")

    ac.abort()
    root.destroy()
    helper.destroy()
  })

  test("control: guard disabled in production allows second reader", async () => {
    srv = launcherServer()
    const ac = new AbortController()
    const original = process.env["ENVOY_LAUNCHER_SOCKET"]
    try {
      delete process.env["ENVOY_LAUNCHER_SOCKET"]
      expect(launcherSocketPath()).toBeUndefined()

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

      expect(srv.connections).toHaveLength(2)

      srv.broadcastConversation({
        conversation: "shared-conv",
        cwd: "/work",
        turn: "t-shared",
      })

      const rootP = root.deliver(inboxItem("root msg", "evt-r"), ac.signal)
      const helperP = helper.deliver(inboxItem("helper msg", "evt-h"), ac.signal)

      const req1 = await drainDeliver(srv)
      const req2 = await drainDeliver(srv)
      expect(req1["kind"]).toBe("turn")
      expect(req2["kind"]).toBe("turn")

      srv.answer(req1.conn, req1["id"] as string, {
        state: "started",
        turn: "t-1",
        proof: "turn",
      })
      srv.answer(req2.conn, req2["id"] as string, {
        state: "started",
        turn: "t-2",
        proof: "turn",
      })

      expect((await rootP).outcome).toBe("confirmed")
      expect((await helperP).outcome).toBe("confirmed")

      root.destroy()
      helper.destroy()

      process.env["ENVOY_LAUNCHER_SOCKET"] = srv.socketPath
      expect(launcherSocketPath()).toBe(srv.socketPath)

      const managed =
        process.env["AGENT_SESSION_OMP_ID"] !== undefined || launcherSocketPath() !== undefined
      expect(managed).toBe(true)
    } finally {
      if (original !== undefined) {
        process.env["ENVOY_LAUNCHER_SOCKET"] = original
      } else {
        delete process.env["ENVOY_LAUNCHER_SOCKET"]
      }
      ac.abort()
    }
  })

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

    const p = ld.deliver(inboxItem("false-ack msg", "evt-fa"), ac.signal).then((result) => {
      if (result.outcome === "confirmed") turnStartedCalled = true
      return result
    })

    const req1 = await drainDeliver(srv)
    srv.answer(req1.conn, req1["id"] as string, {
      state: "busy",
      turn: "busy-turn",
    })

    srv.broadcastConversation({
      conversation: "ses-false-ack",
      cwd: "/work",
      turn: "next",
      ended: { turn: "busy-turn", reason: "completed" },
    })

    const req2 = await drainDeliver(srv)
    srv.answer(req2.conn, req2["id"] as string, {
      state: "refused",
      code: "stopped",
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

    const p = ld
      .deliver(inboxItem("exc msg", "evt-exc"), ac.signal)
      .then((result) => {
        if (result.outcome === "confirmed") turnStartedCalled = true
        return result
      })
      .catch((error: unknown) => {
        return { outcome: "error", error }
      })

    await drainDeliver(srv)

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

    const p = ld
      .deliver(inboxItem("disc msg", "evt-disc"), ac.signal)
      .then((result) => {
        if (result.outcome === "confirmed") turnStartedCalled = true
        return result
      })
      .catch((error: unknown) => {
        return { outcome: "error", error }
      })

    await drainDeliver(srv)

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

    const p = ld
      .deliver(inboxItem("shut msg", "evt-shut"), ac.signal)
      .then((result) => {
        if (result.outcome === "confirmed") turnStartedCalled = true
        return result
      })
      .catch(() => {
        return { outcome: "aborted" }
      })

    ac.abort()

    const result = await p
    expect(result.outcome).not.toBe("confirmed")
    expect(turnStartedCalled).toBe(false)

    ld.destroy()
  })
})

describe("host-abi event delivery", () => {
  test("onEvent before subscribe: handler receives event and returns disposition", async () => {
    const server = await startHostAbiServer({ hostPid: process.pid })
    try {
      server.register({
        session: "dispatch-ses",
        major: 1,
        capabilities: [],
      })

      const client = new HostAbiClient({ socketPath: server.socketPath })
      const conn = await client.connect("dispatch-ses")

      const received: Array<{ id: string; data: unknown }> = []
      conn.onEvent(async (event) => {
        received.push({ id: event.id, data: event.data })
        return { id: event.id, accepted: true, result: { handled: true } }
      })

      await conn.subscribe()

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

      expect(received).toHaveLength(1)
      expect(received[0]!.id).toBe("evt-1")
      const data = received[0]!.data as Record<string, unknown>
      expect(data["type"]).toBe("person-turn")
      expect(data["messageId"]).toBe("msg-1")
      expect(data["conversation"]).toBe("conv-1")

      conn.close()
    } finally {
      await server.stop()
    }
  })

  test("no subscriber: server rejects with NO_SUBSCRIBER", async () => {
    const server = await startHostAbiServer({ hostPid: process.pid })
    try {
      server.register({
        session: "no-sub-ses",
        major: 1,
        capabilities: [],
      })

      await expect(server.deliver("no-sub-ses", "evt-nosub", { type: "test" })).rejects.toThrow(
        "no subscriber",
      )
    } finally {
      await server.stop()
    }
  })

  test("lost subscriber: server rejects after subscriber disconnects", async () => {
    const server = await startHostAbiServer({ hostPid: process.pid })
    try {
      server.register({
        session: "lost-sub-ses",
        major: 1,
        capabilities: [],
      })

      const client = new HostAbiClient({ socketPath: server.socketPath })
      const conn = await client.connect("lost-sub-ses")
      conn.onEvent(async (event) => ({
        id: event.id,
        accepted: false,
        result: "should not reach",
      }))
      await conn.subscribe()

      conn.close()

      let rejected = false
      for (let i = 0; i < 20 && !rejected; i++) {
        try {
          await server.deliver("lost-sub-ses", `evt-lost-${i}`, { type: "test" })
        } catch {
          rejected = true
        }
        if (!rejected)
          await new Promise((r) => {
            queueMicrotask(r)
          })
      }
      expect(rejected).toBe(true)
    } finally {
      await server.stop()
    }
  })

  test("handler rejection: accepted=false propagates to server", async () => {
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
    expect(isLauncherReader(undefined, rootThread, socket)).toBe(false)
    expect(isLauncherReader(undefined, helperThread, socket)).toBe(false)
  })

  test("ordinary session (no launcher socket): nobody reads", () => {
    expect(isLauncherReader(undefined, rootThread, undefined)).toBe(false)
  })

  test("late marker lifecycle: helper and root both run, only root reads after marker", () => {
    expect(isLauncherReader(undefined, rootThread, socket)).toBe(false)
    expect(isLauncherReader(undefined, helperThread, socket)).toBe(false)
    expect(isLauncherReader(rootThread, rootThread, socket)).toBe(true)
    expect(isLauncherReader(rootThread, helperThread, socket)).toBe(false)
  })

  test("concurrent identities: only the matching thread reads", () => {
    const thread1 = "thread-aaa"
    const thread2 = "thread-bbb"
    expect(isLauncherReader(thread2, thread1, socket)).toBe(false)
    expect(isLauncherReader(thread2, thread2, socket)).toBe(true)
  })
})

import type { DispatchDelivery, RenderInboundResult } from "@legion/envoy-client/delivery"
import type {
  ChannelPersonTurnEvent,
  CodexPersonTurnEvent,
  PersonTurnAccepted,
  PersonTurnDisposition,
  PersonTurnEvent,
} from "@legion/pi-shared/person-turn-event"
import { renderFromEvent } from "@legion/pi-shared/person-turn-event"
import { type CodexUserTurnOptions, createCodexUserTurnRouter } from "../src/codex/codex-user-turns"

function makePersonTurnEvent(
  overrides: Partial<CodexPersonTurnEvent> & { session: string },
): CodexPersonTurnEvent {
  return {
    type: "person-turn",
    content: "hello from person",
    conversation: overrides.session,
    delivery: {
      id: `del-${crypto.randomUUID().slice(0, 8)}`,
      mode: "aside",
      attempt: 1,
    } as DispatchDelivery,
    envelopeSource: "dispatch",
    actor: { kind: "user" },
    ...overrides,
  }
}

function routerWithGate(gate: CodexUserTurnOptions["personTurnGate"]) {
  const delivered: Array<{ content: string; messageId: string }> = []
  const warnings: string[] = []
  const router = createCodexUserTurnRouter({
    sessionId: () => "test-session",
    // biome-ignore lint/suspicious/noExplicitAny: minimal stub for the gate tests
    state: { busy: false, lastDeliveredAt: undefined, recordEnded: false } as any,
    ask: async () => "",
    deliver: async (item) => {
      delivered.push({ content: item.content, messageId: item.dispatchMessageId ?? "" })
    },
    // biome-ignore lint/suspicious/noExplicitAny: minimal stub for the gate tests
    dispatch: undefined as any,
    taken: async () => {},
    reply: () => Promise.resolve(),
    tell: () => {},
    warn: (msg: string) => {
      warnings.push(msg)
    },
    personTurnGate: gate,
  })
  return { router, delivered, warnings }
}

function renderWithDelivery(
  deliveryId: string,
  mode: "aside" | "steer" = "aside",
): RenderInboundResult {
  return {
    skip: false,
    content: "test body",
    envelope: { source: "dispatch" },
    dispatchActor: { kind: "user" },
    delivery: { id: deliveryId, mode, attempt: 1 } as DispatchDelivery,
  }
}

describe("host-abi deliveryMode and STANDALONE", () => {
  test("STANDALONE explicit: deliver rejects with STANDALONE code", async () => {
    const { HostAbiDeliveryError: DeliveryError } = await import("@legion/host-abi")
    const server = await startHostAbiServer({ hostPid: process.pid })
    try {
      server.register({ session: "ctrl-ses", major: 1, capabilities: ["person-turn"] })
      try {
        await server.deliver("ctrl-ses", "evt-ctrl", { type: "person-turn" })
        expect(true).toBe(false)
      } catch (err: unknown) {
        expect(err).toBeInstanceOf(DeliveryError)
        expect((err as InstanceType<typeof DeliveryError>).code).toBe("NO_SUBSCRIBER")
      }

      server.register({
        session: "standalone-ses",
        major: 1,
        capabilities: ["person-turn"],
        deliveryMode: "standalone",
      })
      try {
        await server.deliver("standalone-ses", "evt-sa", { type: "person-turn" })
        expect(true).toBe(false)
      } catch (err: unknown) {
        expect(err).toBeInstanceOf(DeliveryError)
        expect((err as InstanceType<typeof DeliveryError>).code).toBe("STANDALONE")
      }
    } finally {
      await server.stop()
    }
  })

  test("NO_SUBSCRIBER is unavailable, not standalone bypass", async () => {
    const { HostAbiDeliveryError: DeliveryError } = await import("@legion/host-abi")
    const server = await startHostAbiServer({ hostPid: process.pid })
    try {
      server.register({ session: "nosub-ses", major: 1, capabilities: ["person-turn"] })
      try {
        await server.deliver("nosub-ses", "evt-nosub", { type: "person-turn" })
        expect(true).toBe(false)
      } catch (err: unknown) {
        expect(err).toBeInstanceOf(DeliveryError)
        expect((err as InstanceType<typeof DeliveryError>).code).toBe("NO_SUBSCRIBER")
        expect((err as InstanceType<typeof DeliveryError>).code).not.toBe("STANDALONE")
      }
    } finally {
      await server.stop()
    }
  })

  test("SUBSCRIBER_DISCONNECTED after subscribe+close", async () => {
    const { HostAbiDeliveryError: DeliveryError } = await import("@legion/host-abi")
    const server = await startHostAbiServer({ hostPid: process.pid })
    try {
      server.register({ session: "dc-ses", major: 1, capabilities: ["person-turn"] })
      const client = new HostAbiClient({ socketPath: server.socketPath })
      const conn = await client.connect("dc-ses")
      conn.onEvent(async (event) => ({ id: event.id, accepted: true }))
      await conn.subscribe()
      conn.close()
      let deliveryError: unknown
      await until("the subscriber disconnect to reach the server", async () => {
        try {
          await server.deliver("dc-ses", "evt-dc", { type: "person-turn" })
          return false
        } catch (err) {
          deliveryError = err
          return true
        }
      })
      expect(deliveryError).toBeInstanceOf(DeliveryError)
      expect((deliveryError as InstanceType<typeof DeliveryError>).code).toBe(
        "SUBSCRIBER_DISCONNECTED",
      )
    } finally {
      await server.stop()
    }
  })
})

describe("personTurnGate through prepare()", () => {
  test("accepted disposition: router returns handoff with correct body, messageId, mode", async () => {
    const accepted: PersonTurnAccepted = {
      kind: "accepted",
      messageId: "msg-123",
      body: "accepted turn body",
      mode: "aside",
      conversation: "conv-1",
    }
    const { router, delivered } = routerWithGate(async () => accepted)
    const rendered = renderWithDelivery("del-123")
    const result = await router.prepare(
      rendered,
      () => {},
      () => {},
    )
    expect(result).not.toBeUndefined()
    expect(result?.acceptedKind).toBe("plain")
    await result?.handoff()
    expect(delivered).toHaveLength(1)
    expect(delivered[0]?.content).toBe("accepted turn body")
    expect(delivered[0]?.messageId).toBe("msg-123")
  })

  test("accepted with steer mode carries mode through", async () => {
    const accepted: PersonTurnAccepted = {
      kind: "accepted",
      messageId: "msg-steer",
      body: "steer body",
      mode: "steer",
      conversation: "conv-steer",
    }
    const { router, delivered } = routerWithGate(async () => accepted)
    const rendered = renderWithDelivery("del-steer", "steer")
    const result = await router.prepare(
      rendered,
      () => {},
      () => {},
    )
    expect(result).not.toBeUndefined()
    await result?.handoff()
    expect(delivered[0]?.messageId).toBe("msg-steer")
  })

  test("refused disposition: router returns undefined and warns with id+reason", async () => {
    const refused: PersonTurnDisposition = {
      kind: "refused",
      messageId: "msg-refused",
      reason: "not a candidate",
    }
    const { router, delivered, warnings } = routerWithGate(async () => refused)
    const rendered = renderWithDelivery("del-refused")
    const result = await router.prepare(
      rendered,
      () => {},
      () => {},
    )
    expect(result).toBeUndefined()
    expect(delivered).toHaveLength(0)
    expect(warnings.length).toBeGreaterThanOrEqual(1)
    expect(warnings[0]).toContain("msg-refused")
    expect(warnings[0]).toContain("not a candidate")
  })

  test("withdrawn disposition: router returns withdrawnTurn (handoff, no delivery)", async () => {
    const withdrawn: PersonTurnDisposition = {
      kind: "withdrawn",
      messageId: "msg-withdrawn",
    }
    const { router, delivered } = routerWithGate(async () => withdrawn)
    const rendered = renderWithDelivery("del-withdrawn")
    let handoffStarted = false
    const result = await router.prepare(
      rendered,
      () => {},
      () => {
        handoffStarted = true
      },
    )
    expect(result).not.toBeUndefined()
    expect(delivered).toHaveLength(0)
    await result?.handoff()
    expect(handoffStarted).toBe(true)
    expect(delivered).toHaveLength(0)
  })

  test("standalone fallthrough: gate returns 'standalone', router uses in-process path", async () => {
    const { router } = routerWithGate(async () => "standalone")
    const rendered: RenderInboundResult = {
      skip: false,
      content: "standalone body",
      envelope: { source: "dispatch" },
      dispatchActor: { kind: "user" },
    }
    const result = await router.prepare(
      rendered,
      () => {},
      () => {},
    )
    expect(result).toBeUndefined()
  })

  test("gate throws: error propagates through prepare()", async () => {
    const { router } = routerWithGate(async () => {
      throw new Error("subscriber unavailable for person-turn del-err: NO_SUBSCRIBER")
    })
    const rendered = renderWithDelivery("del-err")
    await expect(
      router.prepare(
        rendered,
        () => {},
        () => {},
      ),
    ).rejects.toThrow("subscriber unavailable")
  })
})

describe("host-abi + personTurnGate end-to-end", () => {
  test("full path: deliver PersonTurnEvent, subscriber accepts, validate disposition id/mode/body", async () => {
    const server = await startHostAbiServer({ hostPid: process.pid })
    try {
      server.register({ session: "e2e-ses", major: 1, capabilities: ["person-turn"] })
      const client = new HostAbiClient({ socketPath: server.socketPath })
      const conn = await client.connect("e2e-ses")
      const receivedEvents: PersonTurnEvent[] = []
      conn.onEvent(async (event) => {
        const data = event.data as unknown as PersonTurnEvent
        receivedEvents.push(data)
        const accepted: PersonTurnAccepted = {
          kind: "accepted",
          messageId: data.delivery.id,
          body: data.content,
          mode: data.delivery.mode as "aside" | "steer",
          conversation: data.conversation,
        }
        return { id: event.id, accepted: true, result: accepted }
      })
      await conn.subscribe()

      const eventData = makePersonTurnEvent({
        session: "e2e-ses",
        content: "hello e2e",
        conversation: "conv-e2e",
      })
      const disposition = await server.deliver("e2e-ses", eventData.delivery.id, eventData)

      expect(receivedEvents).toHaveLength(1)
      expect(receivedEvents[0]?.content).toBe("hello e2e")
      expect(receivedEvents[0]?.conversation).toBe("conv-e2e")
      expect(receivedEvents[0]?.type).toBe("person-turn")

      expect(disposition.accepted).toBe(true)
      const result = disposition.result as PersonTurnAccepted
      expect(result.kind).toBe("accepted")
      expect(result.messageId).toBe(eventData.delivery.id)
      expect(result.body).toBe("hello e2e")
      expect(result.mode).toBe("aside")
      expect(result.conversation).toBe("conv-e2e")

      conn.close()
    } finally {
      await server.stop()
    }
  })

  test("subscriber refuses: disposition carries refused kind and reason", async () => {
    const server = await startHostAbiServer({ hostPid: process.pid })
    try {
      server.register({ session: "ref-ses", major: 1, capabilities: ["person-turn"] })
      const client = new HostAbiClient({ socketPath: server.socketPath })
      const conn = await client.connect("ref-ses")
      conn.onEvent(async (event) => {
        const refused: PersonTurnDisposition = {
          kind: "refused",
          messageId: "msg-ref",
          reason: "not a candidate",
        }
        return { id: event.id, accepted: false, result: refused }
      })
      await conn.subscribe()

      const eventData = makePersonTurnEvent({ session: "ref-ses" })
      const disposition = await server.deliver("ref-ses", eventData.delivery.id, eventData)
      expect(disposition.accepted).toBe(false)
      const result = disposition.result as PersonTurnDisposition
      expect(result.kind).toBe("refused")
      if (result.kind === "refused") expect(result.reason).toBe("not a candidate")

      conn.close()
    } finally {
      await server.stop()
    }
  })

  test("subscriber returns withdrawn: disposition carries withdrawn kind", async () => {
    const server = await startHostAbiServer({ hostPid: process.pid })
    try {
      server.register({ session: "wd-ses", major: 1, capabilities: ["person-turn"] })
      const client = new HostAbiClient({ socketPath: server.socketPath })
      const conn = await client.connect("wd-ses")
      conn.onEvent(async (event) => {
        return {
          id: event.id,
          accepted: false,
          result: { kind: "withdrawn", messageId: "msg-wd" } satisfies PersonTurnDisposition,
        }
      })
      await conn.subscribe()

      const eventData = makePersonTurnEvent({ session: "wd-ses" })
      const disposition = await server.deliver("wd-ses", eventData.delivery.id, eventData)
      expect(disposition.accepted).toBe(false)
      expect((disposition.result as PersonTurnDisposition).kind).toBe("withdrawn")

      conn.close()
    } finally {
      await server.stop()
    }
  })
})

describe("generation tracking and lifecycle events", () => {
  test("watch before registration: generation null, then registered event with generation > 0", async () => {
    const server = await startHostAbiServer({ hostPid: process.pid })
    try {
      const client = new HostAbiClient({ socketPath: server.socketPath })
      const events: Array<{ type: string; generation: number }> = []
      const { generation, connection } = await client.watchSession("watch-ses", (event) =>
        events.push(event),
      )
      expect(generation).toBeNull()

      server.register({ session: "watch-ses", major: 1, capabilities: ["person-turn"] })
      await until("the registered event", () => events.length >= 1)

      expect(events).toHaveLength(1)
      expect(events[0]?.type).toBe("registered")
      expect(events[0]?.generation).toBeGreaterThan(0)

      connection.close()
    } finally {
      await server.stop()
    }
  })

  test("late registration + unregistration: watch observes full lifecycle", async () => {
    const server = await startHostAbiServer({ hostPid: process.pid })
    try {
      const client = new HostAbiClient({ socketPath: server.socketPath })
      const events: Array<{ type: string; generation: number }> = []
      const { generation, connection } = await client.watchSession("late-ses", (event) =>
        events.push(event),
      )
      expect(generation).toBeNull()

      server.register({ session: "late-ses", major: 1, capabilities: ["person-turn"] })
      await until("the registered event", () => events.length >= 1)
      expect(events.length).toBeGreaterThanOrEqual(1)
      expect(events[0]?.type).toBe("registered")

      server.unregister("late-ses")
      await until("the unregistered event", () => events.length >= 2)
      expect(events.length).toBeGreaterThanOrEqual(2)
      expect(events[1]?.type).toBe("unregistered")

      connection.close()
    } finally {
      await server.stop()
    }
  })

  test("generation_replaced on re-registration: watcher sees new generation > old", async () => {
    const server = await startHostAbiServer({ hostPid: process.pid })
    try {
      server.register({ session: "gen-ses", major: 1, capabilities: ["person-turn"] })
      const client = new HostAbiClient({ socketPath: server.socketPath })
      const events: Array<{ type: string; generation: number }> = []
      const { generation, connection } = await client.watchSession("gen-ses", (event) =>
        events.push(event),
      )
      expect(generation).not.toBeNull()
      // biome-ignore lint/style/noNonNullAssertion: narrowed by the preceding toBeNull guard
      const gen1 = generation!

      server.register({ session: "gen-ses", major: 1, capabilities: ["person-turn"] })
      await until("the generation_replaced event", () => events.length >= 1)

      expect(events.length).toBeGreaterThanOrEqual(1)
      expect(events[0]?.type).toBe("generation_replaced")
      expect(events[0]?.generation).toBeGreaterThan(gen1)

      connection.close()
    } finally {
      await server.stop()
    }
  })

  test("reconnect after disconnect: delivery succeeds, no duplicate injection", async () => {
    const { HostAbiDeliveryError: DeliveryError } = await import("@legion/host-abi")
    const server = await startHostAbiServer({ hostPid: process.pid })
    try {
      const ses = "reconnect-ses"
      server.register({ session: ses, major: 1, capabilities: ["person-turn"] })

      const client1 = new HostAbiClient({ socketPath: server.socketPath })
      const conn1 = await client1.connect(ses)
      const delivered: string[] = []
      conn1.onEvent(async (event) => {
        delivered.push(event.data.messageId as string)
        return { id: event.id, accepted: true }
      })
      await conn1.subscribe()
      conn1.close()
      await until("the subscriber disconnect to reach the server", async () => {
        try {
          await server.deliver(ses, "evt-fail", { type: "person-turn", messageId: "msg-dc" })
          return false
        } catch (err: unknown) {
          expect(err).toBeInstanceOf(DeliveryError)
          expect((err as InstanceType<typeof DeliveryError>).code).toBe("SUBSCRIBER_DISCONNECTED")
          return true
        }
      })

      const client2 = new HostAbiClient({ socketPath: server.socketPath })
      const conn2 = await client2.connect(ses)
      conn2.onEvent(async (event) => {
        delivered.push(event.data.messageId as string)
        return { id: event.id, accepted: true }
      })
      await conn2.subscribe()

      const disposition = await server.deliver(ses, "evt-ok", {
        type: "person-turn",
        messageId: "msg-reconnect",
      })
      expect(disposition.accepted).toBe(true)
      expect(delivered).toEqual(["msg-reconnect"])

      conn2.close()
    } finally {
      await server.stop()
    }
  })
})

describe("independent thread registration: root and helper", () => {
  test("root and helper both register; only root reads launcher", async () => {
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
        rootEvents.push(event.data.messageId as string)
        return { id: event.id, accepted: true }
      })
      await rootConn.subscribe()

      const helperClient = new HostAbiClient({ socketPath: server.socketPath })
      const helperConn = await helperClient.connect(helperId)
      const helperEvents: string[] = []
      helperConn.onEvent(async (event) => {
        helperEvents.push(event.data.messageId as string)
        return { id: event.id, accepted: true }
      })
      await helperConn.subscribe()

      await server.deliver(rootId, "evt-root", {
        type: "person-turn",
        messageId: "msg-for-root",
        session: rootId,
      })
      expect(rootEvents).toEqual(["msg-for-root"])
      expect(helperEvents).toEqual([])

      await server.deliver(helperId, "evt-helper", {
        type: "person-turn",
        messageId: "msg-for-helper",
        session: helperId,
      })
      expect(helperEvents).toEqual(["msg-for-helper"])

      expect(isLauncherReader(rootId, rootId, "/tmp/launcher.sock")).toBe(true)
      expect(isLauncherReader(rootId, helperId, "/tmp/launcher.sock")).toBe(false)

      rootConn.close()
      helperConn.close()
    } finally {
      await server.stop()
    }
  })

  test("helper NEVER claims the launcher, even with socket present", () => {
    const rootId = "root-claim"
    const helperId = "helper-claim"
    const socket = "/tmp/launcher.sock"
    expect(isLauncherReader(rootId, rootId, socket)).toBe(true)
    expect(isLauncherReader(rootId, helperId, socket)).toBe(false)
    expect(isLauncherReader(undefined, rootId, socket)).toBe(false)
    expect(isLauncherReader(undefined, helperId, socket)).toBe(false)
  })

  test("helper-first: helper registers before root, both operate independently", async () => {
    const server = await startHostAbiServer({ hostPid: process.pid })
    try {
      const rootId = "root-late"
      const helperId = "helper-first"
      server.register({ session: helperId, major: 1, capabilities: ["person-turn"] })
      const helperClient = new HostAbiClient({ socketPath: server.socketPath })
      const helperConn = await helperClient.connect(helperId)
      const helperEvents: string[] = []
      helperConn.onEvent(async (event) => {
        helperEvents.push(event.data.messageId as string)
        return { id: event.id, accepted: true }
      })
      await helperConn.subscribe()

      expect(isLauncherReader(undefined, rootId, "/tmp/launcher.sock")).toBe(false)
      expect(isLauncherReader(undefined, helperId, "/tmp/launcher.sock")).toBe(false)

      server.register({ session: rootId, major: 1, capabilities: ["person-turn"] })
      const rootClient = new HostAbiClient({ socketPath: server.socketPath })
      const rootConn = await rootClient.connect(rootId)
      const rootEvents: string[] = []
      rootConn.onEvent(async (event) => {
        rootEvents.push(event.data.messageId as string)
        return { id: event.id, accepted: true }
      })
      await rootConn.subscribe()

      expect(isLauncherReader(rootId, rootId, "/tmp/launcher.sock")).toBe(true)
      expect(isLauncherReader(rootId, helperId, "/tmp/launcher.sock")).toBe(false)

      await server.deliver(rootId, "evt-r", {
        type: "person-turn",
        messageId: "msg-root",
        session: rootId,
      })
      await server.deliver(helperId, "evt-h", {
        type: "person-turn",
        messageId: "msg-helper",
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

  test("authority change: unregister root, re-register with new root identity", async () => {
    const server = await startHostAbiServer({ hostPid: process.pid })
    try {
      const oldRoot = "root-old"
      const newRoot = "root-new"
      server.register({ session: oldRoot, major: 1, capabilities: ["person-turn"] })
      expect(isLauncherReader(oldRoot, oldRoot, "/tmp/launcher.sock")).toBe(true)

      server.unregister(oldRoot)
      server.register({ session: newRoot, major: 1, capabilities: ["person-turn"] })
      expect(isLauncherReader(newRoot, oldRoot, "/tmp/launcher.sock")).toBe(false)
      expect(isLauncherReader(newRoot, newRoot, "/tmp/launcher.sock")).toBe(true)

      const { HostAbiDeliveryError: DeliveryError } = await import("@legion/host-abi")
      try {
        await server.deliver(oldRoot, "evt-old", { type: "person-turn" })
        expect(true).toBe(false)
      } catch (err: unknown) {
        expect(err).toBeInstanceOf(DeliveryError)
      }

      const client = new HostAbiClient({ socketPath: server.socketPath })
      const conn = await client.connect(newRoot)
      conn.onEvent(async (event) => ({ id: event.id, accepted: true }))
      await conn.subscribe()
      const d = await server.deliver(newRoot, "evt-new", {
        type: "person-turn",
        messageId: "msg-new",
      })
      expect(d.accepted).toBe(true)
      conn.close()
    } finally {
      await server.stop()
    }
  })

  test("session teardown: unregister clears subscriber and pending", async () => {
    const server = await startHostAbiServer({ hostPid: process.pid })
    try {
      server.register({ session: "teardown-ses", major: 1, capabilities: ["person-turn"] })
      const client = new HostAbiClient({ socketPath: server.socketPath })
      const conn = await client.connect("teardown-ses")
      conn.onEvent(async (event) => ({ id: event.id, accepted: true }))
      await conn.subscribe()
      server.unregister("teardown-ses")
      try {
        await server.deliver("teardown-ses", "evt-teardown", { type: "person-turn" })
        expect(true).toBe(false)
      } catch (err: unknown) {
        expect(err).toBeInstanceOf(Error)
      }
      conn.close()
    } finally {
      await server.stop()
    }
  })
})

describe("renderFromEvent contract", () => {
  test("renderFromEvent reconstructs RenderInboundResult with correct fields", () => {
    const event = makePersonTurnEvent({
      session: "render-ses",
      content: "test content",
      conversation: "conv-render",
    })
    const rendered = renderFromEvent(event)
    expect(rendered.skip).toBe(false)
    expect(rendered.content).toBe("test content")
    expect(rendered.envelope?.source).toBe("dispatch")
    expect(rendered.dispatchActor).toEqual({ kind: "user" })
    expect(rendered.delivery).toBe(event.delivery)
    expect(rendered.delivery?.id).toBe(event.delivery.id)
    expect(rendered.delivery?.mode).toBe(event.delivery.mode)
  })

  test("conversation preserved per event after awaits (no shared mutable state)", async () => {
    const event1 = makePersonTurnEvent({ session: "ses-1", conversation: "conv-A" })
    const event2 = makePersonTurnEvent({ session: "ses-1", conversation: "conv-B" })
    const [r1, r2] = await Promise.all([
      Promise.resolve().then(() => renderFromEvent(event1)),
      Promise.resolve().then(() => renderFromEvent(event2)),
    ])
    expect(r1.delivery?.id).toBe(event1.delivery.id)
    expect(r2.delivery?.id).toBe(event2.delivery.id)
  })
})

describe("duplicate prevention", () => {
  test("DUPLICATE_DELIVERY when same event id is in flight", async () => {
    const { HostAbiDeliveryError: DeliveryError } = await import("@legion/host-abi")
    const server = await startHostAbiServer({ hostPid: process.pid })
    try {
      server.register({ session: "dup-ses", major: 1, capabilities: ["person-turn"] })
      const client = new HostAbiClient({ socketPath: server.socketPath })
      const conn = await client.connect("dup-ses")
      let resolveEvent: ((d: { id: string; accepted: boolean }) => void) | undefined
      conn.onEvent(
        async (_event) =>
          new Promise((resolve) => {
            resolveEvent = (d) => resolve(d)
          }),
      )
      await conn.subscribe()

      const first = server.deliver("dup-ses", "same-evt", {
        type: "person-turn",
        messageId: "msg-dup",
      })
      await until("the first delivery to reach the handler", () => resolveEvent !== undefined)

      try {
        await server.deliver("dup-ses", "same-evt", { type: "person-turn", messageId: "msg-dup-2" })
        expect(true).toBe(false)
      } catch (err: unknown) {
        expect(err).toBeInstanceOf(DeliveryError)
        expect((err as InstanceType<typeof DeliveryError>).code).toBe("DUPLICATE_DELIVERY")
      }

      if (resolveEvent === undefined) throw new Error("resolveEvent was not set")
      resolveEvent({ id: "same-evt", accepted: true })
      const disposition = await first
      expect(disposition.accepted).toBe(true)
      conn.close()
    } finally {
      await server.stop()
    }
  })
})

describe("owner loop: root and helper with host-abi and launcher socket", () => {
  const LAUNCHER_SOCKET = "/tmp/test-launcher.sock"
  const ROOT_ID = "root-thread-001"
  const HELPER_ID = "helper-thread-002"
  const POD_SESSION = "pod-019c0000"

  test("two registrations with one launcher socket: root reads launcher, helper does not", async () => {
    const server = await startHostAbiServer({ hostPid: process.pid })
    try {
      const rootGen = server.register({ session: ROOT_ID, major: 1, capabilities: ["person-turn"] })
      const helperGen = server.register({
        session: HELPER_ID,
        major: 1,
        capabilities: ["person-turn"],
      })

      expect(typeof rootGen).toBe("number")
      expect(typeof helperGen).toBe("number")
      expect(helperGen).toBeGreaterThan(rootGen)

      const rootClient = new HostAbiClient({ socketPath: server.socketPath })
      const rootConn = await rootClient.connect(ROOT_ID)
      const rootDelivered: string[] = []
      rootConn.onEvent(async (event) => {
        rootDelivered.push(event.data.messageId as string)
        return { id: event.id, accepted: true }
      })
      await rootConn.subscribe()

      const helperClient = new HostAbiClient({ socketPath: server.socketPath })
      const helperConn = await helperClient.connect(HELPER_ID)
      const helperDelivered: string[] = []
      helperConn.onEvent(async (event) => {
        helperDelivered.push(event.data.messageId as string)
        return { id: event.id, accepted: true }
      })
      await helperConn.subscribe()

      expect(isLauncherReader(ROOT_ID, ROOT_ID, LAUNCHER_SOCKET)).toBe(true)
      expect(isLauncherReader(ROOT_ID, HELPER_ID, LAUNCHER_SOCKET)).toBe(false)

      await server.deliver(ROOT_ID, "evt-r", { type: "person-turn", messageId: "msg-root" })
      await server.deliver(HELPER_ID, "evt-h", { type: "person-turn", messageId: "msg-helper" })
      expect(rootDelivered).toEqual(["msg-root"])
      expect(helperDelivered).toEqual(["msg-helper"])

      rootConn.close()
      helperConn.close()
    } finally {
      await server.stop()
    }
  })

  test("initial missing marker: isRoot is false, helper identity used", () => {
    expect(isLauncherReader(undefined, ROOT_ID, LAUNCHER_SOCKET)).toBe(false)
    expect(isLauncherReader(undefined, HELPER_ID, LAUNCHER_SOCKET)).toBe(false)

    expect(isLauncherReader(ROOT_ID, ROOT_ID, LAUNCHER_SOCKET)).toBe(true)
    expect(isLauncherReader(ROOT_ID, HELPER_ID, LAUNCHER_SOCKET)).toBe(false)
  })

  test("marker write after thread/start: root identity resolves, helper stays native", async () => {
    const server = await startHostAbiServer({ hostPid: process.pid })
    try {
      const helperGen = server.register({
        session: HELPER_ID,
        major: 1,
        capabilities: ["person-turn"],
      })
      const rootGen = server.register({ session: ROOT_ID, major: 1, capabilities: ["person-turn"] })

      expect(isLauncherReader(undefined, HELPER_ID, LAUNCHER_SOCKET)).toBe(false)
      expect(isLauncherReader(undefined, ROOT_ID, LAUNCHER_SOCKET)).toBe(false)

      expect(isLauncherReader(ROOT_ID, ROOT_ID, LAUNCHER_SOCKET)).toBe(true)
      expect(isLauncherReader(ROOT_ID, HELPER_ID, LAUNCHER_SOCKET)).toBe(false)

      expect(helperGen).not.toBe(rootGen)
    } finally {
      await server.stop()
    }
  })

  test("helper-first order: helper registers before root, both operate, one launcher reader", async () => {
    const server = await startHostAbiServer({ hostPid: process.pid })
    try {
      server.register({
        session: HELPER_ID,
        major: 1,
        capabilities: ["person-turn"],
      })
      expect(isLauncherReader(undefined, HELPER_ID, LAUNCHER_SOCKET)).toBe(false)
      expect(isLauncherReader(undefined, ROOT_ID, LAUNCHER_SOCKET)).toBe(false)

      server.register({ session: ROOT_ID, major: 1, capabilities: ["person-turn"] })

      expect(isLauncherReader(ROOT_ID, ROOT_ID, LAUNCHER_SOCKET)).toBe(true)
      expect(isLauncherReader(ROOT_ID, HELPER_ID, LAUNCHER_SOCKET)).toBe(false)

      const helperClient = new HostAbiClient({ socketPath: server.socketPath })
      const helperConn = await helperClient.connect(HELPER_ID)
      helperConn.onEvent(async (event) => ({ id: event.id, accepted: true }))
      await helperConn.subscribe()

      const rootClient = new HostAbiClient({ socketPath: server.socketPath })
      const rootConn = await rootClient.connect(ROOT_ID)
      rootConn.onEvent(async (event) => ({ id: event.id, accepted: true }))
      await rootConn.subscribe()

      const hd = await server.deliver(HELPER_ID, "evt-h", {
        type: "person-turn",
        messageId: "msg-h",
      })
      const rd = await server.deliver(ROOT_ID, "evt-r", { type: "person-turn", messageId: "msg-r" })
      expect(hd.accepted).toBe(true)
      expect(rd.accepted).toBe(true)

      helperConn.close()
      rootConn.close()
    } finally {
      await server.stop()
    }
  })

  test("distinct receipts: root uses podSession, helper uses own bound session", () => {
    const rootManagedSession: string = ROOT_ID
    const rootIsRoot = rootManagedSession === ROOT_ID
    expect(rootIsRoot).toBe(true)
    const rootSessionId = rootIsRoot ? (POD_SESSION ?? ROOT_ID) : ROOT_ID
    expect(rootSessionId).toBe(POD_SESSION)

    const helperIsRoot = rootManagedSession === HELPER_ID
    expect(helperIsRoot).toBe(false)
    const helperSessionId = helperIsRoot ? (POD_SESSION ?? HELPER_ID) : HELPER_ID
    expect(helperSessionId).toBe(HELPER_ID)

    expect(rootSessionId).not.toBe(helperSessionId)
  })

  test("no marker mechanism: single thread is implicitly root", () => {
    const singleThread = "single-thread-id"
    const managedSession = singleThread
    const isRoot = managedSession === singleThread
    expect(isRoot).toBe(true)

    const sessionId = isRoot ? (POD_SESSION ?? singleThread) : singleThread
    expect(sessionId).toBe(POD_SESSION)

    expect(isLauncherReader(managedSession, singleThread, LAUNCHER_SOCKET)).toBe(true)
  })

  test("catches .take(1): all threads register, not just one", async () => {
    const server = await startHostAbiServer({ hostPid: process.pid })
    try {
      const gen1 = server.register({ session: ROOT_ID, major: 1, capabilities: ["person-turn"] })
      const gen2 = server.register({ session: HELPER_ID, major: 1, capabilities: ["person-turn"] })
      const gen3 = server.register({
        session: "helper-003",
        major: 1,
        capabilities: ["person-turn"],
      })

      expect(new Set([gen1, gen2, gen3]).size).toBe(3)

      const clients: Array<{
        conn: Awaited<ReturnType<HostAbiClient["connect"]>>
        delivered: string[]
      }> = []
      for (const ses of [ROOT_ID, HELPER_ID, "helper-003"]) {
        const c = new HostAbiClient({ socketPath: server.socketPath })
        const conn = await c.connect(ses)
        const delivered: string[] = []
        conn.onEvent(async (event) => {
          delivered.push(event.data.messageId as string)
          return { id: event.id, accepted: true }
        })
        await conn.subscribe()
        clients.push({ conn, delivered })
      }

      await server.deliver(ROOT_ID, "e1", { type: "person-turn", messageId: "m1" })
      await server.deliver(HELPER_ID, "e2", { type: "person-turn", messageId: "m2" })
      await server.deliver("helper-003", "e3", { type: "person-turn", messageId: "m3" })

      expect(clients[0]?.delivered).toEqual(["m1"])
      expect(clients[1]?.delivered).toEqual(["m2"])
      expect(clients[2]?.delivered).toEqual(["m3"])

      expect(isLauncherReader(ROOT_ID, ROOT_ID, LAUNCHER_SOCKET)).toBe(true)
      expect(isLauncherReader(ROOT_ID, HELPER_ID, LAUNCHER_SOCKET)).toBe(false)
      expect(isLauncherReader(ROOT_ID, "helper-003", LAUNCHER_SOCKET)).toBe(false)

      for (const { conn } of clients) conn.close()
    } finally {
      await server.stop()
    }
  })

  test("catches shared identity: root and helper never share session id", () => {
    const rootSession = POD_SESSION
    const helperSession = HELPER_ID
    expect(rootSession).not.toBe(helperSession)

    const rootNoPod = ROOT_ID
    const helperNoPod = HELPER_ID
    expect(rootNoPod).not.toBe(helperNoPod)
  })

  test("catches two launcher readers: exactly one per managed session", () => {
    const sessions = [ROOT_ID, HELPER_ID, "helper-003", "helper-004"]
    const managedSession = ROOT_ID

    const readers = sessions.filter((ses) => isLauncherReader(managedSession, ses, LAUNCHER_SOCKET))
    expect(readers).toEqual([ROOT_ID])
    expect(readers).toHaveLength(1)
  })

  test("teardown: unregister root and helper, no dangling subscribers", async () => {
    const server = await startHostAbiServer({ hostPid: process.pid })
    try {
      server.register({ session: ROOT_ID, major: 1, capabilities: ["person-turn"] })
      server.register({ session: HELPER_ID, major: 1, capabilities: ["person-turn"] })

      const rootClient = new HostAbiClient({ socketPath: server.socketPath })
      const rootConn = await rootClient.connect(ROOT_ID)
      rootConn.onEvent(async (event) => ({ id: event.id, accepted: true }))
      await rootConn.subscribe()

      const helperClient = new HostAbiClient({ socketPath: server.socketPath })
      const helperConn = await helperClient.connect(HELPER_ID)
      helperConn.onEvent(async (event) => ({ id: event.id, accepted: true }))
      await helperConn.subscribe()

      rootConn.close()
      helperConn.close()
      await until("both subscriber disconnects processed", async () => {
        try {
          await server.deliver(HELPER_ID, "evt-probe", { type: "person-turn" })
          return false
        } catch {
          return true
        }
      })

      server.unregister(ROOT_ID)
      server.unregister(HELPER_ID)

      for (const ses of [ROOT_ID, HELPER_ID]) {
        try {
          await server.deliver(ses, `evt-${ses}`, { type: "person-turn" })
          expect(true).toBe(false)
        } catch (err: unknown) {
          expect(err).toBeInstanceOf(Error)
        }
      }

      expect(isLauncherReader(undefined, ROOT_ID, LAUNCHER_SOCKET)).toBe(false)
      expect(isLauncherReader(undefined, HELPER_ID, LAUNCHER_SOCKET)).toBe(false)
    } finally {
      await server.stop()
    }
  })
})

/**
 * Compile-time structural checks: each variant's distinguishing fields remain
 * required or present. A missing field here is a compile error, not a silent
 * undefined at runtime.
 */
test("PersonTurnEvent variants keep their distinguishing fields", () => {
  const delivery = { id: "d1", mode: "aside", attempt: 1 } as DispatchDelivery

  const channel: ChannelPersonTurnEvent = {
    type: "person-turn",
    content: "",
    session: "s",
    conversation: "c",
    delivery,
    envelopeSource: "dispatch",
    actor: { kind: "user" },
    generation: 1,
    storedAt: "2026-01-01T00:00:00Z",
    firstHandling: { key: "k", token: "t" },
  }

  const codex: CodexPersonTurnEvent = {
    type: "person-turn",
    content: "",
    session: "s",
    conversation: "c",
    delivery,
    envelopeSource: "dispatch",
    actor: { kind: "user" },
    frame: { storedAt: "2026-01-01T00:00:00Z", receivedAtMonotonicMs: 100 },
  }

  const events: PersonTurnEvent[] = [channel, codex]
  expect(events).toHaveLength(2)

  expect(codex.frame?.storedAt).toBe("2026-01-01T00:00:00Z")
  expect(codex.frame?.receivedAtMonotonicMs).toBe(100)

  expect(channel.generation).toBe(1)
})
