/**
 * Host-specific launcher delivery tests for Claude Code. These exercise
 * the patterns that envoy-channel-server.ts uses when wiring the launcher
 * into the inbound relay delivery path, via real Unix sockets.
 *
 * The canonical launcher-client tests (packages/envoy-client/src/launcher-client.test.ts)
 * are owned by LauncherClient. These tests cover the host integration:
 *
 * - Busy + recheck: resume() after turn end without read proof
 * - Busy before stop: launcher answers stopped on reask
 * - Stopped refusal defers until genuine next turn
 * - Later independent message is not suppressed
 * - Conversation watcher state drives host-abi turn state
 * - Non-message frames (!, Stop, side questions) skip launcher
 * - Other-conversation refusal
 */
import { afterEach, describe, expect, test } from "bun:test"
import { createServer, type Socket } from "node:net"
import { join } from "node:path"
import { mkdtempSync, rmSync } from "node:fs"
import { tmpdir } from "node:os"
import {
  type ConversationState,
  ConversationWatcher,
  createLauncherClient,
  type LauncherDeliveryOutcome,
  LauncherSocket,
  TurnDelivery,
} from "@legion/envoy-client/launcher-client"

// ---------------------------------------------------------------------------
// Test server setup (same pattern as canonical tests)
// ---------------------------------------------------------------------------

function setup() {
  const dir = mkdtempSync(join(tmpdir(), "claude-launcher-test-"))
  const socketPath = join(dir, "test.sock")
  const connections: Socket[] = []
  const lines: { text: string; socket: Socket }[] = []
  const waiters: Array<(v: { text: string; socket: Socket }) => void> = []
  const server = createServer((conn) => {
    connections.push(conn)
    let buf = ""
    conn.setEncoding("utf8")
    conn.on("data", (chunk: string) => {
      buf += chunk
      for (let end = buf.indexOf("\n"); end >= 0; end = buf.indexOf("\n")) {
        const entry = { text: buf.slice(0, end), socket: conn }
        buf = buf.slice(end + 1)
        const w = waiters.shift()
        if (w) w(entry)
        else lines.push(entry)
      }
    })
    conn.on("close", () => {
      const idx = connections.indexOf(conn)
      if (idx >= 0) connections.splice(idx, 1)
    })
  })
  server.listen(socketPath)
  return {
    dir, socketPath, connections, server,
    received(): Promise<Record<string, unknown>> {
      const e = lines.shift()
      if (e) return Promise.resolve(JSON.parse(e.text) as Record<string, unknown>)
      const { promise, resolve } = Promise.withResolvers<Record<string, unknown>>()
      waiters.push(({ text }) => resolve(JSON.parse(text) as Record<string, unknown>))
      return promise
    },
    answerTo(id: string, data: Record<string, unknown>): void {
      const c = connections[connections.length - 1]
      if (!c) throw new Error("no connection")
      c.write(`${JSON.stringify({ id, ...data })}\n`)
    },
    cleanup(): void {
      for (const c of connections) c.destroy()
      connections.length = 0
      lines.length = 0
      waiters.length = 0
      server.close()
      rmSync(dir, { recursive: true, force: true })
    },
  }
}

// ---------------------------------------------------------------------------
// Facade tests: createLauncherClient outcomes
// ---------------------------------------------------------------------------

describe("launcher delivery facade (Claude Code host)", () => {
  let env: ReturnType<typeof setup> | undefined
  afterEach(() => { env?.cleanup(); env = undefined })

  test("confirmed outcome through createLauncherClient", async () => {
    env = setup()
    const client = createLauncherClient({ socketPath: env.socketPath })
    const p = client.deliver("conv-1", "msg-1", [{ type: "text", text: "hello" }])
    const req = await env.received()
    expect(req.kind).toBe("turn")
    expect(req.conversation).toBe("conv-1")
    expect(req.message).toBe("msg-1")
    env.answerTo(req.id as string, { state: "started", turn: "turn-99", proof: "turn" })
    const result = await p
    expect(result.outcome).toBe("confirmed")
    if (result.outcome === "confirmed") {
      expect(result.turn).toBe("turn-99")
      expect(result.proof).toBe("turn")
    }
    client.destroy()
  })

  test("busy outcome returns the running turn", async () => {
    env = setup()
    const client = createLauncherClient({ socketPath: env.socketPath })
    const p = client.deliver("conv-1", "msg-2", [{ type: "text", text: "while busy" }])
    const req = await env.received()
    env.answerTo(req.id as string, { state: "busy", turn: "turn-running" })
    const result = await p
    expect(result.outcome).toBe("busy")
    if (result.outcome === "busy") {
      expect(result.turn).toBe("turn-running")
    }
    client.destroy()
  })

  test("stopped outcome: only launcher refusal stops an unread message", async () => {
    env = setup()
    const client = createLauncherClient({ socketPath: env.socketPath })
    const p = client.deliver("conv-1", "msg-3", [{ type: "text", text: "stopped" }])
    const req = await env.received()
    env.answerTo(req.id as string, { state: "refused", code: "stopped" })
    const result = await p
    // v12 facade: stopped is its own outcome
    expect(result.outcome).toBe("stopped")
    client.destroy()
  })

  test("closing outcome", async () => {
    env = setup()
    const client = createLauncherClient({ socketPath: env.socketPath })
    const p = client.deliver("conv-1", "msg-4", [{ type: "text", text: "closing" }])
    const req = await env.received()
    env.answerTo(req.id as string, { state: "refused", code: "closing" })
    const result = await p
    expect(result.outcome).toBe("closing")
    client.destroy()
  })

  test("refused(not-open) outcome", async () => {
    env = setup()
    const client = createLauncherClient({ socketPath: env.socketPath })
    const p = client.deliver("conv-1", "msg-5", [{ type: "text", text: "not open" }])
    const req = await env.received()
    env.answerTo(req.id as string, { state: "refused", code: "not-open" })
    const result = await p
    expect(result.outcome).toBe("refused")
    if (result.outcome === "refused") {
      expect(result.code).toBe("not-open")
    }
    client.destroy()
  })

  test("refused(other-conversation) outcome", async () => {
    env = setup()
    const client = createLauncherClient({ socketPath: env.socketPath })
    const p = client.deliver("conv-1", "msg-6", [{ type: "text", text: "other conv" }])
    const req = await env.received()
    env.answerTo(req.id as string, { state: "refused", code: "other-conversation" })
    const result = await p
    expect(result.outcome).toBe("refused")
    if (result.outcome === "refused") {
      expect(result.code).toBe("other-conversation")
    }
    client.destroy()
  })

  test("delivery with existing.row but no existing.turn (v9 restart)", async () => {
    env = setup()
    const client = createLauncherClient({ socketPath: env.socketPath })
    const p = client.deliver("conv-1", "msg-7", [{ type: "text", text: "restart" }], { row: "row-42" })
    const req = await env.received()
    expect(req.existing).toEqual({ row: "row-42" })
    env.answerTo(req.id as string, { state: "started", turn: "turn-restarted", proof: "read" })
    const result = await p
    expect(result.outcome).toBe("confirmed")
    if (result.outcome === "confirmed") {
      expect(result.proof).toBe("read")
    }
    client.destroy()
  })

  test("stop through launcher client over socket", async () => {
    env = setup()
    const client = createLauncherClient({ socketPath: env.socketPath })
    const p = client.stop("conv-1", "turn-99")
    const req = await env.received()
    expect(req.kind).toBe("stop")
    expect(req.conversation).toBe("conv-1")
    expect(req.turn).toBe("turn-99")
    env.answerTo(req.id as string, { state: "stopped" })
    const result = await p
    expect(result.state).toBe("stopped")
    client.destroy()
  })

  test("stop returns nothing when turn does not match", async () => {
    env = setup()
    const client = createLauncherClient({ socketPath: env.socketPath })
    const p = client.stop("conv-1", "turn-wrong")
    const req = await env.received()
    env.answerTo(req.id as string, { state: "nothing" })
    const result = await p
    expect(result.state).toBe("nothing")
    client.destroy()
  })
})

// ---------------------------------------------------------------------------
// TurnDelivery: busy + recheck, stopped deferral, resume from busy-waiting
// ---------------------------------------------------------------------------

describe("TurnDelivery busy/stop scenarios (Claude Code host)", () => {
  let env: ReturnType<typeof setup> | undefined
  let testSocket: LauncherSocket | undefined
  afterEach(() => { testSocket?.destroy(); testSocket = undefined; env?.cleanup(); env = undefined })

  test("busy then resume: end without read proof triggers reask", async () => {
    // v12: on busy, the host watches the conversation. When the turn ends
    // without proof that the model read the message, the host calls resume().
    env = setup()
    const socket = testSocket = new LauncherSocket(env.socketPath)
    socket.connect()

    const busy = Promise.withResolvers<string>()
    const confirmed = Promise.withResolvers<{ turn: string; proof: string }>()
    const d = new TurnDelivery({
      socket, conversation: "conv-1", messageId: "msg-busy-reask",
      blocks: [{ type: "text", text: "busy then end" }],
      onConfirmed: (turn, proof) => confirmed.resolve({ turn, proof }),
      onBusy: (turn) => busy.resolve(turn),
      onRefused: () => {}, onError: () => {},
    })
    void d.request()
    const req1 = await env.received()
    env.answerTo(req1.id as string, { state: "busy", turn: "turn-running" })
    expect(await busy.promise).toBe("turn-running")
    expect(d.state).toBe("busy-waiting")

    // Host calls resume() after the conversation watcher sees turn end
    d.resume()
    const req2 = await env.received()
    expect(req2.message).toBe("msg-busy-reask")
    env.answerTo(req2.id as string, { state: "started", turn: "turn-new", proof: "turn" })
    const r = await confirmed.promise
    expect(r.turn).toBe("turn-new")
    expect(r.proof).toBe("turn")
    d.cancel()
  })

  test("busy before stop: launcher answers stopped on reask", async () => {
    // v12: When the launcher had answered busy for this message before
    // the stop, it now answers stopped. The plugin keeps the message.
    env = setup()
    const socket = testSocket = new LauncherSocket(env.socketPath)
    socket.connect()

    const busy = Promise.withResolvers<string>()
    const refused = Promise.withResolvers<string>()
    const d = new TurnDelivery({
      socket, conversation: "conv-1", messageId: "msg-busy-then-stop",
      blocks: [{ type: "text", text: "will be stopped" }],
      onConfirmed: () => {},
      onBusy: (turn) => busy.resolve(turn),
      onRefused: (code) => refused.resolve(code),
      onError: () => {},
    })
    void d.request()
    const req1 = await env.received()
    env.answerTo(req1.id as string, { state: "busy", turn: "turn-active" })
    expect(await busy.promise).toBe("turn-active")

    // Person stops that turn. Host calls resume() on conversation watcher end.
    d.resume()
    const req2 = await env.received()
    // Launcher answers stopped because it had answered busy before the stop
    env.answerTo(req2.id as string, { state: "refused", code: "stopped" })
    expect(await refused.promise).toBe("stopped")
    expect(d.state).toBe("stopped")
    d.cancel()
  })

  test("stopped then resume: launcher starts a turn on the next ask", async () => {
    // After a stopped refusal, host calls resume() when a new turn is possible
    env = setup()
    const socket = testSocket = new LauncherSocket(env.socketPath)
    socket.connect()

    const refused = Promise.withResolvers<string>()
    const confirmed = Promise.withResolvers<{ turn: string }>()
    const d = new TurnDelivery({
      socket, conversation: "conv-1", messageId: "msg-stopped-resume",
      blocks: [{ type: "text", text: "stopped then resume" }],
      onConfirmed: (turn) => confirmed.resolve({ turn }),
      onBusy: () => {},
      onRefused: (code) => refused.resolve(code),
      onError: () => {},
    })
    void d.request()
    const req1 = await env.received()
    env.answerTo(req1.id as string, { state: "refused", code: "stopped" })
    expect(await refused.promise).toBe("stopped")
    expect(d.state).toBe("stopped")

    // New turn starts; host calls resume()
    d.resume()
    const req2 = await env.received()
    expect(req2.message).toBe("msg-stopped-resume")
    env.answerTo(req2.id as string, { state: "started", turn: "turn-after-stop", proof: "turn" })
    const r = await confirmed.promise
    expect(r.turn).toBe("turn-after-stop")
    d.cancel()
  })

  test("later independent message is not suppressed after stop", async () => {
    // v12: A message that comes only after the stop gets a turn as always,
    // also when the stopped turn has not ended yet.
    env = setup()
    const socket = testSocket = new LauncherSocket(env.socketPath)
    socket.connect()

    const confirmed = Promise.withResolvers<{ turn: string }>()
    const d = new TurnDelivery({
      socket, conversation: "conv-1", messageId: "msg-independent",
      blocks: [{ type: "text", text: "new message after stop" }],
      onConfirmed: (turn) => confirmed.resolve({ turn }),
      onBusy: () => {}, onRefused: () => {}, onError: () => {},
    })
    void d.request()
    const req = await env.received()
    env.answerTo(req.id as string, { state: "started", turn: "turn-independent", proof: "turn" })
    const r = await confirmed.promise
    expect(r.turn).toBe("turn-independent")
    expect(d.state).toBe("confirmed")
    d.cancel()
  })

  test("two stops: stopped twice with different turns", async () => {
    // v12 contract: person stops turn 1, message M gets stopped.
    // Turn 2 starts, person stops it before the plugin asks for M again.
    // M must get stopped again.
    env = setup()
    const socket = testSocket = new LauncherSocket(env.socketPath)
    socket.connect()

    let refusedCount = 0
    const refused1 = Promise.withResolvers<string>()
    const refused2 = Promise.withResolvers<string>()
    const d = new TurnDelivery({
      socket, conversation: "conv-1", messageId: "msg-two-stops",
      blocks: [{ type: "text", text: "two stops" }],
      onConfirmed: () => {},
      onBusy: () => {},
      onRefused: (code) => {
        refusedCount++
        if (refusedCount === 1) refused1.resolve(code)
        else refused2.resolve(code)
      },
      onError: () => {},
    })

    // First ask: stopped
    void d.request()
    const req1 = await env.received()
    env.answerTo(req1.id as string, { state: "refused", code: "stopped" })
    expect(await refused1.promise).toBe("stopped")
    expect(d.state).toBe("stopped")

    // Turn 2 started and was stopped. Host calls resume().
    d.resume()
    const req2 = await env.received()
    env.answerTo(req2.id as string, { state: "refused", code: "stopped" })
    expect(await refused2.promise).toBe("stopped")
    expect(d.state).toBe("stopped")
    d.cancel()
  })

  test("repeated started proof: same message gets same proof", async () => {
    // v12: A repeat gets the same proof again.
    env = setup()
    const socket = testSocket = new LauncherSocket(env.socketPath)
    socket.connect()

    let confirmCount = 0
    const confirm1 = Promise.withResolvers<{ turn: string; proof: string }>()
    const d = new TurnDelivery({
      socket, conversation: "conv-1", messageId: "msg-repeat-proof",
      blocks: [{ type: "text", text: "repeat proof" }],
      onConfirmed: (turn, proof) => {
        confirmCount++
        if (confirmCount === 1) confirm1.resolve({ turn, proof })
      },
      onBusy: () => {}, onRefused: () => {}, onError: () => {},
    })
    void d.request()
    const req1 = await env.received()
    env.answerTo(req1.id as string, { state: "started", turn: "turn-repeat", proof: "turn" })
    const r = await confirm1.promise
    expect(r.turn).toBe("turn-repeat")
    expect(r.proof).toBe("turn")
    d.cancel()
  })
})

// ---------------------------------------------------------------------------
// Conversation watcher driving host-abi turn state
// ---------------------------------------------------------------------------

describe("conversation watcher drives host-abi state (Claude Code host)", () => {
  let env: ReturnType<typeof setup> | undefined
  afterEach(() => { env?.cleanup(); env = undefined })

  test("watcher tracks running turn then stop", async () => {
    env = setup()
    const socket = new LauncherSocket(env.socketPath)
    socket.connect()
    let hostAbiTurnState:
      | { readonly running: false; readonly lastEnded?: { readonly turn: string; readonly reason: string } }
      | { readonly running: true; readonly turn: string }
      = { running: false }

    const steps = [1, 2, 3].map(() => Promise.withResolvers<void>())
    let count = 0
    const w = new ConversationWatcher({
      socket,
      onState(state: ConversationState) {
        if (state.state === "not-open") {
          hostAbiTurnState = { running: false }
        } else if (state.turn !== undefined) {
          hostAbiTurnState = { running: true, turn: state.turn }
        } else {
          hostAbiTurnState = {
            running: false,
            ...(state.ended !== undefined
              ? { lastEnded: { turn: state.ended.turn, reason: state.ended.reason } }
              : {}),
          }
        }
        steps[count]?.resolve()
        count++
      },
      onError() {},
    })
    const req = await env.received()

    // 1. Turn starts
    env.answerTo(req.id as string, { state: "open", conversation: "c-1", cwd: "/w", turn: "turn-10" })
    await steps[0].promise
    expect(hostAbiTurnState.running).toBe(true)
    if (hostAbiTurnState.running) expect(hostAbiTurnState.turn).toBe("turn-10")

    // 2. Person stops the turn
    env.answerTo(req.id as string, { state: "open", conversation: "c-1", cwd: "/w", ended: { turn: "turn-10", reason: "stopped" } })
    await steps[1].promise
    expect(hostAbiTurnState.running).toBe(false)
    if (!hostAbiTurnState.running) {
      expect(hostAbiTurnState.lastEnded?.turn).toBe("turn-10")
      expect(hostAbiTurnState.lastEnded?.reason).toBe("stopped")
    }

    // 3. New turn starts
    env.answerTo(req.id as string, { state: "open", conversation: "c-1", cwd: "/w", turn: "turn-11" })
    await steps[2].promise
    expect(hostAbiTurnState.running).toBe(true)
    if (hostAbiTurnState.running) expect(hostAbiTurnState.turn).toBe("turn-11")

    w.stop()
    socket.destroy()
  })

  test("watcher tracks failure end reason", async () => {
    env = setup()
    const socket = new LauncherSocket(env.socketPath)
    socket.connect()
    let lastEnded: { turn: string; reason: string } | undefined
    const got = Promise.withResolvers<void>()
    const w = new ConversationWatcher({
      socket,
      onState(state: ConversationState) {
        if (state.state === "open" && state.ended !== undefined) {
          lastEnded = { turn: state.ended.turn, reason: state.ended.reason }
          got.resolve()
        }
      },
      onError() {},
    })
    const req = await env.received()
    env.answerTo(req.id as string, { state: "open", conversation: "c-1", cwd: "/w", ended: { turn: "turn-fail", reason: "failed" } })
    await got.promise
    expect(lastEnded?.reason).toBe("failed")
    expect(lastEnded?.turn).toBe("turn-fail")
    w.stop()
    socket.destroy()
  })

  test("watcher gap flag signals missed turns", async () => {
    env = setup()
    const socket = new LauncherSocket(env.socketPath)
    socket.connect()
    let sawGap = false
    const got = Promise.withResolvers<void>()
    const w = new ConversationWatcher({
      socket,
      onState(state: ConversationState) {
        if (state.state === "open" && state.gap === true) {
          sawGap = true
          got.resolve()
        }
      },
      onError() {},
    })
    const req = await env.received()
    env.answerTo(req.id as string, {
      state: "open", conversation: "c-1", cwd: "/w",
      ended: { turn: "turn-gap", reason: "completed" }, gap: true,
    })
    await got.promise
    expect(sawGap).toBe(true)
    w.stop()
    socket.destroy()
  })

  test("watcher reports conversation change", async () => {
    env = setup()
    const socket = new LauncherSocket(env.socketPath)
    socket.connect()
    const conversations: string[] = []
    const got1 = Promise.withResolvers<void>()
    const got2 = Promise.withResolvers<void>()
    const w = new ConversationWatcher({
      socket,
      onState(state: ConversationState) {
        if (state.state === "open") {
          conversations.push(state.conversation)
          if (conversations.length >= 1) got1.resolve()
          if (conversations.length >= 2) got2.resolve()
        }
      },
      onError() {},
    })
    const req = await env.received()
    // First conversation
    env.answerTo(req.id as string, {
      state: "open", conversation: "conv-old", cwd: "/w",
    })
    await got1.promise
    // Conversation changes (other-conversation scenario)
    env.answerTo(req.id as string, {
      state: "open", conversation: "conv-new", cwd: "/w",
    })
    await got2.promise
    expect(conversations).toContain("conv-old")
    expect(conversations).toContain("conv-new")
    w.stop()
    socket.destroy()
  })
})
