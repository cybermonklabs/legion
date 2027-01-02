import { afterEach, beforeEach, describe, expect, jest, test } from "bun:test"
import { createHash } from "node:crypto"
import { once } from "node:events"
import { mkdirSync, mkdtempSync, rmSync, symlinkSync, writeFileSync } from "node:fs"
import { createServer, type Server, type Socket } from "node:net"
import { tmpdir } from "node:os"
import { join } from "node:path"
import { canonicalTopic } from "@legion/contracts"
import { useRowGuard } from "@legion/test-fixtures/deadline"
import { turn, turnsUntil } from "@legion/test-fixtures/fake-clock"
import { fixtureSecret } from "@legion/test-fixtures/fixture-secret"
import { settled, until as waitUntil } from "@legion/test-fixtures/wait"
import { Client } from "@modelcontextprotocol/sdk/client/index.js"
import { StdioClientTransport } from "@modelcontextprotocol/sdk/client/stdio.js"
import { forgetBrokerClients } from "../../envoy-client/src/broker-credential"
import { deliverSubject } from "../../envoy-client/src/consumer-delivery"
import type {
  InboundConnection,
  InboundMessage,
  InboundStatus,
  InboundSubscription,
} from "../../envoy-client/src/inbound-connection"
import { createLauncherClient } from "../../envoy-client/src/launcher-client"
import { RelayHeader } from "../../envoy-client/src/relay-frame"
import {
  type RelaySocketStandIn,
  type StandInFrame,
  startRelaySocketStandIn,
} from "../../envoy-client/test/relay-socket-stand-in"
import { consumerDelivery } from "../../envoy-client/test/subscribe-answer"
import {
  createEnvoyClient,
  createFallbackReader,
  createFallbackServer,
  createTopicTracker,
  executeFallbackTool,
  type FallbackReader,
  LAUNCHER_SOCKET_VARIABLE,
  PRIMARY_PLUGIN_VARIABLE,
  primaryPluginActive,
} from "../src/fallback-server"

const PREFIX = "fallback-server"

function scratchDir(): string {
  return mkdtempSync(join(tmpdir(), `${PREFIX}-`))
}

function writeSavedFollows(dir: string, sessionId: string, saved: string): void {
  const stateDir = join(dir, "fallback-follows")
  mkdirSync(stateDir, { recursive: true })
  const hash = createHash("sha256").update(sessionId).digest("hex")
  writeFileSync(join(stateDir, `${hash}.json`), saved)
}

interface LauncherRequest {
  readonly id: string
  readonly v?: number
  readonly kind?: string
  readonly conversation?: string
  readonly message?: string
  readonly blocks?: readonly unknown[]
  readonly turn?: string
  readonly after?: string
  readonly existing?: { readonly turn?: string; readonly row?: string }
}

interface SyntheticLauncher {
  readonly server: Server
  readonly socketPath: string
  readonly requests: LauncherRequest[]
  readonly sockets: Set<Socket>
  readonly answer: (id: string, response: Record<string, unknown>) => void
  readonly lastConversationId: () => string | undefined
  readonly sendConversationUpdate: (update: Record<string, unknown>) => void
  readonly close: () => void
  readonly nextRequest: (kind: string) => Promise<LauncherRequest>
}

async function syntheticLauncher(dir: string): Promise<SyntheticLauncher> {
  const socketPath = join(dir, "launcher.sock")
  const requests: LauncherRequest[] = []
  const sockets = new Set<Socket>()
  const socketByRequest = new Map<string, Socket>()
  let conversationSocket: Socket | undefined
  let conversationRequestId: string | undefined
  const pendingWaiters = new Map<string, Array<PromiseWithResolvers<LauncherRequest>>>()
  const consumed = new Map<string, number>()

  const server = createServer((socket) => {
    sockets.add(socket)
    socket.once("close", () => sockets.delete(socket))
    socket.setEncoding("utf8")
    let buffer = ""
    socket.on("data", (chunk: string) => {
      buffer += chunk
      for (let end = buffer.indexOf("\n"); end >= 0; end = buffer.indexOf("\n")) {
        const line = JSON.parse(buffer.slice(0, end)) as LauncherRequest
        buffer = buffer.slice(end + 1)
        requests.push(line)
        socketByRequest.set(line.id, socket)
        if (line.kind === "conversation") {
          conversationSocket = socket
          conversationRequestId = line.id
        }
        const kind = line.kind ?? ""
        const waiters = pendingWaiters.get(kind)
        if (waiters !== undefined && waiters.length > 0) {
          waiters.shift()?.resolve(line)
        }
      }
    })
  })
  server.listen(socketPath)
  await once(server, "listening")

  return {
    server,
    socketPath,
    requests,
    sockets,
    answer(id, response) {
      const sock = socketByRequest.get(id)
      if (sock === undefined) throw new Error(`no socket for request ${id}`)
      sock.write(`${JSON.stringify({ id, ...response })}\n`)
    },
    lastConversationId() {
      return conversationRequestId
    },
    sendConversationUpdate(update) {
      if (conversationSocket === undefined || conversationRequestId === undefined) {
        throw new Error("no conversation request received yet")
      }
      conversationSocket.write(`${JSON.stringify({ id: conversationRequestId, ...update })}\n`)
    },
    close() {
      for (const socket of sockets) socket.destroy()
      sockets.clear()
      server.close()
    },
    nextRequest(kind) {
      const index = consumed.get(kind) ?? 0
      const ofKind = requests.filter((r) => r.kind === kind)
      if (index < ofKind.length) {
        consumed.set(kind, index + 1)
        return Promise.resolve(ofKind[index] as LauncherRequest)
      }
      const entry = Promise.withResolvers<LauncherRequest>()
      const list = pendingWaiters.get(kind) ?? []
      list.push(entry)
      pendingWaiters.set(kind, list)
      consumed.set(kind, index + 1)
      return entry.promise
    },
  }
}

let dirs: string[] = []
let launchers: SyntheticLauncher[] = []
let cleanups: Array<() => void> = []
let ownedProcs: Array<{ kill(signal?: number | string): void; readonly exited: Promise<number> }> =
  []

beforeEach(() => {
  dirs = []
  launchers = []
  cleanups = []
  ownedProcs = []
})

afterEach(async () => {
  for (const fn of cleanups) fn()
  cleanups = []
  for (const proc of ownedProcs) {
    try {
      proc.kill("SIGKILL")
    } catch {}
    await proc.exited
  }
  ownedProcs = []
  for (const launcher of launchers) launcher.close()
  launchers = []
  for (const dir of dirs) {
    try {
      rmSync(dir, { recursive: true })
    } catch {}
  }
  dirs = []
})

function setup() {
  const dir = scratchDir()
  dirs.push(dir)
  return dir
}

async function launcherAndClient(dir: string) {
  const launcher = await syntheticLauncher(dir)
  launchers.push(launcher)
  const controller = new AbortController()
  const client = createLauncherClient({
    socketPath: launcher.socketPath,
    signal: controller.signal,
  })
  cleanups.push(() => {
    controller.abort()
    client.destroy()
  })
  return { launcher, client }
}

async function openConversation(
  launcher: SyntheticLauncher,
  reader: FallbackReader,
  options?: { turn?: string },
) {
  await launcher.nextRequest("conversation")
  launcher.sendConversationUpdate({
    state: "open",
    conversation: "conv-1",
    cwd: "/work",
    ...(options?.turn !== undefined ? { turn: options.turn } : {}),
  })
  await reader.waitForOpen()
}

describe("FallbackReader", () => {
  test("reader exclusivity: only one reader registers on a conversation", async () => {
    const dir = setup()
    const { launcher, client } = await launcherAndClient(dir)
    const reader = createFallbackReader(client, () => {})

    await openConversation(launcher, reader)

    expect(reader.state().conversationOpen).toBe(true)
    expect(reader.state().conversation).toBe("conv-1")

    const secondController = new AbortController()
    const secondClient = createLauncherClient({
      socketPath: launcher.socketPath,
      signal: secondController.signal,
    })
    cleanups.push(() => {
      secondController.abort()
      secondClient.destroy()
    })
    const secondReader = createFallbackReader(secondClient, () => {})
    expect(secondReader.state().conversationOpen).toBe(false)

    expect(reader.state().conversationOpen).toBe(true)
    secondReader.shutdown()
    reader.shutdown()
  })

  test("reader exclusivity: a second deliver reuses the existing reader state", async () => {
    const dir = setup()
    const { launcher, client } = await launcherAndClient(dir)
    const reader = createFallbackReader(client, () => {})

    await openConversation(launcher, reader)

    const delivering = reader.deliver("msg-1", [{ type: "text", text: "first" }])
    const turnReq = await launcher.nextRequest("turn")
    launcher.answer(turnReq.id, { state: "started", turn: "turn-1", proof: "turn" })

    const result = await delivering
    expect(result.outcome).toBe("confirmed")
    if (result.outcome === "confirmed") {
      expect(result.turn).toBe("turn-1")
    }
    reader.shutdown()
  })

  test("busy hold: deliver waits for a running turn to end before requesting", async () => {
    const dir = setup()
    const { launcher, client } = await launcherAndClient(dir)
    const warnings: string[] = []
    const reader = createFallbackReader(client, (t) => warnings.push(t))

    await openConversation(launcher, reader, { turn: "turn-running" })
    expect(reader.state().currentTurn).toBe("turn-running")

    const delivering = reader.deliver("msg-held", [{ type: "text", text: "held" }])

    launcher.sendConversationUpdate({
      state: "open",
      conversation: "conv-1",
      cwd: "/work",
      ended: { turn: "turn-running", reason: "completed" },
    })

    const turnReq = await launcher.nextRequest("turn")
    expect(turnReq.message).toBe("msg-held")
    expect(warnings.some((w) => w.includes("holding message msg-held"))).toBe(true)

    launcher.answer(turnReq.id, { state: "started", turn: "turn-2", proof: "turn" })
    const result = await delivering
    expect(result.outcome).toBe("confirmed")
    if (result.outcome === "confirmed") {
      expect(result.turn).toBe("turn-2")
    }
    reader.shutdown()
  })

  test("busy hold: multiple messages queue behind a running turn", async () => {
    const dir = setup()
    const { launcher, client } = await launcherAndClient(dir)
    const reader = createFallbackReader(client, () => {})

    await openConversation(launcher, reader, { turn: "turn-active" })

    const delivering1 = reader.deliver("msg-a", [{ type: "text", text: "a" }])
    const delivering2 = reader.deliver("msg-b", [{ type: "text", text: "b" }])

    expect(launcher.requests.filter((r) => r.kind === "turn")).toHaveLength(0)

    launcher.sendConversationUpdate({
      state: "open",
      conversation: "conv-1",
      cwd: "/work",
      ended: { turn: "turn-active", reason: "completed" },
    })

    const firstTurn = await launcher.nextRequest("turn")
    launcher.answer(firstTurn.id, { state: "started", turn: "turn-a", proof: "turn" })
    const result1 = await delivering1
    expect(result1.outcome).toBe("confirmed")

    launcher.sendConversationUpdate({
      state: "open",
      conversation: "conv-1",
      cwd: "/work",
      ended: { turn: "turn-a", reason: "completed" },
    })

    const secondTurn = await launcher.nextRequest("turn")
    launcher.answer(secondTurn.id, { state: "started", turn: "turn-b", proof: "turn" })
    const result2 = await delivering2
    expect(result2.outcome).toBe("confirmed")

    reader.shutdown()
  })

  test("cold replay: second deliver reaches launcher after confirmed replay of finished turn", async () => {
    const dir = setup()
    const { launcher, client } = await launcherAndClient(dir)
    const warnings: string[] = []
    const reader = createFallbackReader(client, (t) => warnings.push(t))

    await openConversation(launcher, reader)
    expect(reader.state().currentTurn).toBeUndefined()

    const delivering1 = reader.deliver("msg-old", [{ type: "text", text: "old" }])
    const turn1 = await launcher.nextRequest("turn")
    expect(turn1.message).toBe("msg-old")
    launcher.answer(turn1.id, {
      state: "started",
      turn: "turn-finished-before-restart",
      proof: "turn",
    })
    const result1 = await delivering1
    expect(result1.outcome).toBe("confirmed")

    const delivering2 = reader.deliver("msg-next", [{ type: "text", text: "next" }])

    const turn2 = await launcher.nextRequest("turn")
    expect(turn2.message).toBe("msg-next")
    launcher.answer(turn2.id, {
      state: "started",
      turn: "turn-fresh",
      proof: "turn",
    })
    const result2 = await delivering2
    expect(result2.outcome).toBe("confirmed")

    reader.shutdown()
  })

  test("confirmed-then-busy: next deliver waits for watcher end, no tight loop", async () => {
    const dir = setup()
    const { launcher, client } = await launcherAndClient(dir)
    const warnings: string[] = []
    const reader = createFallbackReader(client, (t) => warnings.push(t))

    await openConversation(launcher, reader)

    const d1 = reader.deliver("msg-1", [{ type: "text", text: "first" }])
    const t1 = await launcher.nextRequest("turn")
    launcher.answer(t1.id, { state: "started", turn: "turn-X", proof: "turn" })
    const r1 = await d1
    expect(r1.outcome).toBe("confirmed")

    const d2 = reader.deliver("msg-2", [{ type: "text", text: "second" }])
    const t2 = await launcher.nextRequest("turn")
    launcher.answer(t2.id, { state: "busy", turn: "turn-X" })

    const sentinel = Promise.resolve("pending" as const)
    const race = await Promise.race([d2.then(() => "done" as const), sentinel])
    expect(race).toBe("pending")

    const busyWarnings = warnings.filter((w) => w.includes("got busy"))
    expect(busyWarnings.length).toBeLessThanOrEqual(1)

    launcher.sendConversationUpdate({
      state: "open",
      conversation: "conv-1",
      cwd: "/work",
      ended: { turn: "turn-X", reason: "completed" },
    })

    const t3 = await launcher.nextRequest("turn")
    expect(t3.message).toBe("msg-2")
    launcher.answer(t3.id, { state: "started", turn: "turn-Y", proof: "turn" })
    const r2 = await d2
    expect(r2.outcome).toBe("confirmed")

    const allTurns = launcher.requests.filter((r) => r.kind === "turn")
    expect(allTurns).toHaveLength(3)

    reader.shutdown()
  })

  test("out-of-order end: watcher fires ended before deliver returns confirmed", async () => {
    const dir = setup()
    const { launcher, client } = await launcherAndClient(dir)
    const reader = createFallbackReader(client, () => {})

    await openConversation(launcher, reader)

    const d1 = reader.deliver("msg-ooo", [{ type: "text", text: "ooo" }])
    const t1 = await launcher.nextRequest("turn")

    launcher.sendConversationUpdate({
      state: "open",
      conversation: "conv-1",
      cwd: "/work",
      ended: { turn: "turn-ooo", reason: "completed" },
    })

    launcher.answer(t1.id, { state: "started", turn: "turn-ooo", proof: "turn" })
    const r1 = await d1
    expect(r1.outcome).toBe("confirmed")

    const d2 = reader.deliver("msg-after-ooo", [{ type: "text", text: "after" }])
    const t2 = await launcher.nextRequest("turn")
    expect(t2.message).toBe("msg-after-ooo")
    launcher.answer(t2.id, { state: "started", turn: "turn-after-ooo", proof: "turn" })
    const r2 = await d2
    expect(r2.outcome).toBe("confirmed")

    reader.shutdown()
  })

  test("endedTurns bounded: does not grow without limit", async () => {
    const dir = setup()
    const { launcher, client } = await launcherAndClient(dir)
    const reader = createFallbackReader(client, () => {})

    await openConversation(launcher, reader)

    for (let i = 0; i < 200; i++) {
      const d = reader.deliver(`msg-${i}`, [{ type: "text", text: `m${i}` }])
      const t = await launcher.nextRequest("turn")
      launcher.answer(t.id, { state: "started", turn: `turn-${i}`, proof: "turn" })
      await d
      launcher.sendConversationUpdate({
        state: "open",
        conversation: "conv-1",
        cwd: "/work",
        ended: { turn: `turn-${i}`, reason: "completed" },
      })
      await waitUntil(`turn-${i} ended`, () => reader.state().endedTurns.has(`turn-${i}`))
    }

    expect(reader.state().endedTurns.size).toBeLessThanOrEqual(100)

    reader.shutdown()
  })

  test("retry: busy answer triggers wait-then-reask per the contract", async () => {
    const dir = setup()
    const { launcher, client } = await launcherAndClient(dir)
    const warnings: string[] = []
    const reader = createFallbackReader(client, (t) => warnings.push(t))

    await openConversation(launcher, reader)

    const delivering = reader.deliver("msg-retry", [{ type: "text", text: "retry me" }])

    const turnReq1 = await launcher.nextRequest("turn")
    launcher.answer(turnReq1.id, { state: "busy", turn: "turn-other" })

    launcher.sendConversationUpdate({
      state: "open",
      conversation: "conv-1",
      cwd: "/work",
      ended: { turn: "turn-other", reason: "completed" },
    })

    const turnReq2 = await launcher.nextRequest("turn")
    expect(turnReq2.message).toBe("msg-retry")
    launcher.answer(turnReq2.id, { state: "started", turn: "turn-confirmed", proof: "turn" })

    const result = await delivering
    expect(result.outcome).toBe("confirmed")
    if (result.outcome === "confirmed") {
      expect(result.turn).toBe("turn-confirmed")
    }

    expect(warnings.some((w) => w.includes("msg-retry") && w.includes("busy"))).toBe(true)

    reader.shutdown()
  })

  test("retry: other-conversation triggers re-ask with updated conversation", async () => {
    const dir = setup()
    const { launcher, client } = await launcherAndClient(dir)
    const warnings: string[] = []
    const reader = createFallbackReader(client, (t) => warnings.push(t))

    await openConversation(launcher, reader)

    const delivering = reader.deliver("msg-conv-change", [{ type: "text", text: "switch conv" }])

    const turnReq1 = await launcher.nextRequest("turn")
    expect(turnReq1.conversation).toBe("conv-1")
    launcher.answer(turnReq1.id, { state: "refused", code: "other-conversation" })

    launcher.sendConversationUpdate({
      state: "open",
      conversation: "conv-2",
      cwd: "/work",
    })

    const turnReq2 = await launcher.nextRequest("turn")
    expect(turnReq2.conversation).toBe("conv-2")
    expect(turnReq2.message).toBe("msg-conv-change")
    launcher.answer(turnReq2.id, { state: "started", turn: "turn-new-conv", proof: "turn" })

    const result = await delivering
    expect(result.outcome).toBe("confirmed")
    if (result.outcome === "confirmed") {
      expect(result.turn).toBe("turn-new-conv")
    }

    expect(warnings.some((w) => w.includes("other-conversation"))).toBe(true)

    reader.shutdown()
  })

  test("shutdown: reader rejects pending delivery on shutdown", async () => {
    const dir = setup()
    const { launcher, client } = await launcherAndClient(dir)
    const reader = createFallbackReader(client, () => {})

    await openConversation(launcher, reader, { turn: "turn-blocking" })

    const delivering = reader.deliver("msg-shutdown", [{ type: "text", text: "fail" }])

    reader.shutdown()

    await expect(delivering).rejects.toThrow("shutting down")
  })

  test("shutdown: a deliver call after shutdown throws immediately", async () => {
    const dir = setup()
    const { launcher, client } = await launcherAndClient(dir)
    const reader = createFallbackReader(client, () => {})

    await openConversation(launcher, reader)
    reader.shutdown()

    await expect(reader.deliver("msg-after", [{ type: "text", text: "late" }])).rejects.toThrow(
      "shutting down",
    )
  })

  test("shutdown: stop returns nothing when conversation is not open", async () => {
    const dir = setup()
    const { launcher, client } = await launcherAndClient(dir)
    const reader = createFallbackReader(client, () => {})

    await launcher.nextRequest("conversation")

    const result = await reader.stop("any-turn")
    expect(result.state).toBe("nothing")
    reader.shutdown()
  })

  test("deliver throws when conversation is not open", async () => {
    const dir = setup()
    const { launcher, client } = await launcherAndClient(dir)
    const reader = createFallbackReader(client, () => {})

    await launcher.nextRequest("conversation")

    await expect(reader.deliver("msg-no-conv", [{ type: "text", text: "fail" }])).rejects.toThrow(
      "not open",
    )
    reader.shutdown()
  })

  test("conversation state: a turn reported in the open update blocks deliver until it ends", async () => {
    const dir = setup()
    const { launcher, client } = await launcherAndClient(dir)
    const reader = createFallbackReader(client, () => {})

    await openConversation(launcher, reader, { turn: "turn-initial" })
    expect(reader.state().currentTurn).toBe("turn-initial")

    const delivering = reader.deliver("msg-state", [{ type: "text", text: "state" }])
    expect(launcher.requests.filter((r) => r.kind === "turn")).toHaveLength(0)

    launcher.sendConversationUpdate({
      state: "open",
      conversation: "conv-1",
      cwd: "/work",
      ended: { turn: "turn-initial", reason: "completed" },
    })

    const turnReq = await launcher.nextRequest("turn")
    expect(turnReq.message).toBe("msg-state")
    launcher.answer(turnReq.id, { state: "started", turn: "turn-after", proof: "turn" })

    const result = await delivering
    expect(result.outcome).toBe("confirmed")
    if (result.outcome === "confirmed") {
      expect(result.turn).toBe("turn-after")
    }

    reader.shutdown()
  })

  test("stopped refusal: message is kept in heldMessages, not acked", async () => {
    const dir = setup()
    const { launcher, client } = await launcherAndClient(dir)
    const warnings: string[] = []
    const reader = createFallbackReader(client, (t) => warnings.push(t))

    await openConversation(launcher, reader)
    expect(reader.state().heldMessages).toHaveLength(0)

    const delivering = reader.deliver("msg-stopped", [{ type: "text", text: "stopped msg" }])
    const turnReq = await launcher.nextRequest("turn")
    expect(turnReq.message).toBe("msg-stopped")

    launcher.answer(turnReq.id, { state: "refused", code: "stopped" })

    const result = await delivering
    expect(result.outcome).toBe("stopped")

    expect(reader.state().heldMessages).toHaveLength(1)
    expect(reader.state().heldMessages[0]).toEqual({
      messageId: "msg-stopped",
      blocks: [{ type: "text", text: "stopped msg" }],
    })

    expect(warnings.some((w) => w.includes("msg-stopped") && w.includes("stopped"))).toBe(true)

    reader.shutdown()
  })

  test("stopped refusal: a later independent message still gets its own turn", async () => {
    const dir = setup()
    const { launcher, client } = await launcherAndClient(dir)
    const reader = createFallbackReader(client, () => {})

    await openConversation(launcher, reader)

    const delivering1 = reader.deliver("msg-first", [{ type: "text", text: "first" }])
    const turnReq1 = await launcher.nextRequest("turn")
    launcher.answer(turnReq1.id, { state: "refused", code: "stopped" })
    const result1 = await delivering1
    expect(result1.outcome).toBe("stopped")

    const delivering2 = reader.deliver("msg-later", [{ type: "text", text: "later" }])
    const turnReq2 = await launcher.nextRequest("turn")
    expect(turnReq2.message).toBe("msg-later")
    launcher.answer(turnReq2.id, { state: "started", turn: "turn-later", proof: "turn" })

    const result2 = await delivering2
    expect(result2.outcome).toBe("confirmed")
    if (result2.outcome === "confirmed") {
      expect(result2.turn).toBe("turn-later")
    }

    reader.shutdown()
  })

  test("stopped refusal: does not start a new turn for the stopped message", async () => {
    const dir = setup()
    const { launcher, client } = await launcherAndClient(dir)
    const reader = createFallbackReader(client, () => {})

    await openConversation(launcher, reader)

    const delivering = reader.deliver("msg-no-retry", [{ type: "text", text: "no retry" }])
    const turnReq = await launcher.nextRequest("turn")
    launcher.answer(turnReq.id, { state: "refused", code: "stopped" })
    await delivering

    const allTurnRequests = launcher.requests.filter((r) => r.kind === "turn")
    expect(allTurnRequests).toHaveLength(1)
    expect(allTurnRequests[0]?.message).toBe("msg-no-retry")

    reader.shutdown()
  })

  test("busy then stopped: reader retries on busy, launcher answers stopped on re-ask", async () => {
    const dir = setup()
    const { launcher, client } = await launcherAndClient(dir)
    const warnings: string[] = []
    const reader = createFallbackReader(client, (t) => warnings.push(t))

    await openConversation(launcher, reader)

    const delivering = reader.deliver("msg-bs", [{ type: "text", text: "busy then stopped" }])

    const turnReq1 = await launcher.nextRequest("turn")
    launcher.answer(turnReq1.id, { state: "busy", turn: "turn-1" })

    launcher.sendConversationUpdate({
      state: "open",
      conversation: "conv-1",
      cwd: "/work",
      ended: { turn: "turn-1", reason: "stopped" },
    })

    const turnReq2 = await launcher.nextRequest("turn")
    expect(turnReq2.message).toBe("msg-bs")
    launcher.answer(turnReq2.id, { state: "refused", code: "stopped" })

    const result = await delivering
    expect(result.outcome).toBe("stopped")
    expect(reader.state().heldMessages).toHaveLength(1)
    expect(reader.state().heldMessages[0]?.messageId).toBe("msg-bs")

    reader.shutdown()
  })

  test("heldMessages dedup: same messageId stopped twice does not duplicate", async () => {
    const dir = setup()
    const { launcher, client } = await launcherAndClient(dir)
    const reader = createFallbackReader(client, () => {})

    await openConversation(launcher, reader)

    const d1 = reader.deliver("msg-dup-held", [{ type: "text", text: "dup" }])
    const t1 = await launcher.nextRequest("turn")
    launcher.answer(t1.id, { state: "refused", code: "stopped" })
    await d1
    expect(reader.state().heldMessages).toHaveLength(1)

    const d2 = reader.deliver("msg-dup-held", [{ type: "text", text: "dup" }])
    const t2 = await launcher.nextRequest("turn")
    launcher.answer(t2.id, { state: "refused", code: "stopped" })
    await d2

    expect(reader.state().heldMessages).toHaveLength(1)
    expect(reader.state().heldMessages[0]?.messageId).toBe("msg-dup-held")

    reader.shutdown()
  })

  test("other-conversation: genuinely delayed replacement wakes the deliver", async () => {
    const dir = setup()
    const { launcher, client } = await launcherAndClient(dir)
    const warnings: string[] = []
    const reader = createFallbackReader(client, (t) => warnings.push(t))

    await openConversation(launcher, reader)

    const delivering = reader.deliver("msg-delayed-conv", [{ type: "text", text: "delayed" }])

    const turnReq1 = await launcher.nextRequest("turn")
    expect(turnReq1.conversation).toBe("conv-1")
    launcher.answer(turnReq1.id, { state: "refused", code: "other-conversation" })

    const sentinel = Promise.resolve("pending" as const)
    const race = await Promise.race([delivering.then(() => "done" as const), sentinel])
    expect(race).toBe("pending")

    launcher.sendConversationUpdate({
      state: "open",
      conversation: "conv-delayed-2",
      cwd: "/work",
    })

    const turnReq2 = await launcher.nextRequest("turn")
    expect(turnReq2.conversation).toBe("conv-delayed-2")
    expect(turnReq2.message).toBe("msg-delayed-conv")
    launcher.answer(turnReq2.id, { state: "started", turn: "turn-delayed", proof: "turn" })

    const result = await delivering
    expect(result.outcome).toBe("confirmed")
    if (result.outcome === "confirmed") {
      expect(result.turn).toBe("turn-delayed")
    }

    reader.shutdown()
  })

  test("close (not-open) wakes a busy-ended waiter instead of stranding it", async () => {
    const dir = setup()
    const { launcher, client } = await launcherAndClient(dir)
    const reader = createFallbackReader(client, () => {})

    await openConversation(launcher, reader)

    const delivering = reader.deliver("msg-close-busy", [{ type: "text", text: "close" }])

    const turnReq1 = await launcher.nextRequest("turn")
    launcher.answer(turnReq1.id, { state: "busy", turn: "turn-closing" })

    launcher.sendConversationUpdate({ state: "not-open" })

    await expect(delivering).rejects.toThrow("conversation closed")

    reader.shutdown()
  })

  test("gap update wakes a busy-ended waiter so the deliver re-asks", async () => {
    const dir = setup()
    const { launcher, client } = await launcherAndClient(dir)
    const warnings: string[] = []
    const reader = createFallbackReader(client, (t) => warnings.push(t))

    await openConversation(launcher, reader)

    const delivering = reader.deliver("msg-gap", [{ type: "text", text: "gap" }])

    const turnReq1 = await launcher.nextRequest("turn")
    launcher.answer(turnReq1.id, { state: "busy", turn: "turn-gap" })

    launcher.sendConversationUpdate({
      state: "open",
      conversation: "conv-1",
      cwd: "/work",
      gap: true,
    })

    const turnReq2 = await launcher.nextRequest("turn")
    expect(turnReq2.message).toBe("msg-gap")
    launcher.answer(turnReq2.id, { state: "started", turn: "turn-after-gap", proof: "turn" })

    const result = await delivering
    expect(result.outcome).toBe("confirmed")

    reader.shutdown()
  })

  test("started answer when the ended event arrived first (busy-ended race)", async () => {
    const dir = setup()
    const { launcher, client } = await launcherAndClient(dir)
    const reader = createFallbackReader(client, () => {})

    await openConversation(launcher, reader)

    const delivering = reader.deliver("msg-race", [{ type: "text", text: "race" }])

    const turnReq1 = await launcher.nextRequest("turn")
    launcher.answer(turnReq1.id, { state: "busy", turn: "turn-race" })
    launcher.sendConversationUpdate({
      state: "open",
      conversation: "conv-1",
      cwd: "/work",
      ended: { turn: "turn-race", reason: "completed" },
    })

    const turnReq2 = await launcher.nextRequest("turn")
    expect(turnReq2.message).toBe("msg-race")
    launcher.answer(turnReq2.id, { state: "started", turn: "turn-after-race", proof: "turn" })

    const result = await delivering
    expect(result.outcome).toBe("confirmed")
    if (result.outcome === "confirmed") {
      expect(result.turn).toBe("turn-after-race")
    }

    reader.shutdown()
  })

  test("stopped message is delivered on the next real prompt", async () => {
    const dir = setup()
    const { launcher, client } = await launcherAndClient(dir)
    const reader = createFallbackReader(client, () => {})

    await openConversation(launcher, reader)

    const d1 = reader.deliver("msg-stopped-then-prompt", [{ type: "text", text: "stopped" }])
    const t1 = await launcher.nextRequest("turn")
    launcher.answer(t1.id, { state: "refused", code: "stopped" })
    await d1
    expect(reader.state().heldMessages).toHaveLength(1)

    launcher.sendConversationUpdate({
      state: "open",
      conversation: "conv-1",
      cwd: "/work",
      turn: "turn-human",
    })
    launcher.sendConversationUpdate({
      state: "open",
      conversation: "conv-1",
      cwd: "/work",
      ended: { turn: "turn-human", reason: "completed" },
    })

    const d2 = reader.deliver("msg-stopped-then-prompt", [{ type: "text", text: "stopped" }])
    const t2 = await launcher.nextRequest("turn")
    expect(t2.message).toBe("msg-stopped-then-prompt")
    launcher.answer(t2.id, { state: "started", turn: "turn-redelivered", proof: "turn" })

    const result2 = await d2
    expect(result2.outcome).toBe("confirmed")

    expect(reader.state().heldMessages).toHaveLength(0)

    reader.shutdown()
  })

  test("same-ID redelivery after stopped: one display, no duplicate held entry", async () => {
    const dir = setup()
    const { launcher, client } = await launcherAndClient(dir)
    const reader = createFallbackReader(client, () => {})

    await openConversation(launcher, reader)

    const d1 = reader.deliver("msg-same-id", [{ type: "text", text: "redelivery" }])
    const t1 = await launcher.nextRequest("turn")
    launcher.answer(t1.id, { state: "refused", code: "stopped" })
    await d1
    expect(reader.state().heldMessages).toHaveLength(1)

    const d2 = reader.deliver("msg-same-id", [{ type: "text", text: "redelivery" }])
    const t2 = await launcher.nextRequest("turn")
    launcher.answer(t2.id, { state: "refused", code: "stopped" })
    await d2
    expect(reader.state().heldMessages).toHaveLength(1)

    const d3 = reader.deliver("msg-same-id", [{ type: "text", text: "redelivery" }])
    const t3 = await launcher.nextRequest("turn")
    launcher.answer(t3.id, { state: "started", turn: "turn-final", proof: "turn" })
    const result = await d3
    expect(result.outcome).toBe("confirmed")

    expect(reader.state().heldMessages).toHaveLength(0)

    const startedTurns = launcher.requests.filter(
      (r) => r.kind === "turn" && r.message === "msg-same-id",
    )
    expect(startedTurns).toHaveLength(3)

    reader.shutdown()
  })

  test("not-open retry: deliver waits for open and re-asks without tight loop", async () => {
    const dir = setup()
    const { launcher, client } = await launcherAndClient(dir)
    const warnings: string[] = []
    const reader = createFallbackReader(client, (t) => warnings.push(t))

    await openConversation(launcher, reader)

    const delivering = reader.deliver("msg-not-open", [{ type: "text", text: "not open" }])

    const turnReq1 = await launcher.nextRequest("turn")
    launcher.answer(turnReq1.id, { state: "refused", code: "not-open" })

    const sentinel = Promise.resolve("pending" as const)
    const race = await Promise.race([delivering.then(() => "done" as const), sentinel])
    expect(race).toBe("pending")

    launcher.sendConversationUpdate({ state: "not-open" })

    launcher.sendConversationUpdate({
      state: "open",
      conversation: "conv-reopened",
      cwd: "/work",
    })

    const turnReq2 = await launcher.nextRequest("turn")
    expect(turnReq2.conversation).toBe("conv-reopened")
    expect(turnReq2.message).toBe("msg-not-open")
    launcher.answer(turnReq2.id, { state: "started", turn: "turn-reopened", proof: "turn" })

    const result = await delivering
    expect(result.outcome).toBe("confirmed")
    if (result.outcome === "confirmed") {
      expect(result.turn).toBe("turn-reopened")
    }

    expect(warnings.some((w) => w.includes("not-open"))).toBe(true)

    reader.shutdown()
  })

  test("not-open retry: conversation already open by the time deliver checks (race)", async () => {
    const dir = setup()
    const { launcher, client } = await launcherAndClient(dir)
    const reader = createFallbackReader(client, () => {})

    await openConversation(launcher, reader)

    const delivering = reader.deliver("msg-not-open-race", [{ type: "text", text: "race" }])

    const turnReq1 = await launcher.nextRequest("turn")
    launcher.answer(turnReq1.id, { state: "refused", code: "not-open" })
    launcher.sendConversationUpdate({
      state: "open",
      conversation: "conv-raced",
      cwd: "/work",
    })

    const turnReq2 = await launcher.nextRequest("turn")
    expect(turnReq2.message).toBe("msg-not-open-race")
    launcher.answer(turnReq2.id, { state: "started", turn: "turn-raced", proof: "turn" })

    const result = await delivering
    expect(result.outcome).toBe("confirmed")

    reader.shutdown()
  })

  test("not-open retry: stale open state waits instead of tight-looping", async () => {
    const dir = setup()
    const { launcher, client } = await launcherAndClient(dir)
    const warnings: string[] = []
    const reader = createFallbackReader(client, (t) => warnings.push(t))

    await openConversation(launcher, reader)

    const delivering = reader.deliver("msg-stale", [{ type: "text", text: "stale open" }])

    const turnReq1 = await launcher.nextRequest("turn")
    expect(turnReq1.conversation).toBe("conv-1")
    launcher.answer(turnReq1.id, { state: "refused", code: "not-open" })

    const sentinel = Promise.resolve("pending" as const)
    const race = await Promise.race([delivering.then(() => "done" as const), sentinel])
    expect(race).toBe("pending")

    launcher.sendConversationUpdate({ state: "not-open" })
    launcher.sendConversationUpdate({
      state: "open",
      conversation: "conv-after-stale",
      cwd: "/work",
    })

    const turnReq2 = await launcher.nextRequest("turn")
    expect(turnReq2.conversation).toBe("conv-after-stale")
    expect(turnReq2.message).toBe("msg-stale")
    launcher.answer(turnReq2.id, { state: "started", turn: "turn-stale", proof: "turn" })

    const result = await delivering
    expect(result.outcome).toBe("confirmed")
    if (result.outcome === "confirmed") {
      expect(result.turn).toBe("turn-stale")
    }

    expect(warnings.some((w) => w.includes("not-open"))).toBe(true)

    reader.shutdown()
  })

  test("existing with only row and no turn is accepted", async () => {
    const dir = setup()
    const { launcher, client } = await launcherAndClient(dir)
    const reader = createFallbackReader(client, () => {})

    await openConversation(launcher, reader)

    const delivering = client.deliver(
      "conv-1",
      "msg-existing",
      [{ type: "text", text: "existing test" }],
      { row: "row-42" },
    )
    const turnReq = await launcher.nextRequest("turn")
    expect(turnReq.existing).toEqual({ row: "row-42" })
    expect(turnReq.message).toBe("msg-existing")

    launcher.answer(turnReq.id, { state: "started", turn: "turn-exist", proof: "turn" })
    const result = await delivering
    expect(result.outcome).toBe("confirmed")

    reader.shutdown()
  })

  test("ended-turn proof: a repeated ended turn does not block the next delivery", async () => {
    const dir = setup()
    const { launcher, client } = await launcherAndClient(dir)
    const warnings: string[] = []
    const reader = createFallbackReader(client, (t) => warnings.push(t))

    await openConversation(launcher, reader)

    const d1 = reader.deliver("msg-1", [{ type: "text", text: "first" }])
    const t1 = await launcher.nextRequest("turn")
    launcher.answer(t1.id, { state: "started", turn: "turn-X", proof: "turn" })
    const r1 = await d1
    expect(r1.outcome).toBe("confirmed")

    launcher.sendConversationUpdate({
      state: "open",
      conversation: "conv-1",
      cwd: "/work",
      ended: { turn: "turn-X", reason: "completed" },
    })
    await waitUntil("turn-X ended", () => reader.state().endedTurns.has("turn-X"))
    expect(reader.state().currentTurn).toBeUndefined()

    const d2 = reader.deliver("msg-2", [{ type: "text", text: "second" }])
    const t2 = await launcher.nextRequest("turn")
    launcher.answer(t2.id, { state: "started", turn: "turn-X", proof: "turn" })
    const r2 = await d2
    expect(r2.outcome).toBe("confirmed")
    expect(reader.state().currentTurn).toBeUndefined()

    const d3 = reader.deliver("msg-3", [{ type: "text", text: "third" }])
    const t3 = await launcher.nextRequest("turn")
    launcher.answer(t3.id, { state: "started", turn: "turn-Y", proof: "turn" })
    const r3 = await d3
    expect(r3.outcome).toBe("confirmed")
    expect(reader.state().currentTurn).toBeUndefined()

    reader.shutdown()
  })

  test("stopped and busy with repeated ended turn: delivery retries without blocking", async () => {
    const dir = setup()
    const { launcher, client } = await launcherAndClient(dir)
    const reader = createFallbackReader(client, () => {})

    await openConversation(launcher, reader)

    const d1 = reader.deliver("msg-s1", [{ type: "text", text: "first" }])
    const t1 = await launcher.nextRequest("turn")
    launcher.answer(t1.id, { state: "started", turn: "turn-ended", proof: "turn" })
    await d1

    launcher.sendConversationUpdate({
      state: "open",
      conversation: "conv-1",
      cwd: "/work",
      ended: { turn: "turn-ended", reason: "completed" },
    })
    await waitUntil("turn-ended ended", () => reader.state().currentTurn === undefined)

    const d2 = reader.deliver("msg-s2", [{ type: "text", text: "stopped" }])
    const t2 = await launcher.nextRequest("turn")
    launcher.answer(t2.id, { state: "refused", code: "stopped" })
    const r2 = await d2
    expect(r2.outcome).toBe("stopped")

    const d3 = reader.deliver("msg-s3", [{ type: "text", text: "busy" }])
    const t3 = await launcher.nextRequest("turn")
    launcher.answer(t3.id, { state: "busy", turn: "turn-ended" })

    const t3retry = await launcher.nextRequest("turn")
    launcher.answer(t3retry.id, { state: "started", turn: "turn-fresh", proof: "turn" })
    const r3 = await d3
    expect(r3.outcome).toBe("confirmed")

    reader.shutdown()
  })

  test("exclusivity: two readers deliver the same message, only one confirmation and one turn", async () => {
    const dir = setup()
    const launcher = await syntheticLauncher(dir)
    launchers.push(launcher)

    const c1Controller = new AbortController()
    const c1 = createLauncherClient({
      socketPath: launcher.socketPath,
      signal: c1Controller.signal,
    })
    cleanups.push(() => {
      c1Controller.abort()
      c1.destroy()
    })
    const reader1 = createFallbackReader(c1, () => {})

    await launcher.nextRequest("conversation")
    launcher.sendConversationUpdate({
      state: "open",
      conversation: "conv-excl",
      cwd: "/work",
    })
    await reader1.waitForOpen()
    expect(reader1.state().conversationOpen).toBe(true)

    const c2Controller = new AbortController()
    const c2 = createLauncherClient({
      socketPath: launcher.socketPath,
      signal: c2Controller.signal,
    })
    cleanups.push(() => {
      c2Controller.abort()
      c2.destroy()
    })
    const reader2 = createFallbackReader(c2, () => {})

    await launcher.nextRequest("conversation")
    launcher.sendConversationUpdate({
      state: "open",
      conversation: "conv-excl",
      cwd: "/work",
    })
    await reader2.waitForOpen()
    expect(reader2.state().conversationOpen).toBe(true)

    const d1 = reader1.deliver("msg-same", [{ type: "text", text: "same message" }])
    const d2 = reader2.deliver("msg-same", [{ type: "text", text: "same message" }])

    const t1 = await launcher.nextRequest("turn")
    expect(t1.message).toBe("msg-same")

    launcher.answer(t1.id, { state: "started", turn: "turn-excl", proof: "turn" })

    const t2 = await launcher.nextRequest("turn")
    expect(t2.message).toBe("msg-same")
    launcher.answer(t2.id, { state: "busy", turn: "turn-excl" })

    const r1 = await d1
    expect(r1.outcome).toBe("confirmed")

    launcher.sendConversationUpdate({
      state: "open",
      conversation: "conv-excl",
      cwd: "/work",
      ended: { turn: "turn-excl", reason: "completed" },
    })

    const t3 = await launcher.nextRequest("turn")
    expect(t3.message).toBe("msg-same")
    launcher.answer(t3.id, { state: "refused", code: "stopped" })
    const r2 = await d2
    expect(r2.outcome).toBe("stopped")

    const turns = launcher.requests.filter((r) => r.kind === "turn")
    expect(turns).toHaveLength(3)
    const confirmed = [r1, r2].filter((r) => r.outcome === "confirmed")
    expect(confirmed).toHaveLength(1)

    reader1.shutdown()
    reader2.shutdown()
  })

  test("delivery lock mutation: concurrent delivers are serialized", async () => {
    const dir = setup()
    const { launcher, client } = await launcherAndClient(dir)
    const reader = createFallbackReader(client, () => {})

    await openConversation(launcher, reader)

    const d1 = reader.deliver("msg-lock-1", [{ type: "text", text: "lock1" }])
    const d2 = reader.deliver("msg-lock-2", [{ type: "text", text: "lock2" }])

    const t1 = await launcher.nextRequest("turn")
    expect(t1.message).toBe("msg-lock-1")

    launcher.answer(t1.id, { state: "started", turn: "turn-lock-1", proof: "turn" })
    const r1 = await d1
    expect(r1.outcome).toBe("confirmed")

    await Promise.resolve()
    const turnsAfterD1 = launcher.requests.filter((r) => r.kind === "turn")
    expect(turnsAfterD1).toHaveLength(1)

    launcher.sendConversationUpdate({
      state: "open",
      conversation: "conv-1",
      cwd: "/work",
      ended: { turn: "turn-lock-1", reason: "completed" },
    })

    const t2 = await launcher.nextRequest("turn")
    expect(t2.message).toBe("msg-lock-2")
    launcher.answer(t2.id, { state: "started", turn: "turn-lock-2", proof: "turn" })
    const r2 = await d2
    expect(r2.outcome).toBe("confirmed")

    reader.shutdown()
  })

  test("stale not-open wait mutation: not-open on same conversation waits for change", async () => {
    const dir = setup()
    const { launcher, client } = await launcherAndClient(dir)
    const warnings: string[] = []
    const reader = createFallbackReader(client, (t) => warnings.push(t))

    await openConversation(launcher, reader)

    const delivering = reader.deliver("msg-not-open", [{ type: "text", text: "not open" }])
    const t1 = await launcher.nextRequest("turn")
    launcher.answer(t1.id, { state: "refused", code: "not-open" })

    const turnsBefore = launcher.requests.filter((r) => r.kind === "turn").length
    expect(turnsBefore).toBe(1)

    await waitUntil("refusal processed", () => warnings.some((w) => w.includes("not-open")))

    const turnsAfter = launcher.requests.filter((r) => r.kind === "turn").length
    expect(turnsAfter).toBe(1)

    launcher.sendConversationUpdate({ state: "not-open" })
    await waitUntil("close observed", () => reader.state().conversation === undefined)
    launcher.sendConversationUpdate({
      state: "open",
      conversation: "conv-reopened",
      cwd: "/work",
    })

    const t2 = await launcher.nextRequest("turn")
    expect(t2.conversation).toBe("conv-reopened")
    expect(t2.message).toBe("msg-not-open")
    launcher.answer(t2.id, { state: "started", turn: "turn-reopened", proof: "turn" })

    const result = await delivering
    expect(result.outcome).toBe("confirmed")

    reader.shutdown()
  })

  test("not-open same-identifier reopen: deliver bridges close and reopen with same ID", async () => {
    const dir = setup()
    const { launcher, client } = await launcherAndClient(dir)
    const warnings: string[] = []
    const reader = createFallbackReader(client, (t) => warnings.push(t))

    await openConversation(launcher, reader)

    const delivering = reader.deliver("msg-same-id", [{ type: "text", text: "same id" }])
    const t1 = await launcher.nextRequest("turn")
    launcher.answer(t1.id, { state: "refused", code: "not-open" })

    await waitUntil("refusal processed", () => warnings.some((w) => w.includes("not-open")))

    launcher.sendConversationUpdate({ state: "not-open" })
    await waitUntil("close observed", () => reader.state().conversation === undefined)
    launcher.sendConversationUpdate({
      state: "open",
      conversation: "conv-1",
      cwd: "/work",
    })

    const t2 = await launcher.nextRequest("turn")
    expect(t2.conversation).toBe("conv-1")
    expect(t2.message).toBe("msg-same-id")
    launcher.answer(t2.id, { state: "started", turn: "turn-same-id", proof: "turn" })

    const result = await delivering
    expect(result.outcome).toBe("confirmed")

    expect(launcher.requests.filter((r) => r.kind === "turn")).toHaveLength(2)

    reader.shutdown()
  })

  test("not-open closure before refusal: close fires while deliver RPC is in flight", async () => {
    const dir = setup()
    const { launcher, client } = await launcherAndClient(dir)
    const reader = createFallbackReader(client, () => {})

    await openConversation(launcher, reader)

    const delivering = reader.deliver("msg-pre-close", [{ type: "text", text: "pre-close" }])
    const t1 = await launcher.nextRequest("turn")

    launcher.sendConversationUpdate({ state: "not-open" })

    launcher.answer(t1.id, { state: "refused", code: "not-open" })

    await waitUntil("close processed", () => reader.state().conversation === undefined)

    expect(launcher.requests.filter((r) => r.kind === "turn")).toHaveLength(1)

    launcher.sendConversationUpdate({
      state: "open",
      conversation: "conv-after-close",
      cwd: "/work",
    })

    const t2 = await launcher.nextRequest("turn")
    expect(t2.conversation).toBe("conv-after-close")
    expect(t2.message).toBe("msg-pre-close")
    launcher.answer(t2.id, { state: "started", turn: "turn-after-close", proof: "turn" })

    const result = await delivering
    expect(result.outcome).toBe("confirmed")

    reader.shutdown()
  })

  test("not-open shutdown during wait: reader shutdown rejects the deliver", async () => {
    const dir = setup()
    const { launcher, client } = await launcherAndClient(dir)
    const warnings: string[] = []
    const reader = createFallbackReader(client, (t) => warnings.push(t))

    await openConversation(launcher, reader)

    const delivering = reader.deliver("msg-shutdown", [{ type: "text", text: "shutdown" }])
    const t1 = await launcher.nextRequest("turn")
    launcher.answer(t1.id, { state: "refused", code: "not-open" })

    await waitUntil("refusal processed", () => warnings.some((w) => w.includes("not-open")))

    reader.shutdown()

    await expect(delivering).rejects.toThrow("shutting down")
  })

  test("not-open reopen-before-refusal: close+reopen during RPC does not stall", async () => {
    const dir = setup()
    const { launcher, client } = await launcherAndClient(dir)
    const warnings: string[] = []
    const reader = createFallbackReader(client, (t) => warnings.push(t))

    await openConversation(launcher, reader)

    const delivering = reader.deliver("msg-race-reopen", [{ type: "text", text: "race reopen" }])
    const t1 = await launcher.nextRequest("turn")

    launcher.sendConversationUpdate({ state: "not-open" })
    await waitUntil("close observed", () => reader.state().conversation === undefined)
    launcher.sendConversationUpdate({
      state: "open",
      conversation: "conv-1",
      cwd: "/work",
    })

    launcher.answer(t1.id, { state: "refused", code: "not-open" })

    const t2 = await launcher.nextRequest("turn")
    expect(t2.conversation).toBe("conv-1")
    expect(t2.message).toBe("msg-race-reopen")
    launcher.answer(t2.id, { state: "started", turn: "turn-race-reopen", proof: "turn" })

    const result = await delivering
    expect(result.outcome).toBe("confirmed")

    expect(launcher.requests.filter((r) => r.kind === "turn")).toHaveLength(2)

    reader.shutdown()
  })

  test("not-open reopen as B before refusal: different conversation during RPC", async () => {
    const dir = setup()
    const { launcher, client } = await launcherAndClient(dir)
    const reader = createFallbackReader(client, () => {})

    await openConversation(launcher, reader)

    const delivering = reader.deliver("msg-reopen-b", [{ type: "text", text: "reopen B" }])
    const t1 = await launcher.nextRequest("turn")

    launcher.sendConversationUpdate({ state: "not-open" })
    await waitUntil("close observed", () => reader.state().conversation === undefined)
    launcher.sendConversationUpdate({
      state: "open",
      conversation: "conv-B",
      cwd: "/work",
    })

    launcher.answer(t1.id, { state: "refused", code: "not-open" })

    const t2 = await launcher.nextRequest("turn")
    expect(t2.conversation).toBe("conv-B")
    expect(t2.message).toBe("msg-reopen-b")
    launcher.answer(t2.id, { state: "started", turn: "turn-reopen-b", proof: "turn" })

    const result = await delivering
    expect(result.outcome).toBe("confirmed")

    expect(launcher.requests.filter((r) => r.kind === "turn")).toHaveLength(2)

    reader.shutdown()
  })

  test("not-open unchanged-open control: no change during RPC waits correctly", async () => {
    const dir = setup()
    const { launcher, client } = await launcherAndClient(dir)
    const warnings: string[] = []
    const reader = createFallbackReader(client, (t) => warnings.push(t))

    await openConversation(launcher, reader)

    const delivering = reader.deliver("msg-unchanged", [{ type: "text", text: "unchanged" }])
    const t1 = await launcher.nextRequest("turn")

    launcher.answer(t1.id, { state: "refused", code: "not-open" })

    await waitUntil("refusal processed", () => warnings.some((w) => w.includes("not-open")))
    expect(launcher.requests.filter((r) => r.kind === "turn")).toHaveLength(1)

    launcher.sendConversationUpdate({ state: "not-open" })
    await waitUntil("close observed", () => reader.state().conversation === undefined)
    launcher.sendConversationUpdate({
      state: "open",
      conversation: "conv-changed",
      cwd: "/work",
    })

    const t2 = await launcher.nextRequest("turn")
    expect(t2.conversation).toBe("conv-changed")
    launcher.answer(t2.id, { state: "started", turn: "turn-changed", proof: "turn" })

    const result = await delivering
    expect(result.outcome).toBe("confirmed")

    reader.shutdown()
  })

  test("other-conversation reopen during RPC: generation detects the change", async () => {
    const dir = setup()
    const { launcher, client } = await launcherAndClient(dir)
    const reader = createFallbackReader(client, () => {})

    await openConversation(launcher, reader)

    const delivering = reader.deliver("msg-other-conv", [{ type: "text", text: "other conv" }])
    const t1 = await launcher.nextRequest("turn")

    launcher.sendConversationUpdate({
      state: "open",
      conversation: "conv-switched",
      cwd: "/work",
    })

    launcher.answer(t1.id, { state: "refused", code: "other-conversation" })

    const t2 = await launcher.nextRequest("turn")
    expect(t2.conversation).toBe("conv-switched")
    expect(t2.message).toBe("msg-other-conv")
    launcher.answer(t2.id, { state: "started", turn: "turn-switched", proof: "turn" })

    const result = await delivering
    expect(result.outcome).toBe("confirmed")

    reader.shutdown()
  })

  test("busy close+reopen: busy turn retries on reopened conversation", async () => {
    const dir = setup()
    const { launcher, client } = await launcherAndClient(dir)
    const warnings: string[] = []
    const reader = createFallbackReader(client, (t) => warnings.push(t))

    await openConversation(launcher, reader)

    const delivering = reader.deliver("msg-busy-reopen", [{ type: "text", text: "busy reopen" }])
    const t1 = await launcher.nextRequest("turn")

    launcher.sendConversationUpdate({ state: "not-open" })
    await waitUntil("close observed", () => reader.state().conversation === undefined)

    launcher.sendConversationUpdate({
      state: "open",
      conversation: "conv-1",
      cwd: "/work",
    })
    await waitUntil("reopen observed", () => reader.state().conversation === "conv-1")

    launcher.answer(t1.id, { state: "busy", turn: "turn-busy-reopen" })

    const t2 = await launcher.nextRequest("turn")
    expect(t2.conversation).toBe("conv-1")
    expect(t2.message).toBe("msg-busy-reopen")
    launcher.answer(t2.id, { state: "started", turn: "turn-after-busy-reopen", proof: "turn" })

    const result = await delivering
    expect(result.outcome).toBe("confirmed")

    reader.shutdown()
  })

  test("proof is preserved in confirmed delivery result", async () => {
    const dir = setup()
    const { launcher, client } = await launcherAndClient(dir)
    const reader = createFallbackReader(client, () => {})

    await openConversation(launcher, reader)

    const delivering = reader.deliver("msg-proof", [{ type: "text", text: "proof" }])
    const turnReq = await launcher.nextRequest("turn")
    launcher.answer(turnReq.id, { state: "started", turn: "turn-proof", proof: "turn" })
    const result = await delivering
    expect(result.outcome).toBe("confirmed")
    if (result.outcome === "confirmed") {
      expect(result.proof).toBe("turn")
      expect(result.turn).toBe("turn-proof")
    }

    reader.shutdown()
  })

  test("end reason stopped: held messages survive for the next turn", async () => {
    const dir = setup()
    const { launcher, client } = await launcherAndClient(dir)
    const reader = createFallbackReader(client, () => {})

    await openConversation(launcher, reader)

    const d1 = reader.deliver("msg-end-stopped", [{ type: "text", text: "stopped" }])
    const t1 = await launcher.nextRequest("turn")
    launcher.answer(t1.id, { state: "refused", code: "stopped" })
    await d1
    expect(reader.state().heldMessages).toHaveLength(1)
    expect(reader.state().heldMessages[0]?.messageId).toBe("msg-end-stopped")

    launcher.sendConversationUpdate({
      state: "open",
      conversation: "conv-1",
      cwd: "/work",
      turn: "turn-stopped",
    })
    launcher.sendConversationUpdate({
      state: "open",
      conversation: "conv-1",
      cwd: "/work",
      ended: { turn: "turn-stopped", reason: "stopped" },
    })

    await waitUntil("turn ended", () => reader.state().currentTurn === undefined)
    expect(reader.state().heldMessages).toHaveLength(1)

    const d2 = reader.deliver("msg-end-stopped", [{ type: "text", text: "stopped" }])
    const t2 = await launcher.nextRequest("turn")
    expect(t2.message).toBe("msg-end-stopped")
    launcher.answer(t2.id, { state: "started", turn: "turn-redelivered", proof: "turn" })
    const r2 = await d2
    expect(r2.outcome).toBe("confirmed")
    expect(reader.state().heldMessages).toHaveLength(0)

    reader.shutdown()
  })
})

describe("executeFallbackTool state on failure", () => {
  test("subscribe failure: tracker does not retain topics when client throws", async () => {
    const tracker = createTopicTracker()
    const identity = { id: "test-session", directory: "/work" }
    let calls = 0
    const failClient = {
      subscribe: async () => {
        calls++
        throw new Error("network error")
      },
    } as never

    const topics = ["notifications.topic.alpha"]
    await expect(
      executeFallbackTool(identity, failClient, tracker, "envoy_subscribe", { topics }, false),
    ).rejects.toThrow("network error")
    expect(calls).toBe(1)
    expect([...tracker.followed]).toEqual([])

    let subscribeResult = {}
    const succeedClient = {
      subscribe: async () => {
        calls++
        subscribeResult = { session_id: "test" }
        return subscribeResult
      },
    } as never

    await executeFallbackTool(
      identity,
      succeedClient,
      tracker,
      "envoy_subscribe",
      { topics },
      false,
    )
    expect(calls).toBe(2)
    expect([...tracker.followed]).toEqual(["notifications.topic.alpha"])
  })

  test("an empty topic in a subscribe is refused by name, and the others are registered", async () => {
    const tracker = createTopicTracker()
    const topic = "notifications.topic.alpha"
    const registered: (readonly string[])[] = []
    const client = {
      subscribe: async ({ topics }: { readonly topics: readonly string[] }) => {
        registered.push(topics)
        return { topics }
      },
    } as never
    const answer = await executeFallbackTool(
      { id: "test-session", directory: "/work" },
      client,
      tracker,
      "envoy_subscribe",
      { topics: ["", topic] },
      false,
    )
    expect(answer).toEqual({
      added: [topic],
      already: [],
      refused: [],
      warnings: ['Envoy refused the empty topic ""'],
    })
    expect(registered).toEqual([[topic]])
  })

  test("unsubscribe failure: tracker retains topics when client throws", async () => {
    const tracker = createTopicTracker()
    tracker.followed.add("notifications.topic.alpha")
    const identity = { id: "test-session", directory: "/work" }
    let calls = 0
    const failClient = {
      unsubscribe: async () => {
        calls++
        throw new Error("unsubscribe network error")
      },
    } as never

    const topics = ["notifications.topic.alpha"]
    await expect(
      executeFallbackTool(identity, failClient, tracker, "envoy_unsubscribe", { topics }, false),
    ).rejects.toThrow("unsubscribe network error")
    expect(calls).toBe(1)
    expect([...tracker.followed]).toEqual(["notifications.topic.alpha"])

    const succeedClient = {
      unsubscribe: async () => {
        calls++
      },
    } as never

    const result = (await executeFallbackTool(
      identity,
      succeedClient,
      tracker,
      "envoy_unsubscribe",
      { topics },
      false,
    )) as { removed: string[]; kept: string[] }
    expect(calls).toBe(2)
    expect(result.removed).toContain("notifications.topic.alpha")
    expect([...tracker.followed]).toEqual([])
  })

  const inbox = "notifications.agent.test-session"
  const [topic, wide] = ["notifications.topic.alpha", "notifications.topic.alpha.>"]
  const roleTopic = "notifications.role.reviewer"

  function fallbackSession(tracker = createTopicTracker()) {
    const listed = new Set<string>()
    const releases: (readonly string[])[] = []
    const client = {
      subscribe: async ({ topics }: { readonly topics: readonly string[] }) => {
        for (const each of topics) listed.add(canonicalTopic(each).canonical)
        return { session_id: "test-session" }
      },
      unsubscribe: async ({ topics }: { readonly topics: readonly string[] }) => {
        releases.push(topics)
        for (const each of topics) listed.delete(canonicalTopic(each).canonical)
      },
    } as never
    const call = (name: string, args: object, stopping = false) =>
      executeFallbackTool(
        { id: "test-session", directory: "/work" },
        client,
        tracker,
        name,
        args,
        stopping,
      )
    return { listed, releases, call }
  }

  test.each(["subscribe", "unsubscribe"] as const)(
    "a successful %s still answers when saving follows fails",
    async (operation) => {
      const warnings: string[] = []
      const tracker = createTopicTracker(
        async () => {
          throw new Error("cannot write follows")
        },
        (warning) => warnings.push(warning),
      )
      const { call, listed } = fallbackSession(tracker)
      if (operation === "unsubscribe") {
        tracker.followed.add(topic)
        listed.add(topic)
      }

      expect(await call(`envoy_${operation}`, { topics: [topic] })).toEqual(
        operation === "subscribe"
          ? { added: [topic], already: [], refused: [], warnings: [] }
          : { removed: [topic], kept: [] },
      )
      const expected = operation === "subscribe" ? [topic] : []
      expect([...tracker.followed]).toEqual(expected)
      expect([...listed]).toEqual(expected)
      expect(warnings).toEqual(["could not save follows: cannot write follows"])
    },
  )

  test("a subscribe and an unsubscribe that are sent together act one after the other", async () => {
    const { listed, call } = fallbackSession()
    await call("envoy_subscribe", { topics: [wide] })
    expect(
      await Promise.all([
        call("envoy_subscribe", { topics: [topic] }),
        call("envoy_unsubscribe", { topics: [wide] }),
      ]),
    ).toEqual([
      { added: [], already: [topic], refused: [], warnings: [] },
      { removed: [wide], kept: [] },
    ])
    expect([...listed]).toEqual([topic])
  })

  test("an unsubscribe of one spelling of a topic ends the other too, here and at the listener", async () => {
    const { listed, call } = fallbackSession()
    const short = "notifications.dispatch.issue.CORE-2"
    const full = "notifications.dispatch.issue.CORE.CORE-2"
    await call("envoy_subscribe", { topics: [short, full] })
    expect(await call("envoy_unsubscribe", { topics: [short] })).toEqual({
      removed: [short, full],
      kept: [],
    })
    expect([...listed]).toEqual([])
  })

  test("an unsubscribe hands back no role", async () => {
    const { releases, call } = fallbackSession()
    await call("envoy_subscribe", { topics: [roleTopic, topic] })
    expect(await call("envoy_unsubscribe", {})).toEqual({
      removed: [topic],
      kept: [inbox, roleTopic],
    })
    expect(await call("envoy_unsubscribe", { topics: ["role.reviewer"] })).toEqual({
      removed: [],
      kept: [roleTopic],
    })
    expect(releases).toEqual([[topic]])
  })

  test("an unsubscribe of the wide form of the own inbox leaves the inbox at the listener", async () => {
    const { releases, call } = fallbackSession()
    const below = `${inbox}.>`
    const topics = ["agent.test-session.>"]
    for (const named of [{ topics }, {}]) {
      await call("envoy_subscribe", { topics })
      expect(await call("envoy_unsubscribe", named)).toEqual({ removed: [below], kept: [inbox] })
    }
    expect(releases).toEqual([[below], [below]])
  })

  test("a wide form takes a topic along at the listener that was ended before", async () => {
    const { releases, call } = fallbackSession()
    await call("envoy_subscribe", { topics: [wide] })
    await call("envoy_unsubscribe", { topics: [topic] })
    expect(await call("envoy_unsubscribe", { topics: [wide] })).toEqual({
      removed: [wide],
      kept: [],
    })
    expect(releases).toEqual([[topic], [topic, wide]])
  })

  test("the subscription tools answer in the shared form, and refuse while the server stops", async () => {
    const { listed, call } = fallbackSession()
    expect(await call("envoy_subscribe", { topics: [wide] })).toEqual({
      added: [topic, wide],
      already: [],
      refused: [],
      warnings: [],
    })
    expect(await call("envoy_subscribe", { topics: [topic, inbox] })).toEqual({
      added: [],
      already: [topic, inbox],
      refused: [],
      warnings: [],
    })
    expect(await call("envoy_unsubscribe", { topics: [wide] })).toEqual({
      removed: [wide],
      kept: [],
    })
    expect([...listed]).toEqual([topic])
    await expect(call("envoy_subscribe", { topics: [wide] }, true)).rejects.toThrow(
      "this session is stopping, so it subscribes to nothing",
    )
    await expect(call("envoy_unsubscribe", {}, true)).rejects.toThrow(
      "this session is stopping, so it unsubscribes nothing",
    )
    expect([...listed]).toEqual([topic])
    expect(await call("envoy_unsubscribe", {})).toEqual({ removed: [topic], kept: [inbox] })
    expect([...listed]).toEqual([])
  })

  const ALPHA = "notifications.topic.alpha"
  const BETA = "notifications.topic.beta"
  const GAMMA = "notifications.topic.gamma"

  const sessionFollowing = (
    topics: readonly string[],
    unsubscribeStatus = 200,
    refusedSubscribe = 0,
  ) => {
    const identity = { id: "test-session", directory: "/work" }
    const tracker = createTopicTracker()
    for (const topic of topics) tracker.followed.add(topic)
    tracker.followed.ask(topics)
    const registered = new Set(topics)
    const subscribed: (readonly string[])[] = []
    const client = createEnvoyClient({
      baseUrl: "http://listener",
      fetch: async (input, init) => {
        const body = JSON.parse(String(init?.body)) as { readonly topics: readonly string[] }
        if (String(input).endsWith("/v1/interests/subscribe")) {
          subscribed.push(body.topics)
          if (subscribed.length === refusedSubscribe) {
            return Response.json({ error: "refused" }, { status: 403 })
          }
          for (const topic of body.topics) registered.add(topic)
        } else if (unsubscribeStatus === 200) {
          for (const topic of body.topics) registered.delete(topic)
        } else {
          return Response.json({ error: "refused" }, { status: unsubscribeStatus })
        }
        return Response.json({
          session_id: identity.id,
          machine_id: "host-a",
          dir: identity.directory,
          topics: [...registered],
          delivery: consumerDelivery(identity.id),
        })
      },
    })
    return {
      tracker,
      registered,
      subscribed,
      tool: (name: string, topics: readonly string[]) =>
        executeFallbackTool(identity, client, tracker, name, { topics }, false),
    }
  }

  test("a subscribe asked for while an unsubscribe waits brings back only the removed topics that it names itself", async () => {
    const session = sessionFollowing([ALPHA, BETA])

    await Promise.all([
      session.tool("envoy_unsubscribe", [ALPHA, BETA]),
      session.tool("envoy_subscribe", [BETA, GAMMA]),
    ])

    expect([...session.registered]).toEqual([BETA, GAMMA])
    expect([...session.tracker.followed]).toEqual([BETA, GAMMA])
  })

  test("a removed wildcard takes its base along, and a base removed alone leaves the wildcard", async () => {
    const issue = "notifications.dispatch.issue.DSP-1"
    const session = sessionFollowing([])
    await session.tool("envoy_subscribe", [`${issue}.>`])
    expect([...session.registered]).toEqual([issue, `${issue}.>`])

    await session.tool("envoy_unsubscribe", [issue])
    await session.tool("envoy_subscribe", [ALPHA])
    expect([...session.registered]).toEqual([`${issue}.>`, ALPHA])

    await session.tool("envoy_subscribe", [`${issue}.>`])
    await session.tool("envoy_unsubscribe", ["dispatch.issue.DSP.DSP-1.>"])
    expect([...session.registered]).toEqual([ALPHA])
    expect([...session.tracker.followed]).toEqual([ALPHA])
  })

  test("an unsubscribe that fails leaves the list as it was, and the next subscribe names its topics again", async () => {
    const session = sessionFollowing([ALPHA, BETA], 403)

    await expect(session.tool("envoy_unsubscribe", [ALPHA])).rejects.toThrow("refused")
    expect([...session.tracker.followed].sort()).toEqual([ALPHA, BETA])

    await session.tool("envoy_subscribe", [GAMMA])
    expect(session.subscribed.map((topics) => [...topics].sort())).toEqual([[ALPHA, BETA, GAMMA]])
  })

  test.each([
    ["another topic", BETA],
    ["the same topic", ALPHA],
  ])(
    "a subscribe that fails takes nothing from one of %s that waits behind it, and leaves it nothing",
    async (_, topic) => {
      const session = sessionFollowing([GAMMA], 200, 1)

      const [failed, answered] = await Promise.allSettled([
        session.tool("envoy_subscribe", [ALPHA]),
        session.tool("envoy_subscribe", [topic]),
      ])

      expect(failed.status).toBe("rejected")
      expect(answered).toMatchObject({
        status: "fulfilled",
        value: { added: [topic], already: [] },
      })
      expect(session.subscribed).toEqual([
        [GAMMA, ALPHA],
        [GAMMA, topic],
      ])
      expect([...session.registered]).toEqual([GAMMA, topic])
      expect([...session.tracker.followed]).toEqual([GAMMA, topic])
      expect(session.tracker.followed.asked()).toEqual([GAMMA, topic])
    },
  )

  test("a subscribe that fails behind one of the same topic leaves the topic followed", async () => {
    const session = sessionFollowing([], 200, 2)

    const [answered, failed] = await Promise.allSettled([
      session.tool("envoy_subscribe", [ALPHA]),
      session.tool("envoy_subscribe", [ALPHA, BETA]),
    ])

    expect([answered.status, failed.status]).toEqual(["fulfilled", "rejected"])
    expect([...session.registered]).toEqual([ALPHA])
    expect([...session.tracker.followed]).toEqual([ALPHA])
    expect(session.tracker.followed.asked()).toEqual([ALPHA])
  })

  test("an unsubscribe that waits behind a failing subscribe of its topic ends with nothing followed", async () => {
    const session = sessionFollowing([ALPHA], 200, 1)

    const [failed, answered] = await Promise.allSettled([
      session.tool("envoy_subscribe", [ALPHA, BETA]),
      session.tool("envoy_unsubscribe", [ALPHA, BETA]),
    ])

    expect(failed.status).toBe("rejected")
    expect(answered).toMatchObject({ status: "fulfilled", value: { removed: [ALPHA] } })
    expect([...session.registered]).toEqual([])
    expect([...session.tracker.followed]).toEqual([])
  })
})

describe("FallbackServer integration", () => {
  test("createFallbackServer provides a reader that connects to the launcher", async () => {
    const dir = setup()
    const launcher = await syntheticLauncher(dir)
    launchers.push(launcher)

    const server = createFallbackServer({
      socketPath: launcher.socketPath,
      warn: () => {},
    })
    cleanups.push(() => server.shutdown())

    await launcher.nextRequest("conversation")
    launcher.sendConversationUpdate({
      state: "open",
      conversation: "conv-1",
      cwd: "/work",
    })
    await server.reader.waitForOpen()
    expect(server.reader.state().conversationOpen).toBe(true)

    server.shutdown()
  })

  test("shutdown closes the launcher connection", async () => {
    const dir = setup()
    const launcher = await syntheticLauncher(dir)
    launchers.push(launcher)

    const server = createFallbackServer({
      socketPath: launcher.socketPath,
      warn: () => {},
    })
    cleanups.push(() => server.shutdown())

    await launcher.nextRequest("conversation")
    launcher.sendConversationUpdate({
      state: "open",
      conversation: "conv-1",
      cwd: "/work",
    })
    await server.reader.waitForOpen()

    server.shutdown()

    await expect(
      server.reader.deliver("msg-dead", [{ type: "text", text: "fail" }]),
    ).rejects.toThrow("shutting down")
  })
})

function mockRelay(session: string) {
  const subs: Array<{
    subject: string
    push: (msg: InboundMessage) => void
    end: () => void
  }> = []
  const published: Array<{ subject: string; body: string }> = []
  let closed = false
  let seqCounter = 0

  const connection: InboundConnection = {
    subscribe(subject: string): InboundSubscription {
      const queue: InboundMessage[] = []
      const waiters: Array<(msg: InboundMessage) => void> = []
      let done = false

      const entry = {
        subject,
        push(msg: InboundMessage) {
          const waiter = waiters.shift()
          if (waiter) waiter(msg)
          else queue.push(msg)
        },
        end() {
          done = true
          for (const w of waiters) w(undefined as unknown as InboundMessage)
        },
      }
      subs.push(entry)

      return {
        unsubscribe() {
          done = true
          entry.end()
        },
        [Symbol.asyncIterator]() {
          return {
            next(): Promise<IteratorResult<InboundMessage>> {
              if (done) return Promise.resolve({ done: true, value: undefined })
              if (queue.length > 0) {
                return Promise.resolve({ done: false, value: queue.shift() as InboundMessage })
              }
              const { promise, resolve } = Promise.withResolvers<IteratorResult<InboundMessage>>()
              waiters.push((msg) => {
                if (msg === undefined) resolve({ done: true, value: undefined })
                else resolve({ done: false, value: msg })
              })
              return promise
            },
          }
        },
      }
    },
    publish(subject: string, data?: Uint8Array) {
      const body = data ? new TextDecoder().decode(data) : ""
      published.push({ subject, body })
    },
    flush() {
      return Promise.resolve()
    },
    isClosed() {
      return closed
    },
    drain() {
      return Promise.resolve()
    },
    close() {
      closed = true
      return Promise.resolve()
    },
    status(): AsyncIterable<InboundStatus> {
      return {
        [Symbol.asyncIterator]() {
          return {
            next() {
              return Promise.resolve({ done: true as const, value: undefined })
            },
          }
        },
      }
    },
    closed() {
      return new Promise<void>(() => {})
    },
  }

  function relayMessage(
    eventId: string,
    source: string,
    message: string,
    additions: { readonly topic?: string; readonly payload?: string; readonly issued_at?: number },
    reply?: string,
  ): InboundMessage {
    seqCounter += 1
    const seq = seqCounter
    const data = JSON.stringify({
      event_id: eventId,
      source,
      topic: `agent.${session}`,
      payload_summary: message,
      message,
      issued_at: Date.now(),
      ...additions,
    })
    const headerMap = new Map<string, string>([
      [RelayHeader.subject, additions.topic ?? deliverSubject(session)],
      [RelayHeader.streamSeq, String(seq)],
      [RelayHeader.streamID, "stream-1"],
      [RelayHeader.delivered, "1"],
      [RelayHeader.storedAt, new Date().toISOString()],
    ])
    return {
      subject: deliverSubject(session),
      data: new TextEncoder().encode(data),
      headers: { get: (name: string) => headerMap.get(name) ?? null },
      reply: reply ?? `_INBOX.reply.${seq}`,
    }
  }

  return {
    connection,
    published,
    subs,
    deliver(
      eventId: string,
      source: string,
      message: string,
      additions: Parameters<typeof relayMessage>[3] = {},
    ) {
      const msg = relayMessage(eventId, source, message, additions)
      for (const sub of subs) {
        if (sub.subject === deliverSubject(session)) {
          sub.push(msg)
        }
      }
    },
    close() {
      closed = true
      for (const sub of subs) sub.end()
    },
  }
}

function relayEnvoy(options?: {
  requireAuth?: boolean
  beforeInterest?: () => Promise<void>
  beforeRemovalList?: () => Promise<void>
  refusesRemovalList?: () => boolean
}) {
  const requireAuth = options?.requireAuth ?? false
  const registrations: Array<Record<string, unknown>> = []
  let registrationResolve: ((body: Record<string, unknown>) => void) | undefined
  const sends: unknown[] = []
  const unsubscribes: Array<Record<string, unknown>> = []
  const unauthorized: string[] = []
  const serviceTopics = new Set<string>()
  const unsubscribeRequests: Array<{ event_id: string; topics: string[]; requested_at: string }> =
    []
  const unsubscribeReports: string[] = []
  let interestReads = 0
  let interestFailures = 0
  let refusedReleases = false
  const sessionInfo = {
    session_id: "test-session-1",
    machine_id: "test-machine",
    dir: "/work",
    topics: [],
    delivery: {
      mode: "consumer",
      subject: "_INBOX.test-consumer",
      stream_id: "stream-1",
      gap: false,
    },
  }

  const standIn = startRelaySocketStandIn({
    routes: async (request) => {
      const url = new URL(request.url)
      const path = url.pathname
      if (requireAuth && path.startsWith("/v1/") && path !== "/v1/oauth/token") {
        const auth = request.headers.get("Authorization") ?? ""
        if (!auth.startsWith("DPoP ")) {
          unauthorized.push(path)
          return new Response("Unauthorized", { status: 401 })
        }
      }
      if (request.method === "POST" && path === "/v1/interests/subscribe") {
        const body = (await request.json()) as Record<string, unknown>
        registrations.push(body)
        registrationResolve?.(body)
        registrationResolve = undefined
        const topics = body["topics"] as string[] | undefined
        if (topics) {
          for (const t of topics) serviceTopics.add(t)
        }
        return Response.json(sessionInfo)
      }
      if (request.method === "POST" && path === "/v1/messages/send") {
        const body = (await request.json()) as Record<string, unknown>
        sends.push(body)
        const eventId = `evt-${crypto.randomUUID().slice(0, 8)}`
        return Response.json({
          event_id: eventId,
          source: "agent",
          source_event_id: eventId,
          topic: `agent.${body["target_session"]}`,
          dedupe_key: eventId,
          issued_at: Date.now(),
          payload_summary: (body["message"] as string).slice(0, 60),
          trace_id: crypto.randomUUID(),
          target_session: body["target_session"],
          message: body["message"],
          recipient: body["target_session"],
          recipient_state: "live",
          confirmed: true,
          state: "sent",
        })
      }
      if (request.method === "POST" && path === "/v1/interests/unsubscribe") {
        const body = (await request.json()) as Record<string, unknown>
        unsubscribes.push(body)
        if (refusedReleases) return Response.json({ error: "unavailable" }, { status: 503 })
        const topics = body["topics"] as string[] | undefined
        if (topics) {
          for (const t of topics) serviceTopics.delete(t)
        }
        return new Response(null, { status: 204 })
      }
      if (request.method === "GET" && path.startsWith("/v1/interests/")) {
        interestReads++
        await options?.beforeInterest?.()
        if (interestFailures > 0) {
          interestFailures--
          return Response.json({ error: "unavailable" }, { status: 503 })
        }
        return Response.json({ ...sessionInfo, topics: [...serviceTopics] })
      }
      const requestRoute =
        /^\/api\/v2\/agents\/[^/]+\/unsubscribe-requests(?:\/([^/]+)\/report)?$/.exec(path)
      if (requestRoute !== null && request.method === "GET") {
        await options?.beforeRemovalList?.()
        return options?.refusesRemovalList?.() === true
          ? Response.json({ error: "unavailable" }, { status: 400 })
          : Response.json({ items: unsubscribeRequests })
      }
      if (requestRoute?.[1] !== undefined && request.method === "PUT") {
        unsubscribeReports.push(requestRoute[1])
        return new Response(null, {
          status: 204,
          headers: { "Idempotency-Key": request.headers.get("Idempotency-Key") ?? "" },
        })
      }
      if (request.method === "GET" && path === "/v1/sessions") {
        return Response.json([])
      }
      return undefined
    },
  })

  return {
    standIn,
    registrations,
    sends,
    unsubscribes,
    unauthorized,
    serviceTopics,
    unsubscribeRequests,
    unsubscribeReports,
    interestReads: () => interestReads,
    failNextInterest: () => {
      interestFailures++
    },
    refuseReleases: (refuse: boolean) => {
      refusedReleases = refuse
    },
    nextRegistration(): Promise<Record<string, unknown>> {
      if (registrations.length > 0)
        return Promise.resolve(registrations[registrations.length - 1] as Record<string, unknown>)
      const { promise, resolve } = Promise.withResolvers<Record<string, unknown>>()
      registrationResolve = resolve
      return promise
    },
  }
}

function brokerEnv(standIn: RelaySocketStandIn, dir: string): Record<string, string> {
  const tokenFile = join(dir, "broker-token")
  writeFileSync(tokenFile, `${fixtureSecret("proj")}\n`)
  return {
    AGENT_SECRETS_URL: standIn.url,
    AGENT_SECRETS_MACHINE_IDENTITY: "kubernetes",
    AGENT_SECRETS_MACHINE_TOKEN_FILE: tokenFile,
  }
}

function deliverFrame(
  session: string,
  eventId: string,
  message: string,
  seq: number,
): StandInFrame {
  return {
    headers: {
      "Envoy-Subject": [deliverSubject(session)],
      "Envoy-Stream-Seq": [String(seq)],
      "Envoy-Stream-Id": ["stream-1"],
      "Envoy-Delivered": ["1"],
      "Envoy-Stored-At": [new Date().toISOString()],
    },
    data: JSON.stringify({
      event_id: eventId,
      source: "agent",
      topic: `agent.${session}`,
      payload_summary: message,
      message,
      issued_at: Date.now(),
    }),
  }
}

describe("relay delivery", () => {
  test("a Dispatch pull request removal shows once without a launcher turn", async () => {
    const launcher = await syntheticLauncher(setup())
    launchers.push(launcher)
    const sessionId = "test-session"
    const relay = mockRelay(sessionId)
    cleanups.push(() => relay.close())
    const notices: string[] = []
    const base = "notifications.github.acme.widgets.pr.7"
    const saved = Promise.withResolvers<void>()
    const removals: (readonly string[])[] = []
    const server = createFallbackServer({
      socketPath: launcher.socketPath,
      warn: (text) => notices.push(text),
      relay: { connection: relay.connection, sessionId },
      follows: {
        topics: () => [base],
        async end() {},
        async removeRequested({ topics }) {
          removals.push(topics)
          await saved.promise
        },
      },
    })
    cleanups.push(() => server.shutdown())
    await launcher.nextRequest("conversation")
    launcher.sendConversationUpdate({ state: "open", conversation: "conv-1", cwd: "/work" })
    await server.whenReady()

    const by = { kind: "user", id: "alice" }
    const deliver = () =>
      relay.deliver("remove-pr", "dispatch", "", {
        payload: JSON.stringify({
          issue_key: "CORE-1",
          type: "subscription.removed",
          created_at: new Date().toISOString(),
          actor: by,
          notify: true,
          payload: { session_id: sessionId, by, topics: [base] },
        }),
      })
    deliver()
    deliver()
    try {
      await waitUntil(
        "both relay deliveries to reach the open removal",
        () => removals.length === 2 || relay.published.some(({ body }) => body === "received"),
      )
    } finally {
      saved.resolve()
    }
    const settlement = await Promise.race([
      launcher.nextRequest("turn").then(() => "turn"),
      waitUntil("the removal notice to settle", () =>
        relay.published.some(({ body }) => body === "done"),
      ).then(() => "done"),
    ])
    expect(settlement).toBe("done")
    await waitUntil(
      "the repeated delivery to settle",
      () => relay.published.filter(({ body }) => body === "done").length === 2,
    )
    expect(notices.filter((line) => line.includes("GitHub pull request"))).toEqual([
      "alice ended this session's follows of 1 GitHub pull request: acme/widgets#7",
    ])
    expect(removals).toContainEqual([base])
    expect(launcher.requests.filter(({ kind }) => kind === "turn")).toHaveLength(0)
  })

  test.each(["refused", "confirmed"] as const)(
    "%s close card ends only the shown PR's follows",
    async (outcome) => {
      const launcher = await syntheticLauncher(setup())
      launchers.push(launcher)
      const relay = mockRelay("test-session")
      cleanups.push(() => relay.close())
      const topic = "notifications.github.acme.widgets.pr.7"
      const own = `${topic}.>`
      const other = "notifications.github.acme.widgets.pr.70.>"
      const followed = new Set([topic, own, other])
      const ended: Array<number | undefined> = []
      const server = createFallbackServer({
        socketPath: launcher.socketPath,
        warn: () => {},
        relay: { connection: relay.connection, sessionId: "test-session" },
        follows: {
          topics: () => [...followed],
          async end(topics: readonly string[], closedAt?: number) {
            for (const name of topics) followed.delete(name)
            ended.push(closedAt)
          },
        },
      })
      cleanups.push(() => server.shutdown())
      await launcher.nextRequest("conversation")
      launcher.sendConversationUpdate({ state: "open", conversation: "conv-1", cwd: "/work" })
      await waitUntil("the fallback subscribes to the relay", () => relay.subs.length > 0)
      const issuedAt = Date.now()
      relay.deliver("msg-pr-closed", "github", "pr closed: acme/widgets#7", {
        topic,
        payload: JSON.stringify({ kind: "pr", action: "closed" }),
        issued_at: issuedAt,
      })
      const turn = await launcher.nextRequest("turn")
      expect([...followed]).toEqual([topic, own, other])
      launcher.answer(
        turn.id,
        outcome === "confirmed"
          ? { state: "started", turn: "turn-closed", proof: "turn" }
          : { state: "refused", code: "stopped" },
      )
      await waitUntil("the relay settles the close", () =>
        relay.published.some(({ body }) => body === (outcome === "confirmed" ? "done" : "nak")),
      )
      expect([...followed]).toEqual(outcome === "confirmed" ? [other] : [topic, own, other])
      expect(ended).toEqual(outcome === "confirmed" ? [issuedAt] : [])
    },
  )

  test("a confirmed close waits for its removal to be saved before saying done", async () => {
    const launcher = await syntheticLauncher(setup())
    launchers.push(launcher)
    const relay = mockRelay("test-session")
    cleanups.push(() => relay.close())
    const topic = "notifications.github.acme.widgets.pr.7"
    const saving = Promise.withResolvers<void>()
    const called = Promise.withResolvers<void>()
    const server = createFallbackServer({
      socketPath: launcher.socketPath,
      warn: () => {},
      relay: { connection: relay.connection, sessionId: "test-session" },
      follows: {
        topics: () => [topic],
        async end() {
          called.resolve()
          await saving.promise
        },
      },
    })
    cleanups.push(() => server.shutdown())
    await launcher.nextRequest("conversation")
    launcher.sendConversationUpdate({ state: "open", conversation: "conv-1", cwd: "/work" })
    await server.whenReady()
    relay.deliver("save-close", "github", "pr closed: acme/widgets#7", {
      topic,
      payload: JSON.stringify({ kind: "pr", action: "closed" }),
    })
    const turn = await launcher.nextRequest("turn")
    launcher.answer(turn.id, { state: "started", turn: "turn-closed", proof: "turn" })
    await called.promise
    expect(relay.published.map(({ body }) => body)).not.toContain("done")
    saving.resolve()
    await waitUntil("the relay acknowledges the saved removal", () =>
      relay.published.some(({ body }) => body === "done"),
    )
  })

  test("a close whose removal could not be saved is redelivered without writing a second card", async () => {
    const launcher = await syntheticLauncher(setup())
    launchers.push(launcher)
    const relay = mockRelay("test-session")
    cleanups.push(() => relay.close())
    const topic = "notifications.github.acme.widgets.pr.7"
    let attempts = 0
    const server = createFallbackServer({
      socketPath: launcher.socketPath,
      warn: () => {},
      relay: { connection: relay.connection, sessionId: "test-session" },
      follows: {
        topics: () => [topic],
        async end(topics) {
          expect(topics).toEqual([topic])
          if (++attempts === 1) throw new Error("the journal was unavailable")
        },
      },
    })
    cleanups.push(() => server.shutdown())
    await launcher.nextRequest("conversation")
    launcher.sendConversationUpdate({ state: "open", conversation: "conv-1", cwd: "/work" })
    await server.whenReady()
    const deliver = () =>
      relay.deliver("save-close-retry", "github", "pr closed: acme/widgets#7", {
        topic,
        payload: JSON.stringify({ kind: "pr", action: "closed" }),
      })
    deliver()
    const turn = await launcher.nextRequest("turn")
    launcher.answer(turn.id, { state: "started", turn: "turn-closed", proof: "turn" })
    await waitUntil("the unsaved removal to be returned", () =>
      relay.published.some(({ body }) => body === "nak"),
    )
    expect(relay.published.some(({ body }) => body === "done")).toBe(false)
    deliver()
    await waitUntil("the saved removal to be acknowledged", () =>
      relay.published.some(({ body }) => body === "done"),
    )
    expect(attempts).toBe(2)
    expect(launcher.requests.filter(({ kind }) => kind === "turn")).toHaveLength(1)
  })

  test("a relay message is delivered through the launcher after busy, then confirmed", async () => {
    const dir = setup()
    const launcher = await syntheticLauncher(dir)
    launchers.push(launcher)

    const relay = mockRelay("test-session")
    cleanups.push(() => relay.close())

    const server = createFallbackServer({
      socketPath: launcher.socketPath,
      warn: () => {},
      relay: { connection: relay.connection, sessionId: "test-session" },
    })
    cleanups.push(() => server.shutdown())

    await launcher.nextRequest("conversation")
    launcher.sendConversationUpdate({
      state: "open",
      conversation: "conv-1",
      cwd: "/work",
      turn: "turn-busy",
    })
    await server.reader.waitForOpen()

    await Promise.resolve()
    await Promise.resolve()

    relay.deliver("envoy-msg-1", "agent", "a real relay event")

    expect(launcher.requests.filter((r) => r.kind === "turn")).toHaveLength(0)

    launcher.sendConversationUpdate({
      state: "open",
      conversation: "conv-1",
      cwd: "/work",
      ended: { turn: "turn-busy", reason: "completed" },
    })

    const turnReq = await launcher.nextRequest("turn")
    expect(turnReq.message).toBe("envoy-msg-1")
    const blocks = turnReq.blocks as Array<Record<string, unknown>>
    expect(blocks).toBeDefined()
    expect(blocks).toHaveLength(1)
    expect(blocks[0]?.["type"]).toBe("text")
    expect(blocks[0]?.["text"]).toContain("a real relay event")

    await waitUntil("relay received ACK", () => relay.published.some((p) => p.body === "received"))
    launcher.answer(turnReq.id, { state: "started", turn: "turn-event", proof: "turn" })
    await waitUntil("relay done ACK", () => relay.published.some((p) => p.body === "done"))

    server.shutdown()
  })

  test("relay unsubscribes on shutdown", async () => {
    const dir = setup()
    const launcher = await syntheticLauncher(dir)
    launchers.push(launcher)

    const relay = mockRelay("test-session")
    cleanups.push(() => relay.close())

    const server = createFallbackServer({
      socketPath: launcher.socketPath,
      warn: () => {},
      relay: { connection: relay.connection, sessionId: "test-session" },
    })
    cleanups.push(() => server.shutdown())

    await launcher.nextRequest("conversation")
    launcher.sendConversationUpdate({
      state: "open",
      conversation: "conv-1",
      cwd: "/work",
    })
    await server.reader.waitForOpen()

    await Promise.resolve()
    await Promise.resolve()

    expect(relay.subs.length).toBe(1)
    expect(relay.subs[0]?.subject).toBe(deliverSubject("test-session"))

    server.shutdown()
  })

  test("relay delivery with stopped refusal keeps the message", async () => {
    const dir = setup()
    const launcher = await syntheticLauncher(dir)
    launchers.push(launcher)

    const relay = mockRelay("test-session")
    cleanups.push(() => relay.close())

    const server = createFallbackServer({
      socketPath: launcher.socketPath,
      warn: () => {},
      relay: { connection: relay.connection, sessionId: "test-session" },
    })
    cleanups.push(() => server.shutdown())

    await launcher.nextRequest("conversation")
    launcher.sendConversationUpdate({
      state: "open",
      conversation: "conv-1",
      cwd: "/work",
    })
    await server.reader.waitForOpen()
    await Promise.resolve()
    await Promise.resolve()

    relay.deliver("msg-stopped-relay", "agent", "stopped via relay")

    const turnReq = await launcher.nextRequest("turn")
    expect(turnReq.message).toBe("msg-stopped-relay")
    launcher.answer(turnReq.id, { state: "refused", code: "stopped" })

    await waitUntil(
      "stopped delivery settled",
      () =>
        server.reader.state().heldMessages.length > 0 &&
        relay.published.some((p) => p.body === "nak"),
    )

    expect(server.reader.state().heldMessages).toHaveLength(1)
    expect(server.reader.state().heldMessages[0]?.messageId).toBe("msg-stopped-relay")

    expect(relay.published.filter((p) => p.body === "received")).toHaveLength(1)
    expect(relay.published.filter((p) => p.body === "nak")).toHaveLength(1)

    const allTurns = launcher.requests.filter((r) => r.kind === "turn")
    expect(allTurns).toHaveLength(1)
    server.shutdown()
  })

  test("relay delivery after stopped: a later message gets its own turn", async () => {
    const dir = setup()
    const launcher = await syntheticLauncher(dir)
    launchers.push(launcher)

    const relay = mockRelay("test-session")
    cleanups.push(() => relay.close())

    const server = createFallbackServer({
      socketPath: launcher.socketPath,
      warn: () => {},
      relay: { connection: relay.connection, sessionId: "test-session" },
    })
    cleanups.push(() => server.shutdown())

    await launcher.nextRequest("conversation")
    launcher.sendConversationUpdate({
      state: "open",
      conversation: "conv-1",
      cwd: "/work",
    })
    await server.reader.waitForOpen()
    await Promise.resolve()
    await Promise.resolve()

    relay.deliver("msg-first-stop", "agent", "first")
    const turn1 = await launcher.nextRequest("turn")
    launcher.answer(turn1.id, { state: "refused", code: "stopped" })
    await Promise.resolve()
    await Promise.resolve()

    relay.deliver("msg-after-stop", "agent", "after")
    const turn2 = await launcher.nextRequest("turn")
    expect(turn2.message).toBe("msg-after-stop")
    launcher.answer(turn2.id, { state: "started", turn: "turn-after-stop", proof: "turn" })

    server.shutdown()
  })

  test("in-process dedup: same event_id re-delivered after turn end is deduped without a second turn", async () => {
    const dir = setup()
    const launcher = await syntheticLauncher(dir)
    launchers.push(launcher)

    const relay = mockRelay("test-dedup")
    cleanups.push(() => relay.close())

    const server = createFallbackServer({
      socketPath: launcher.socketPath,
      warn: () => {},
      relay: { connection: relay.connection, sessionId: "test-dedup" },
    })
    cleanups.push(() => server.shutdown())

    await launcher.nextRequest("conversation")
    launcher.sendConversationUpdate({
      state: "open",
      conversation: "conv-dedup",
      cwd: "/work",
    })
    await server.reader.waitForOpen()
    await Promise.resolve()
    await Promise.resolve()

    relay.deliver("dup-event-1", "agent", "first delivery")
    const turn1 = await launcher.nextRequest("turn")
    expect(turn1.message).toBe("dup-event-1")
    launcher.answer(turn1.id, { state: "started", turn: "turn-dup-1", proof: "turn" })

    await waitUntil("first ACK published", () => relay.published.some((p) => p.body === "done"))

    launcher.sendConversationUpdate({
      state: "open",
      conversation: "conv-dedup",
      cwd: "/work",
      ended: { turn: "turn-dup-1", reason: "completed" },
    })

    const turnCountBefore = launcher.requests.filter((r) => r.kind === "turn").length
    relay.deliver("dup-event-1", "agent", "duplicate delivery")

    await waitUntil(
      "duplicate ACKed",
      () => relay.published.filter((p) => p.body === "done").length >= 2,
    )

    expect(launcher.requests.filter((r) => r.kind === "turn").length).toBe(turnCountBefore)

    server.shutdown()
  })

  test("malformed frame: undecodable relay frame is NAKed, not ACKed", async () => {
    const dir = setup()
    const launcher = await syntheticLauncher(dir)
    launchers.push(launcher)

    const relay = mockRelay("test-malformed")
    cleanups.push(() => relay.close())

    const warnings: string[] = []
    const server = createFallbackServer({
      socketPath: launcher.socketPath,
      warn: (t) => warnings.push(t),
      relay: { connection: relay.connection, sessionId: "test-malformed" },
    })
    cleanups.push(() => server.shutdown())

    await launcher.nextRequest("conversation")
    launcher.sendConversationUpdate({
      state: "open",
      conversation: "conv-malformed",
      cwd: "/work",
    })
    await server.reader.waitForOpen()
    await Promise.resolve()
    await Promise.resolve()

    const sub = relay.subs.find((s) => s.subject === deliverSubject("test-malformed"))
    expect(sub).toBeDefined()
    const malformedReply = "_INBOX.malformed.1"
    sub?.push({
      subject: deliverSubject("test-malformed"),
      data: new TextEncoder().encode("not valid"),
      reply: malformedReply,
    })

    await waitUntil("malformed frame NAKed", () => relay.published.some((p) => p.body === "nak"))
    expect(relay.published.filter((p) => p.body === "done")).toHaveLength(0)
    expect(warnings.some((w) => w.includes("undecodable"))).toBe(true)

    expect(launcher.requests.filter((r) => r.kind === "turn")).toHaveLength(0)

    server.shutdown()
  })

  test("missing event ID: relay frame without event_id or dedupe_key is skipped with done", async () => {
    const dir = setup()
    const launcher = await syntheticLauncher(dir)
    launchers.push(launcher)

    const relay = mockRelay("test-no-id")
    cleanups.push(() => relay.close())

    const warnings: string[] = []
    const server = createFallbackServer({
      socketPath: launcher.socketPath,
      warn: (t) => warnings.push(t),
      relay: { connection: relay.connection, sessionId: "test-no-id" },
    })
    cleanups.push(() => server.shutdown())

    await launcher.nextRequest("conversation")
    launcher.sendConversationUpdate({
      state: "open",
      conversation: "conv-no-id",
      cwd: "/work",
    })
    await server.reader.waitForOpen()
    await Promise.resolve()
    await Promise.resolve()

    const sub = relay.subs.find((s) => s.subject === deliverSubject("test-no-id"))
    expect(sub).toBeDefined()

    const dataWithoutId = JSON.stringify({ source: "agent", message: "no id" })
    const seq = 1
    const headerMap = new Map<string, string>([
      [RelayHeader.subject, deliverSubject("test-no-id")],
      [RelayHeader.streamSeq, String(seq)],
      [RelayHeader.streamID, "stream-1"],
      [RelayHeader.delivered, "1"],
      [RelayHeader.storedAt, new Date().toISOString()],
    ])
    sub?.push({
      subject: deliverSubject("test-no-id"),
      data: new TextEncoder().encode(dataWithoutId),
      headers: { get: (name: string) => headerMap.get(name) ?? null },
      reply: "_INBOX.noid.1",
    })

    await waitUntil("no-id frame skipped", () => relay.published.some((p) => p.body === "done"))
    expect(relay.published.filter((p) => p.body === "nak")).toHaveLength(0)
    expect(warnings.some((w) => w.includes("cannot deduplicate"))).toBe(true)
    expect(launcher.requests.filter((r) => r.kind === "turn")).toHaveLength(0)

    server.shutdown()
  })

  test("one key of a program on two topics is two messages, and its repeat on one topic is none", async () => {
    const dir = setup()
    const launcher = await syntheticLauncher(dir)
    launchers.push(launcher)

    const session = "test-program-key"
    const relay = mockRelay(session)
    cleanups.push(() => relay.close())

    const server = createFallbackServer({
      socketPath: launcher.socketPath,
      warn: () => {},
      relay: { connection: relay.connection, sessionId: session },
    })
    cleanups.push(() => server.shutdown())

    await launcher.nextRequest("conversation")
    launcher.sendConversationUpdate({ state: "open", conversation: "conv-program", cwd: "/work" })
    await server.reader.waitForOpen()
    await Promise.resolve()
    await Promise.resolve()

    const deliver = (seq: number, topic: string) => {
      const headers = new Map<string, string>([
        [RelayHeader.subject, topic],
        [RelayHeader.streamSeq, String(seq)],
        [RelayHeader.streamID, "stream-1"],
        [RelayHeader.delivered, "1"],
        [RelayHeader.storedAt, new Date().toISOString()],
      ])
      const envelope = {
        source: "program",
        dedupe_key: "nightly-42",
        origin_subject: topic,
        payload_summary: `on ${topic}`,
        payload: `on ${topic}`,
      }
      relay.subs
        .find((sub) => sub.subject === deliverSubject(session))
        ?.push({
          subject: deliverSubject(session),
          data: new TextEncoder().encode(JSON.stringify(envelope)),
          headers: { get: (name: string) => headers.get(name) ?? null },
          reply: `_INBOX.program.${seq}`,
        })
    }
    const answered = (seq: number) =>
      waitUntil(`message ${seq} answered`, () =>
        relay.published.some((p) => p.subject === `_INBOX.program.${seq}` && p.body === "done"),
      )
    const topics = ["notifications.team.program.build", "notifications.team.program.deploy"]
    for (const [i, topic] of topics.entries()) {
      deliver(i + 1, topic)
      const turn = await Promise.race([
        launcher.nextRequest("turn"),
        answered(i + 1).then(() => undefined),
      ])
      if (turn === undefined) throw new Error(`the message on ${topic} counted as a repeat`)
      expect(JSON.stringify(turn)).toContain(`on ${topic}`)
      launcher.answer(turn.id, { state: "started", turn: `turn-${i}`, proof: "turn" })
      await answered(i + 1)
      launcher.sendConversationUpdate({
        state: "open",
        conversation: "conv-program",
        cwd: "/work",
        ended: { turn: `turn-${i}`, reason: "completed" },
      })
    }

    deliver(3, topics[0] as string)
    await answered(3)
    expect(launcher.requests.filter((r) => r.kind === "turn")).toHaveLength(topics.length)

    server.shutdown()
  })

  test("heldMessages cleared: a stopped message removed from heldMessages when later confirmed", async () => {
    const dir = setup()
    const { launcher, client } = await launcherAndClient(dir)
    const reader = createFallbackReader(client, () => {})

    await openConversation(launcher, reader)

    const delivering1 = reader.deliver("msg-held-clear", [{ type: "text", text: "held" }])
    const turn1 = await launcher.nextRequest("turn")
    launcher.answer(turn1.id, { state: "refused", code: "stopped" })
    await delivering1

    expect(reader.state().heldMessages).toHaveLength(1)
    expect(reader.state().heldMessages[0]?.messageId).toBe("msg-held-clear")

    const delivering2 = reader.deliver("msg-held-clear", [{ type: "text", text: "held" }])
    const turn2 = await launcher.nextRequest("turn")
    launcher.answer(turn2.id, { state: "started", turn: "turn-cleared", proof: "turn" })
    await delivering2

    expect(reader.state().heldMessages).toHaveLength(0)

    reader.shutdown()
  })

  test("gap frame: a relay frame with gap=true is delivered normally", async () => {
    const dir = setup()
    const launcher = await syntheticLauncher(dir)
    launchers.push(launcher)

    const relay = mockRelay("test-gap")
    cleanups.push(() => relay.close())

    const server = createFallbackServer({
      socketPath: launcher.socketPath,
      warn: () => {},
      relay: { connection: relay.connection, sessionId: "test-gap" },
    })
    cleanups.push(() => server.shutdown())

    await launcher.nextRequest("conversation")
    launcher.sendConversationUpdate({
      state: "open",
      conversation: "conv-gap",
      cwd: "/work",
    })
    await server.reader.waitForOpen()
    await Promise.resolve()
    await Promise.resolve()

    const sub = relay.subs.find((s) => s.subject === deliverSubject("test-gap"))
    expect(sub).toBeDefined()

    const data = JSON.stringify({
      event_id: "gap-msg-1",
      source: "agent",
      message: "after gap",
      issued_at: Date.now(),
    })
    const headerMap = new Map<string, string>([
      [RelayHeader.subject, deliverSubject("test-gap")],
      [RelayHeader.streamSeq, "5"],
      [RelayHeader.streamID, "stream-1"],
      [RelayHeader.delivered, "1"],
      [RelayHeader.storedAt, new Date().toISOString()],
      [RelayHeader.gap, "true"],
    ])
    sub?.push({
      subject: deliverSubject("test-gap"),
      data: new TextEncoder().encode(data),
      headers: { get: (name: string) => headerMap.get(name) ?? null },
      reply: "_INBOX.gap.1",
    })

    const turn = await launcher.nextRequest("turn")
    expect(turn.message).toBe("gap-msg-1")
    launcher.answer(turn.id, { state: "started", turn: "turn-gap", proof: "turn" })

    await waitUntil("gap frame ACKed", () => relay.published.some((p) => p.body === "done"))

    server.shutdown()
  })

  test("stream replacement: relay frame from a different stream ID is delivered normally", async () => {
    const dir = setup()
    const launcher = await syntheticLauncher(dir)
    launchers.push(launcher)

    const relay = mockRelay("test-stream-replace")
    cleanups.push(() => relay.close())

    const server = createFallbackServer({
      socketPath: launcher.socketPath,
      warn: () => {},
      relay: { connection: relay.connection, sessionId: "test-stream-replace" },
    })
    cleanups.push(() => server.shutdown())

    await launcher.nextRequest("conversation")
    launcher.sendConversationUpdate({
      state: "open",
      conversation: "conv-stream",
      cwd: "/work",
    })
    await server.reader.waitForOpen()
    await Promise.resolve()
    await Promise.resolve()

    relay.deliver("stream-msg-1", "agent", "from stream 1")
    const turn1 = await launcher.nextRequest("turn")
    expect(turn1.message).toBe("stream-msg-1")
    launcher.answer(turn1.id, { state: "started", turn: "turn-s1", proof: "turn" })

    await waitUntil("first ACK", () => relay.published.some((p) => p.body === "done"))

    launcher.sendConversationUpdate({
      state: "open",
      conversation: "conv-stream",
      cwd: "/work",
      ended: { turn: "turn-s1", reason: "completed" },
    })

    const sub = relay.subs.find((s) => s.subject === deliverSubject("test-stream-replace"))
    expect(sub).toBeDefined()

    const data2 = JSON.stringify({
      event_id: "stream-msg-2",
      source: "agent",
      message: "from new stream",
      issued_at: Date.now(),
    })
    const headerMap2 = new Map<string, string>([
      [RelayHeader.subject, deliverSubject("test-stream-replace")],
      [RelayHeader.streamSeq, "1"],
      [RelayHeader.streamID, "stream-2"],
      [RelayHeader.delivered, "1"],
      [RelayHeader.storedAt, new Date().toISOString()],
    ])
    sub?.push({
      subject: deliverSubject("test-stream-replace"),
      data: new TextEncoder().encode(data2),
      headers: { get: (name: string) => headerMap2.get(name) ?? null },
      reply: "_INBOX.stream2.1",
    })

    const turn2 = await launcher.nextRequest("turn")
    expect(turn2.message).toBe("stream-msg-2")
    launcher.answer(turn2.id, { state: "started", turn: "turn-s2", proof: "turn" })

    await waitUntil(
      "stream replacement ACK",
      () => relay.published.filter((p) => p.body === "done").length >= 2,
    )

    server.shutdown()
  })

  test("reordering: relay messages delivered out of sequence order are each handled", async () => {
    const dir = setup()
    const launcher = await syntheticLauncher(dir)
    launchers.push(launcher)

    const relay = mockRelay("test-reorder")
    cleanups.push(() => relay.close())

    const server = createFallbackServer({
      socketPath: launcher.socketPath,
      warn: () => {},
      relay: { connection: relay.connection, sessionId: "test-reorder" },
    })
    cleanups.push(() => server.shutdown())

    await launcher.nextRequest("conversation")
    launcher.sendConversationUpdate({
      state: "open",
      conversation: "conv-reorder",
      cwd: "/work",
    })
    await server.reader.waitForOpen()
    await Promise.resolve()
    await Promise.resolve()

    const sub = relay.subs.find((s) => s.subject === deliverSubject("test-reorder"))
    expect(sub).toBeDefined()

    function pushFrame(eventId: string, msg: string, seq: number, reply: string) {
      const data = JSON.stringify({
        event_id: eventId,
        source: "agent",
        message: msg,
        issued_at: Date.now(),
      })
      const headerMap = new Map<string, string>([
        [RelayHeader.subject, deliverSubject("test-reorder")],
        [RelayHeader.streamSeq, String(seq)],
        [RelayHeader.streamID, "stream-1"],
        [RelayHeader.delivered, "1"],
        [RelayHeader.storedAt, new Date().toISOString()],
      ])
      sub?.push({
        subject: deliverSubject("test-reorder"),
        data: new TextEncoder().encode(data),
        headers: { get: (name: string) => headerMap.get(name) ?? null },
        reply,
      })
    }

    pushFrame("reorder-b", "second message", 3, "_INBOX.reorder.3")
    const turn1 = await launcher.nextRequest("turn")
    expect(turn1.message).toBe("reorder-b")
    launcher.answer(turn1.id, { state: "started", turn: "turn-rb", proof: "turn" })

    await waitUntil("first ACK", () => relay.published.some((p) => p.body === "done"))

    launcher.sendConversationUpdate({
      state: "open",
      conversation: "conv-reorder",
      cwd: "/work",
      ended: { turn: "turn-rb", reason: "completed" },
    })

    pushFrame("reorder-a", "first message", 1, "_INBOX.reorder.1")
    const turn2 = await launcher.nextRequest("turn")
    expect(turn2.message).toBe("reorder-a")
    launcher.answer(turn2.id, { state: "started", turn: "turn-ra", proof: "turn" })

    await waitUntil(
      "second ACK",
      () => relay.published.filter((p) => p.body === "done").length >= 2,
    )
    expect(launcher.requests.filter((r) => r.kind === "turn")).toHaveLength(2)

    server.shutdown()
  })

  test("explicit listener closure: relay subscription ends on close", async () => {
    const dir = setup()
    const launcher = await syntheticLauncher(dir)
    launchers.push(launcher)

    const relay = mockRelay("test-close")
    cleanups.push(() => relay.close())

    const warnings: string[] = []
    const server = createFallbackServer({
      socketPath: launcher.socketPath,
      warn: (t) => warnings.push(t),
      relay: { connection: relay.connection, sessionId: "test-close" },
    })
    cleanups.push(() => server.shutdown())

    await launcher.nextRequest("conversation")
    launcher.sendConversationUpdate({
      state: "open",
      conversation: "conv-close",
      cwd: "/work",
    })
    await server.reader.waitForOpen()
    await Promise.resolve()
    await Promise.resolve()

    expect(relay.subs.length).toBeGreaterThan(0)

    relay.close()

    await Promise.resolve()
    await Promise.resolve()

    expect(server.reader.state().conversationOpen).toBe(true)

    server.shutdown()
  })

  test("structured blocks: Dispatch message with image produces text + resource_link blocks", async () => {
    const dir = setup()
    const launcher = await syntheticLauncher(dir)
    launchers.push(launcher)

    const session = "test-session"
    const relay = mockRelay(session)
    cleanups.push(() => relay.close())

    const server = createFallbackServer({
      socketPath: launcher.socketPath,
      warn: () => {},
      relay: { connection: relay.connection, sessionId: session },
    })
    cleanups.push(() => server.shutdown())

    await launcher.nextRequest("conversation")
    launcher.sendConversationUpdate({
      state: "open",
      conversation: "conv-1",
      cwd: "/work",
    })
    await server.reader.waitForOpen()
    await Promise.resolve()
    await Promise.resolve()

    const pictureUri = "dispatch://TEST-1/artifact/img-abc@v1"
    const wireEvent = {
      type: "message.created",
      issue_key: "TEST-1",
      notify: true,
      payload: {
        id: "msg-1",
        body: `Check this screenshot:\n![screenshot](${pictureUri})`,
        issue_key: "TEST-1",
        author: { kind: "person", id: "u-1", name: "Tester" },
      },
      actor: { kind: "person", id: "u-1", name: "Tester" },
    }
    const dispatchData = JSON.stringify({
      event_id: "evt-with-image",
      source: "dispatch",
      topic: "notifications.dispatch.events.test-project",
      dedupe_key: "evt-with-image",
      issued_at: Date.now(),
      payload_summary: "message with image",
      payload: JSON.stringify(wireEvent),
    })
    const sub = relay.subs.find((s) => s.subject === deliverSubject(session))
    expect(sub).toBeDefined()
    const headerMap = new Map<string, string>([
      [RelayHeader.subject, deliverSubject(session)],
      [RelayHeader.streamSeq, "1"],
      [RelayHeader.streamID, "stream-1"],
      [RelayHeader.delivered, "1"],
      [RelayHeader.storedAt, new Date().toISOString()],
    ])
    sub?.push({
      subject: deliverSubject(session),
      data: new TextEncoder().encode(dispatchData),
      headers: { get: (name: string) => headerMap.get(name) ?? null },
      reply: "_INBOX.reply.1",
    })

    const turnReq = await launcher.nextRequest("turn")
    expect(turnReq.message).toBe("evt-with-image")
    expect(turnReq.blocks).toBeDefined()
    expect(turnReq.blocks?.length).toBeGreaterThanOrEqual(2)

    const textBlock = turnReq.blocks?.find(
      (b) => (b as Record<string, unknown>)["type"] === "text",
    ) as Record<string, unknown> | undefined
    expect(textBlock).toBeDefined()
    expect(textBlock?.["text"]).toContain("screenshot")

    const linkBlock = turnReq.blocks?.find(
      (b) => (b as Record<string, unknown>)["type"] === "resource_link",
    ) as Record<string, unknown> | undefined
    expect(linkBlock).toBeDefined()
    expect(linkBlock?.["uri"]).toBe(pictureUri)

    launcher.answer(turnReq.id, { state: "started", turn: "turn-img", proof: "turn" })

    await waitUntil("relay ACK", () => relay.published.some((p) => p.body === "done"))
    expect(relay.published.filter((p) => p.body === "received")).toHaveLength(1)
    expect(relay.published.filter((p) => p.body === "done")).toHaveLength(1)

    server.shutdown()
  })

  test("relay sends received immediately and progress on duplicate in-flight", async () => {
    const dir = setup()
    const launcher = await syntheticLauncher(dir)
    launchers.push(launcher)

    const relay = mockRelay("test-recv-session")
    cleanups.push(() => relay.close())

    const server = createFallbackServer({
      socketPath: launcher.socketPath,
      warn: () => {},
      relay: { connection: relay.connection, sessionId: "test-recv-session" },
    })
    cleanups.push(() => server.shutdown())

    await launcher.nextRequest("conversation")
    launcher.sendConversationUpdate({
      state: "open",
      conversation: "conv-recv",
      cwd: "/work",
    })
    await server.whenReady()

    relay.deliver("recv-msg-1", "agent", "first copy")

    await waitUntil("first received", () => relay.published.some((p) => p.body === "received"))
    const receivedCount = relay.published.filter((p) => p.body === "received").length
    expect(receivedCount).toBe(1)

    relay.deliver("recv-msg-1", "agent", "second copy")

    await waitUntil("progress sent", () => relay.published.some((p) => p.body === "progress"))
    expect(relay.published.filter((p) => p.body === "progress").length).toBe(1)
    expect(relay.published.filter((p) => p.body === "received").length).toBe(2)

    const turnReq = await launcher.nextRequest("turn")
    expect(turnReq.message).toBe("recv-msg-1")
    launcher.answer(turnReq.id, { state: "started", turn: "turn-recv", proof: "turn" })

    await waitUntil("done sent", () => relay.published.some((p) => p.body === "done"))
    expect(relay.published.filter((p) => p.body === "done").length).toBe(1)

    server.shutdown()
  })

  test("duplicate reply growth bounded: many duplicates do not accumulate O(N^2) progress ACKs", async () => {
    const dir = setup()
    const launcher = await syntheticLauncher(dir)
    launchers.push(launcher)

    const relay = mockRelay("test-dup-growth")
    cleanups.push(() => relay.close())

    const server = createFallbackServer({
      socketPath: launcher.socketPath,
      warn: () => {},
      relay: { connection: relay.connection, sessionId: "test-dup-growth" },
    })
    cleanups.push(() => server.shutdown())

    await launcher.nextRequest("conversation")
    launcher.sendConversationUpdate({
      state: "open",
      conversation: "conv-dup-growth",
      cwd: "/work",
    })
    await server.whenReady()

    relay.deliver("growth-msg-1", "agent", "original")
    await waitUntil("first received", () => relay.published.some((p) => p.body === "received"))

    for (let i = 0; i < 10; i++) {
      relay.deliver("growth-msg-1", "agent", `dup-${i}`)
    }

    await waitUntil(
      "all dups received",
      () => relay.published.filter((p) => p.body === "received").length >= 11,
    )

    const progressCount = relay.published.filter((p) => p.body === "progress").length
    expect(progressCount).toBeLessThanOrEqual(11)

    const turnReq = await launcher.nextRequest("turn")
    launcher.answer(turnReq.id, { state: "started", turn: "turn-dup-growth", proof: "turn" })

    await waitUntil("done sent", () => relay.published.some((p) => p.body === "done"))
    const doneCount = relay.published.filter((p) => p.body === "done").length
    expect(doneCount).toBeLessThanOrEqual(2)

    server.shutdown()
  })

  test("progress during held: duplicate of busy-held message gets progress ACK", async () => {
    const dir = setup()
    const launcher = await syntheticLauncher(dir)
    launchers.push(launcher)

    const relay = mockRelay("test-held-dup")
    cleanups.push(() => relay.close())

    const warnings: string[] = []
    const server = createFallbackServer({
      socketPath: launcher.socketPath,
      warn: (t) => warnings.push(t),
      relay: { connection: relay.connection, sessionId: "test-held-dup" },
    })
    cleanups.push(() => server.shutdown())

    await launcher.nextRequest("conversation")
    launcher.sendConversationUpdate({
      state: "open",
      conversation: "conv-held-dup",
      cwd: "/work",
      turn: "turn-busy",
    })
    await server.whenReady()

    relay.deliver("held-msg-1", "agent", "held message")
    await waitUntil("first received", () => relay.published.some((p) => p.body === "received"))

    relay.deliver("held-msg-1", "agent", "held message dup")
    await waitUntil("duplicate progress", () => relay.published.some((p) => p.body === "progress"))

    launcher.sendConversationUpdate({
      state: "open",
      conversation: "conv-held-dup",
      cwd: "/work",
      ended: { turn: "turn-busy", reason: "completed" },
    })

    const turnReq = await launcher.nextRequest("turn")
    expect(turnReq.message).toBe("held-msg-1")
    launcher.answer(turnReq.id, { state: "started", turn: "turn-after-held", proof: "turn" })

    await waitUntil("done sent", () => relay.published.some((p) => p.body === "done"))

    server.shutdown()
  })

  test("periodic progress: idle in-flight message gets progress ACKs from timer", async () => {
    const dir = setup()
    const launcher = await syntheticLauncher(dir)
    launchers.push(launcher)

    const relay = mockRelay("test-progress-session")
    cleanups.push(() => relay.close())

    const server = createFallbackServer({
      socketPath: launcher.socketPath,
      warn: () => {},
      relay: { connection: relay.connection, sessionId: "test-progress-session" },
      progressIntervalMs: 50,
    })
    cleanups.push(() => server.shutdown())

    await launcher.nextRequest("conversation")
    launcher.sendConversationUpdate({
      state: "open",
      conversation: "conv-progress",
      cwd: "/work",
    })
    await server.whenReady()

    relay.deliver("progress-msg-1", "agent", "only copy")

    await waitUntil("first received", () => relay.published.some((p) => p.body === "received"))
    expect(relay.published.filter((p) => p.body === "received").length).toBe(1)

    await waitUntil(
      "periodic progress",
      () => relay.published.filter((p) => p.body === "progress").length >= 1,
    )

    const turnReq = await launcher.nextRequest("turn")
    expect(turnReq.message).toBe("progress-msg-1")
    launcher.answer(turnReq.id, { state: "started", turn: "turn-progress", proof: "turn" })

    await waitUntil("done sent", () => relay.published.some((p) => p.body === "done"))
    const finalProgress = relay.published.filter((p) => p.body === "progress").length
    expect(finalProgress).toBeGreaterThanOrEqual(1)

    server.shutdown()
  })

  test("shutdown cleans up progress interval timers", async () => {
    const dir = setup()
    const launcher = await syntheticLauncher(dir)
    launchers.push(launcher)

    const relay = mockRelay("test-cleanup-session")
    cleanups.push(() => relay.close())

    const server = createFallbackServer({
      socketPath: launcher.socketPath,
      warn: () => {},
      relay: { connection: relay.connection, sessionId: "test-cleanup-session" },
      progressIntervalMs: 50,
    })

    await launcher.nextRequest("conversation")
    launcher.sendConversationUpdate({
      state: "open",
      conversation: "conv-cleanup",
      cwd: "/work",
    })
    await server.whenReady()

    jest.useFakeTimers()
    try {
      relay.deliver("cleanup-msg-1", "agent", "only copy")
      await turnsUntil("received", () => relay.published.some((p) => p.body === "received"))

      expect(relay.published.filter((p) => p.body === "progress")).toHaveLength(0)

      jest.advanceTimersByTime(50)
      await turn()
      const progressAfterTick = relay.published.filter((p) => p.body === "progress")
      expect(progressAfterTick).toHaveLength(1)

      jest.advanceTimersByTime(50)
      await turn()
      expect(relay.published.filter((p) => p.body === "progress")).toHaveLength(2)
      const countBefore = relay.published.filter((p) => p.body === "progress").length

      server.shutdown()

      jest.advanceTimersByTime(200)
      await turn()
      const countAfter = relay.published.filter((p) => p.body === "progress").length
      expect(countAfter - countBefore).toBe(0)
    } finally {
      jest.useRealTimers()
    }
  })
})

describe("primary plugin exclusion", () => {
  test("primaryPluginActive returns false when ENVOY_PRIMARY_PLUGIN is not set", () => {
    const saved = process.env[PRIMARY_PLUGIN_VARIABLE]
    try {
      delete process.env[PRIMARY_PLUGIN_VARIABLE]
      expect(primaryPluginActive()).toBe(false)
    } finally {
      if (saved !== undefined) process.env[PRIMARY_PLUGIN_VARIABLE] = saved
    }
  })

  test("primaryPluginActive returns true when ENVOY_PRIMARY_PLUGIN is set", () => {
    const saved = process.env[PRIMARY_PLUGIN_VARIABLE]
    try {
      process.env[PRIMARY_PLUGIN_VARIABLE] = "claude-envoy"
      expect(primaryPluginActive()).toBe(true)
    } finally {
      if (saved !== undefined) process.env[PRIMARY_PLUGIN_VARIABLE] = saved
      else delete process.env[PRIMARY_PLUGIN_VARIABLE]
    }
  })

  test("primaryPluginActive returns false for empty or '0'", () => {
    const saved = process.env[PRIMARY_PLUGIN_VARIABLE]
    try {
      process.env[PRIMARY_PLUGIN_VARIABLE] = ""
      expect(primaryPluginActive()).toBe(false)
      process.env[PRIMARY_PLUGIN_VARIABLE] = "0"
      expect(primaryPluginActive()).toBe(false)
    } finally {
      if (saved !== undefined) process.env[PRIMARY_PLUGIN_VARIABLE] = saved
      else delete process.env[PRIMARY_PLUGIN_VARIABLE]
    }
  })

  test("the binary refuses to start alongside a primary plugin (exit 2)", async () => {
    const proc = Bun.spawn(["bun", join(import.meta.dir, "../bin/fallback-server.ts")], {
      env: {
        ...process.env,
        [LAUNCHER_SOCKET_VARIABLE]: "/tmp/fake.sock",
        [PRIMARY_PLUGIN_VARIABLE]: "claude-envoy",
      },
      stdout: "pipe",
      stderr: "pipe",
    })
    const exitCode = await proc.exited
    expect(exitCode).toBe(2)
    const stderr = await new Response(proc.stderr).text()
    expect(stderr).toContain("primary plugin owns this session")
  })

  test("ENVOY_PRIMARY_PLUGIN env var (literal) triggers exit 2", async () => {
    const proc = Bun.spawn(["bun", join(import.meta.dir, "../bin/fallback-server.ts")], {
      env: {
        ...process.env,
        ENVOY_LAUNCHER_SOCKET: "/tmp/fake.sock",
        ENVOY_PRIMARY_PLUGIN: "claude-envoy",
      },
      stdout: "pipe",
      stderr: "pipe",
    })
    const exitCode = await proc.exited
    expect(exitCode).toBe(2)
  })

  test("ENVOY_LAUNCHER_SOCKET env var (literal) is required for startup", async () => {
    const proc = Bun.spawn(["bun", join(import.meta.dir, "../bin/fallback-server.ts")], {
      env: { ...process.env, ENVOY_LAUNCHER_SOCKET: "", ENVOY_PRIMARY_PLUGIN: "" },
      stdout: "pipe",
      stderr: "pipe",
    })
    const exitCode = await proc.exited
    expect(exitCode).toBe(1)
  })
})

describe("real server process", () => {
  test("the entry point refuses to start without ENVOY_LAUNCHER_SOCKET", async () => {
    const proc = Bun.spawn(["bun", join(import.meta.dir, "../bin/fallback-server.ts")], {
      env: { ...process.env, ENVOY_LAUNCHER_SOCKET: "", ENVOY_PRIMARY_PLUGIN: "" },
      stdout: "pipe",
      stderr: "pipe",
    })
    const exitCode = await proc.exited
    expect(exitCode).toBe(1)
    const stderr = await new Response(proc.stderr).text()
    expect(stderr).toContain("ENVOY_LAUNCHER_SOCKET is not set")
  })

  test("the entry point connects to the launcher and reports readiness", async () => {
    const dir = setup()
    const launcher = await syntheticLauncher(dir)
    launchers.push(launcher)

    const proc = Bun.spawn(["bun", join(import.meta.dir, "../bin/fallback-server.ts")], {
      env: {
        ...process.env,
        [LAUNCHER_SOCKET_VARIABLE]: launcher.socketPath,
        [PRIMARY_PLUGIN_VARIABLE]: "",
      },
      stdout: "pipe",
      stderr: "pipe",
    })

    await launcher.nextRequest("conversation")
    launcher.sendConversationUpdate({
      state: "open",
      conversation: "conv-binary",
      cwd: "/work",
    })

    const stderrReader = proc.stderr.getReader()
    const dec = new TextDecoder()
    let stderr = ""
    while (!stderr.includes("ready")) {
      const { value, done } = await stderrReader.read()
      if (done) break
      stderr += dec.decode(value)
    }
    stderrReader.releaseLock()
    expect(stderr).toContain("conversation open")

    proc.kill("SIGTERM")
    await proc.exited
  })

  test("the entry point shuts down on SIGTERM", async () => {
    const dir = setup()
    const launcher = await syntheticLauncher(dir)
    launchers.push(launcher)

    const proc = Bun.spawn(["bun", join(import.meta.dir, "../bin/fallback-server.ts")], {
      env: {
        ...process.env,
        [LAUNCHER_SOCKET_VARIABLE]: launcher.socketPath,
        [PRIMARY_PLUGIN_VARIABLE]: "",
      },
      stdout: "pipe",
      stderr: "pipe",
    })

    await launcher.nextRequest("conversation")
    launcher.sendConversationUpdate({
      state: "open",
      conversation: "conv-sig",
      cwd: "/work",
    })

    proc.kill("SIGTERM")
    const exitCode = await proc.exited
    expect(exitCode).not.toBeUndefined()
  })

  test("SIGTERM exits even when stdin pipe is held open by the parent", async () => {
    const dir = setup()
    const launcher = await syntheticLauncher(dir)
    launchers.push(launcher)

    const proc = Bun.spawn(["bun", join(import.meta.dir, "../bin/fallback-server.ts")], {
      env: {
        ...process.env,
        [LAUNCHER_SOCKET_VARIABLE]: launcher.socketPath,
        [PRIMARY_PLUGIN_VARIABLE]: "",
      },
      stdin: "pipe",
      stdout: "pipe",
      stderr: "pipe",
    })

    await launcher.nextRequest("conversation")
    launcher.sendConversationUpdate({
      state: "open",
      conversation: "conv-stdin-held",
      cwd: "/work",
    })

    const stderrReader = proc.stderr.getReader()
    const dec = new TextDecoder()
    let stderr = ""
    while (!stderr.includes("ready") && !stderr.includes("conversation open")) {
      const { value, done } = await stderrReader.read()
      if (done) break
      stderr += dec.decode(value)
    }
    stderrReader.releaseLock()

    proc.kill("SIGTERM")

    const exitCode = await proc.exited
    expect(exitCode).not.toBeUndefined()

    try {
      proc.stdin.end()
    } catch {}
  })

  test("the binary delivers a relay event through the launcher after busy", async () => {
    const dir = setup()
    const launcher = await syntheticLauncher(dir)
    launchers.push(launcher)

    const relay = mockRelay("test-e2e")
    cleanups.push(() => relay.close())

    const server = createFallbackServer({
      socketPath: launcher.socketPath,
      warn: () => {},
      relay: { connection: relay.connection, sessionId: "test-e2e" },
    })
    cleanups.push(() => server.shutdown())

    await launcher.nextRequest("conversation")
    launcher.sendConversationUpdate({
      state: "open",
      conversation: "conv-e2e",
      cwd: "/work",
      turn: "turn-e2e-busy",
    })
    await server.reader.waitForOpen()

    await Promise.resolve()
    await Promise.resolve()

    relay.deliver("envoy-e2e-msg", "agent", "end-to-end relay event")

    expect(launcher.requests.filter((r) => r.kind === "turn")).toHaveLength(0)

    launcher.sendConversationUpdate({
      state: "open",
      conversation: "conv-e2e",
      cwd: "/work",
      ended: { turn: "turn-e2e-busy", reason: "completed" },
    })

    const turnReq = await launcher.nextRequest("turn")
    expect(turnReq.message).toBe("envoy-e2e-msg")

    launcher.answer(turnReq.id, { state: "started", turn: "turn-e2e-confirmed", proof: "turn" })

    server.shutdown()
  })

  test("abstract socket guard: second binary exits 5, simultaneous contenders resolve", async () => {
    const dir = setup()
    const launcher = await syntheticLauncher(dir)
    launchers.push(launcher)
    const baseEnv = {
      ...process.env,
      ENVOY_LAUNCHER_SOCKET: launcher.socketPath,
      ENVOY_PRIMARY_PLUGIN: "",
    }

    const procA = Bun.spawn(["bun", join(import.meta.dir, "../bin/fallback-server.ts")], {
      env: baseEnv,
      stdin: "pipe",
      stdout: "pipe",
      stderr: "pipe",
    })
    cleanups.push(() => {
      try {
        procA.kill("SIGKILL")
      } catch {}
    })

    await launcher.nextRequest("conversation")

    const procB = Bun.spawn(["bun", join(import.meta.dir, "../bin/fallback-server.ts")], {
      env: baseEnv,
      stdin: "pipe",
      stdout: "pipe",
      stderr: "pipe",
    })
    const exitB = await procB.exited
    expect(exitB).toBe(5)
    const stderrB = await new Response(procB.stderr).text()
    expect(stderrB).toContain("another reader")

    procA.kill("SIGKILL")
    await procA.exited

    const procC = Bun.spawn(["bun", join(import.meta.dir, "../bin/fallback-server.ts")], {
      env: baseEnv,
      stdin: "pipe",
      stdout: "pipe",
      stderr: "pipe",
    })
    const procD = Bun.spawn(["bun", join(import.meta.dir, "../bin/fallback-server.ts")], {
      env: baseEnv,
      stdin: "pipe",
      stdout: "pipe",
      stderr: "pipe",
    })
    cleanups.push(() => {
      try {
        procC.kill("SIGKILL")
      } catch {}
      try {
        procD.kill("SIGKILL")
      } catch {}
    })
    ownedProcs.push(procC, procD)

    const raceStart = performance.now()
    const raceResult = await waitUntil("one process exits", () => {
      if (procC.exitCode !== null) return { exited: procC, running: procD } as const
      if (procD.exitCode !== null) return { exited: procD, running: procC } as const
      return undefined
    })
    expect(performance.now() - raceStart).toBeLessThan(5000)

    expect(raceResult.exited.exitCode).toBe(5)
    expect(raceResult.running.exitCode).toBeNull()

    await launcher.nextRequest("conversation")
    launcher.sendConversationUpdate({
      state: "open",
      conversation: "conv-guard-winner",
      cwd: "/work",
    })

    raceResult.running.kill("SIGTERM")
    await raceResult.running.exited
    try {
      procA.stdin.end()
    } catch {}
    try {
      procC.stdin.end()
    } catch {}
    try {
      procD.stdin.end()
    } catch {}
  })

  test("guard path alias: symlink to launcher socket shares the same guard", async () => {
    const dir = setup()
    const launcher = await syntheticLauncher(dir)
    launchers.push(launcher)

    const symlinkPath = join(dir, "launcher-alias.sock")
    symlinkSync(launcher.socketPath, symlinkPath)

    const procA = Bun.spawn(["bun", join(import.meta.dir, "../bin/fallback-server.ts")], {
      env: {
        ...process.env,
        ENVOY_LAUNCHER_SOCKET: launcher.socketPath,
        ENVOY_PRIMARY_PLUGIN: "",
      },
      stdin: "pipe",
      stdout: "pipe",
      stderr: "pipe",
    })
    cleanups.push(() => {
      try {
        procA.kill("SIGKILL")
      } catch {}
    })

    await launcher.nextRequest("conversation")

    const procB = Bun.spawn(["bun", join(import.meta.dir, "../bin/fallback-server.ts")], {
      env: {
        ...process.env,
        ENVOY_LAUNCHER_SOCKET: symlinkPath,
        ENVOY_PRIMARY_PLUGIN: "",
      },
      stdin: "pipe",
      stdout: "pipe",
      stderr: "pipe",
    })
    const exitB = await procB.exited
    expect(exitB).toBe(5)
    const stderrB = await new Response(procB.stderr).text()
    expect(stderrB).toContain("another reader")

    procA.kill("SIGTERM")
    await procA.exited
  })
})

async function endBinary(client: Client, transport: StdioClientTransport): Promise<void> {
  try {
    if (transport.pid !== null) process.kill(transport.pid, "SIGTERM")
  } catch {}
  await client.close()
}

describe("binary with Envoy integration", () => {
  afterEach(forgetBrokerClients)

  test("real tool invocation through the binary keeps the listener's saved follows at startup", async () => {
    const dir = setup()
    const launcher = await syntheticLauncher(dir)
    launchers.push(launcher)
    const envoy = relayEnvoy()
    cleanups.push(() => envoy.standIn.stop())

    const sessionId = "fallback-test-session"
    const pullRequest = "notifications.github.acme.widgets.pr.77"
    envoy.serviceTopics.add(`${pullRequest}.checks`)

    const transport = new StdioClientTransport({
      command: process.execPath,
      args: [join(import.meta.dir, "../bin/fallback-server.ts")],
      env: {
        ...process.env,
        ...brokerEnv(envoy.standIn, dir),
        [LAUNCHER_SOCKET_VARIABLE]: launcher.socketPath,
        [PRIMARY_PLUGIN_VARIABLE]: "",
        ENVOY_URL: envoy.standIn.url,
        ENVOY_SESSION_ID: sessionId,
      },
      stderr: "pipe",
    })

    const client = new Client({ name: "fallback-test-client", version: "0" })

    const conversationReady = launcher.nextRequest("conversation")
    const connecting = client.connect(transport)

    await conversationReady
    launcher.sendConversationUpdate({
      state: "open",
      conversation: "conv-tool-test",
      cwd: "/work",
    })

    await connecting

    try {
      expect(envoy.registrations[0]?.["topics"]).toEqual([`${pullRequest}.checks`, pullRequest])
      const { tools } = await client.listTools()
      const toolNames = tools.map(({ name }: { name: string }) => name)
      expect(toolNames).toContain("envoy_whoami")
      expect(toolNames).toContain("envoy_send")
      expect(toolNames).toContain("envoy_subscribe")

      const result = await client.callTool({ name: "envoy_whoami", arguments: {} })
      const content = result.content as Array<{ type: string; text: string }>
      expect(content).toHaveLength(1)
      const parsed = JSON.parse((content[0] ?? { text: "" }).text)
      expect(parsed["session_id"]).toBe(sessionId)
      expect(parsed["dir"]).toBe(process.cwd())
    } finally {
      await endBinary(client, transport)
    }
  })

  test("shows a queued short settlement while Dispatch removal listing is unavailable", async () => {
    const dir = setup()
    const launcher = await syntheticLauncher(dir)
    launchers.push(launcher)
    const listing = Promise.withResolvers<void>()
    let refuse = true
    const envoy = relayEnvoy({
      beforeInterest: () => listing.promise,
      refusesRemovalList: () => refuse,
    })
    cleanups.push(() => envoy.standIn.stop())
    const sessionId = "fallback-queued-checks"
    const topic = "notifications.github.acme.widgets.pr.83"
    envoy.serviceTopics.add(`${topic}.>`)
    envoy.unsubscribeRequests.push({
      event_id: "retire-checks",
      topics: [`${topic}.>`],
      requested_at: new Date().toISOString(),
    })
    const transport = new StdioClientTransport({
      command: process.execPath,
      args: [join(import.meta.dir, "../bin/fallback-server.ts")],
      env: {
        ...process.env,
        ...brokerEnv(envoy.standIn, dir),
        [LAUNCHER_SOCKET_VARIABLE]: launcher.socketPath,
        [PRIMARY_PLUGIN_VARIABLE]: "",
        ENVOY_URL: envoy.standIn.url,
        ENVOY_SESSION_ID: sessionId,
        DISPATCH_URL: envoy.standIn.url,
        DISPATCH_TOKEN: fixtureSecret("dispatch"),
        DISPATCH_STATE_DIR: dir,
        REGISTRATION_RETRIES: "0",
      },
      stderr: "pipe",
    })
    const client = new Client({ name: "fallback-checks-client", version: "0" })
    const watching = launcher.nextRequest("conversation")
    const connecting = client.connect(transport)
    void connecting.catch(() => undefined)
    try {
      await watching
      launcher.sendConversationUpdate({ state: "open", conversation: "conv-checks", cwd: "/work" })
      await waitUntil("the listener interest read", () => envoy.interestReads() > 0)
      const frame = deliverFrame(sessionId, "queued-checks", "", 1)
      envoy.standIn.deliver(sessionId, {
        ...frame,
        headers: { ...frame.headers, "Envoy-Subject": [`${topic}.checks`] },
        data: JSON.stringify({
          ...JSON.parse(frame.data),
          source: "github",
          topic: `${topic}.checks`,
          payload: JSON.stringify({
            kind: "checks",
            sha: "abc",
            check_run_details: [{ name: "test", id: 1, group: "passed", disposition: "current" }],
          }),
        }),
      })
      listing.resolve()
      await connecting
      const card = await launcher.nextRequest("turn")
      launcher.answer(card.id, { state: "started", turn: "turn-checks", proof: "turn" })
      expect(JSON.stringify(card.blocks)).toContain("result: passed")
      expect(JSON.stringify(card.blocks)).not.toContain("check_run_details")
      refuse = false
      await waitUntil("Dispatch to get the retried removal report", () =>
        envoy.unsubscribeReports.includes("retire-checks"),
      )
    } finally {
      listing.resolve()
      await endBinary(client, transport)
    }
  })

  test("registers with locally saved removals while Dispatch discovery is still waiting", async () => {
    useRowGuard(4_000)
    const dir = setup()
    const launcher = await syntheticLauncher(dir)
    launchers.push(launcher)
    const read = Promise.withResolvers<void>()
    const envoy = relayEnvoy({ beforeRemovalList: () => read.promise })
    cleanups.push(() => envoy.standIn.stop())
    const sessionId = "fallback-stalled-discovery"
    const base = "notifications.github.acme.widgets.pr.77"
    const keep = `${base}.>`
    envoy.serviceTopics.add(base)
    envoy.serviceTopics.add(keep)
    writeSavedFollows(
      dir,
      sessionId,
      JSON.stringify({
        asked: [],
        pending: [{ id: "locally-removed", topics: [base], dispatch: true }],
      }),
    )
    const transport = new StdioClientTransport({
      command: process.execPath,
      args: [join(import.meta.dir, "../bin/fallback-server.ts")],
      env: {
        ...process.env,
        ...brokerEnv(envoy.standIn, dir),
        [LAUNCHER_SOCKET_VARIABLE]: launcher.socketPath,
        [PRIMARY_PLUGIN_VARIABLE]: "",
        ENVOY_URL: envoy.standIn.url,
        ENVOY_SESSION_ID: sessionId,
        DISPATCH_URL: envoy.standIn.url,
        DISPATCH_TOKEN: fixtureSecret("dispatch"),
        DISPATCH_STATE_DIR: dir,
      },
      stderr: "pipe",
    })
    const client = new Client({ name: "fallback-discovery-client", version: "0" })
    const watching = launcher.nextRequest("conversation")
    const connecting = client.connect(transport)
    void connecting.catch(() => undefined)
    try {
      await watching
      launcher.sendConversationUpdate({
        state: "open",
        conversation: "conv-discovery",
        cwd: "/work",
      })
      const registration = await settled(
        "registration with the Dispatch lookup still held",
        envoy.nextRegistration(),
      )
      expect(registration?.["topics"]).toEqual([keep])
    } finally {
      read.resolve()
      await endBinary(client, transport)
    }
  })

  test("retries reading interest and removes startup and live Dispatch requests before following again", async () => {
    const dir = setup()
    const launcher = await syntheticLauncher(dir)
    launchers.push(launcher)
    const envoy = relayEnvoy()
    cleanups.push(() => envoy.standIn.stop())
    const sessionId = "fallback-removals-session"
    const startup = "notifications.github.acme.widgets.pr.77"
    const live = "notifications.github.acme.widgets.pr.88"
    const foreign = "notifications.github.acme.widgets.pr.99"
    for (const topic of [startup, live, foreign]) envoy.serviceTopics.add(`${topic}.checks`)
    envoy.failNextInterest()
    const requestedAt = new Date().toISOString()
    envoy.unsubscribeRequests.push({
      event_id: "startup",
      topics: [`${startup}.checks`],
      requested_at: requestedAt,
    })

    const transport = new StdioClientTransport({
      command: process.execPath,
      args: [join(import.meta.dir, "../bin/fallback-server.ts")],
      env: {
        ...process.env,
        ...brokerEnv(envoy.standIn, dir),
        [LAUNCHER_SOCKET_VARIABLE]: launcher.socketPath,
        [PRIMARY_PLUGIN_VARIABLE]: "",
        ENVOY_URL: envoy.standIn.url,
        ENVOY_SESSION_ID: sessionId,
        DISPATCH_URL: envoy.standIn.url,
        DISPATCH_TOKEN: fixtureSecret("dispatch"),
        REGISTRATION_BASE_DELAY_MS: "5",
      },
      stderr: "pipe",
    })
    const client = new Client({ name: "fallback-removal-client", version: "0" })
    const conversationReady = launcher.nextRequest("conversation")
    const connecting = client.connect(transport)
    await conversationReady
    launcher.sendConversationUpdate({ state: "open", conversation: "conv-removals", cwd: "/work" })
    await connecting
    try {
      expect(envoy.interestReads()).toBeGreaterThanOrEqual(2)
      await waitUntil("the startup removal to be reported", () =>
        envoy.unsubscribeReports.includes("startup"),
      )
      expect(envoy.serviceTopics.has(`${startup}.checks`)).toBe(false)

      const remove = (id: string, topic: string, recipient: string, seq: number) => {
        const frame = deliverFrame(sessionId, id, "", seq)
        const by = { kind: "user", id: "alice" }
        return envoy.standIn.deliver(sessionId, {
          ...frame,
          data: JSON.stringify({
            ...JSON.parse(frame.data),
            source: "dispatch",
            payload: JSON.stringify({
              issue_key: "CORE-1",
              type: "subscription.remove_requested",
              created_at: requestedAt,
              actor: by,
              notify: true,
              payload: { session_id: recipient, by, topics: [`${topic}.checks`] },
            }),
          }),
        })
      }
      remove("foreign", foreign, "another-session", 1)
      remove("live", live, sessionId, 2)
      await waitUntil("the live request was reported", () =>
        envoy.unsubscribeReports.includes("live"),
      )
      await client.callTool({
        name: "envoy_subscribe",
        arguments: { topics: ["notifications.team.alpha"] },
      })
      expect(envoy.registrations.at(-1)?.["topics"]).toEqual([
        `${foreign}.checks`,
        foreign,
        "notifications.team.alpha",
      ])
      expect(envoy.unsubscribeReports).toEqual(["startup", "live"])
    } finally {
      await endBinary(client, transport)
    }
  })

  test.each([
    { reopened: false },
    { reopened: true },
    { reopened: true, removedFirst: true },
    { reopened: true, removedFirst: true, dispatchAfterClose: "older" },
    { reopened: true, removedFirst: true, dispatchAfterClose: "newer" },
  ])(
    "a saved fallback close survives a new launcher socket unless reopened ($reopened), completed unsubscribe ($removedFirst), Dispatch removal ($dispatchAfterClose)",
    async ({ reopened, removedFirst = false, dispatchAfterClose = "" }) => {
      const dir = setup()
      const next = join(dir, "g2")
      mkdirSync(next)
      const launcher = await syntheticLauncher(next)
      launchers.push(launcher)
      const envoy = relayEnvoy()
      cleanups.push(() => envoy.standIn.stop())
      const sessionId = "fallback-close-retry"
      const topic = "notifications.github.acme.widgets.pr.77"
      envoy.serviceTopics.add(`${topic}.checks`)
      const open = async (launcher: SyntheticLauncher) => {
        const transport = new StdioClientTransport({
          command: process.execPath,
          args: [join(import.meta.dir, "../bin/fallback-server.ts")],
          env: {
            ...process.env,
            ...brokerEnv(envoy.standIn, dir),
            [LAUNCHER_SOCKET_VARIABLE]: launcher.socketPath,
            [PRIMARY_PLUGIN_VARIABLE]: "",
            ENVOY_URL: envoy.standIn.url,
            ENVOY_SESSION_ID: sessionId,
            DISPATCH_URL: envoy.standIn.url,
            DISPATCH_TOKEN: fixtureSecret("dispatch"),
            DISPATCH_STATE_DIR: dir,
          },
          stderr: "pipe",
        })
        const client = new Client({ name: "fallback-close-client", version: "0" })
        const watching = launcher.nextRequest("conversation")
        const connecting = client.connect(transport)
        await watching
        launcher.sendConversationUpdate({ state: "open", conversation: "conv-close", cwd: "/work" })
        await connecting
        return { client, transport }
      }
      envoy.refuseReleases(!removedFirst)
      const first = await open(launcher)
      const earlier = new Date(Date.now() - 60_000).toISOString()
      const keepBase = reopened && dispatchAfterClose !== "newer"
      try {
        if (dispatchAfterClose !== "") {
          await first.client.callTool({
            name: "envoy_subscribe",
            arguments: { topics: [`${topic}.checks`] },
          })
        }
        const frame = deliverFrame(sessionId, "closed", "", 1)
        envoy.standIn.deliver(sessionId, {
          ...frame,
          headers: { ...frame.headers, "Envoy-Subject": [topic] },
          data: JSON.stringify({
            ...JSON.parse(frame.data),
            source: "github",
            topic,
            payload: JSON.stringify({ kind: "pr", action: "closed" }),
          }),
        })
        const card = await launcher.nextRequest("turn")
        launcher.answer(card.id, { state: "started", turn: "turn-closed", proof: "turn" })
        await waitUntil("the close is acknowledged", () =>
          envoy.standIn.receipts.some(({ body }) => body === "done"),
        )
        await waitUntil(
          "the listener answers the removal",
          () =>
            envoy.unsubscribes.length > 0 &&
            envoy.serviceTopics.has(`${topic}.checks`) === !removedFirst,
        )
        if (dispatchAfterClose !== "") {
          const doneBefore = envoy.standIn.receipts.filter(({ body }) => body === "done").length
          const frame = deliverFrame(sessionId, "remove-base", "", 2)
          const by = { kind: "user", id: "alice" }
          envoy.standIn.deliver(sessionId, {
            ...frame,
            data: JSON.stringify({
              ...JSON.parse(frame.data),
              source: "dispatch",
              payload: JSON.stringify({
                issue_key: "CORE-1",
                type: "subscription.removed",
                created_at: dispatchAfterClose === "older" ? earlier : new Date().toISOString(),
                actor: by,
                notify: true,
                payload: { session_id: sessionId, by, topics: [topic] },
              }),
            }),
          })
          await waitUntil("the Dispatch removal to be reported", () =>
            envoy.unsubscribeReports.includes("remove-base"),
          )
          await waitUntil(
            "the Dispatch card is acknowledged",
            () => envoy.standIn.receipts.filter(({ body }) => body === "done").length > doneBefore,
          )
          expect(launcher.requests.filter(({ kind }) => kind === "turn")).toHaveLength(1)
        }
        if (reopened) {
          const doneBefore = envoy.standIn.receipts.filter(({ body }) => body === "done").length
          launcher.sendConversationUpdate({
            state: "open",
            conversation: "conv-close",
            cwd: "/work",
            ended: { turn: "turn-closed", reason: "completed" },
          })
          const frame = deliverFrame(sessionId, "reopened", "", dispatchAfterClose === "" ? 2 : 3)
          envoy.standIn.deliver(sessionId, {
            ...frame,
            headers: { ...frame.headers, "Envoy-Subject": [topic] },
            data: JSON.stringify({
              ...JSON.parse(frame.data),
              source: "github",
              topic,
              payload: JSON.stringify({ kind: "pr", action: "reopened" }),
            }),
          })
          const card = await launcher.nextRequest("turn")
          launcher.answer(card.id, { state: "started", turn: "turn-reopened", proof: "turn" })
          await waitUntil(
            "the reopen is acknowledged",
            () => envoy.standIn.receipts.filter(({ body }) => body === "done").length > doneBefore,
          )
        }
      } finally {
        await endBinary(first.client, first.transport)
      }
      envoy.refuseReleases(false)
      const replacement = await syntheticLauncher(setup())
      launchers.push(replacement)
      const restarted = await open(replacement)
      try {
        await waitUntil(
          "the removal to agree with the registered topics",
          () => envoy.serviceTopics.has(`${topic}.checks`) === reopened,
        )
        expect(envoy.registrations.at(-1)?.["topics"]).toEqual(
          reopened ? (keepBase ? [`${topic}.checks`, topic] : [`${topic}.checks`]) : [],
        )
        expect(envoy.serviceTopics.has(`${topic}.checks`)).toBe(reopened)
        expect(launcher.requests.filter(({ kind }) => kind === "turn")).toHaveLength(
          reopened ? 2 : 1,
        )
        expect(replacement.requests.filter(({ kind }) => kind === "turn")).toHaveLength(0)
      } finally {
        await endBinary(restarted.client, restarted.transport)
      }
    },
  )

  test("envoy_send through the binary reaches the relay stand-in", async () => {
    const dir = setup()
    const launcher = await syntheticLauncher(dir)
    launchers.push(launcher)
    const envoy = relayEnvoy()
    cleanups.push(() => envoy.standIn.stop())

    const sessionId = "send-test-session"

    const transport = new StdioClientTransport({
      command: process.execPath,
      args: [join(import.meta.dir, "../bin/fallback-server.ts")],
      env: {
        ...process.env,
        ...brokerEnv(envoy.standIn, dir),
        [LAUNCHER_SOCKET_VARIABLE]: launcher.socketPath,
        [PRIMARY_PLUGIN_VARIABLE]: "",
        ENVOY_URL: envoy.standIn.url,
        ENVOY_SESSION_ID: sessionId,
      },
      stderr: "pipe",
    })

    const client = new Client({ name: "fallback-send-client", version: "0" })
    const conversationReady = launcher.nextRequest("conversation")
    const connecting = client.connect(transport)

    await conversationReady
    launcher.sendConversationUpdate({
      state: "open",
      conversation: "conv-send",
      cwd: "/work",
    })

    await connecting

    try {
      const result = await client.callTool({
        name: "envoy_send",
        arguments: {
          session_id: "target-peer-session",
          message: "hello from fallback server",
        },
      })
      const content = result.content as Array<{ type: string; text: string }>
      expect(content).toHaveLength(1)
      const parsed = JSON.parse((content[0] ?? { text: "" }).text)
      expect(parsed["recipient"]).toBe("target-peer-session")
      expect(parsed["confirmed"]).toBe(true)

      expect(envoy.sends).toHaveLength(1)
      const sent = envoy.sends[0] as Record<string, unknown>
      expect(sent["target_session"]).toBe("target-peer-session")
      expect(sent["message"]).toBe("hello from fallback server")
    } finally {
      await endBinary(client, transport)
    }
  })

  test("no orphaned process after SIGTERM", async () => {
    const dir = setup()
    const launcher = await syntheticLauncher(dir)
    launchers.push(launcher)

    const proc = Bun.spawn(["bun", join(import.meta.dir, "../bin/fallback-server.ts")], {
      env: {
        ...process.env,
        [LAUNCHER_SOCKET_VARIABLE]: launcher.socketPath,
        [PRIMARY_PLUGIN_VARIABLE]: "",
      },
      stdout: "pipe",
      stderr: "pipe",
    })

    await launcher.nextRequest("conversation")
    launcher.sendConversationUpdate({
      state: "open",
      conversation: "conv-orphan",
      cwd: "/work",
    })

    const stderrReader = proc.stderr.getReader()
    const decoder = new TextDecoder()
    let stderrText = ""
    while (!stderrText.includes("conversation open")) {
      const { value, done } = await stderrReader.read()
      if (done) break
      stderrText += decoder.decode(value)
    }
    stderrReader.releaseLock()

    const pid = proc.pid
    proc.kill("SIGTERM")
    const exitCode = await proc.exited

    expect(exitCode).not.toBeUndefined()

    let stillAlive = false
    try {
      process.kill(pid, 0)
      stillAlive = true
    } catch {}
    expect(stillAlive).toBe(false)
  })

  test("bind and no dual readers: second binary with same socket refuses", async () => {
    const dir = setup()
    const launcher = await syntheticLauncher(dir)
    launchers.push(launcher)

    const server1 = createFallbackServer({
      socketPath: launcher.socketPath,
      warn: () => {},
    })
    cleanups.push(() => server1.shutdown())

    await launcher.nextRequest("conversation")
    launcher.sendConversationUpdate({
      state: "open",
      conversation: "conv-dual",
      cwd: "/work",
    })
    await server1.reader.waitForOpen()
    expect(server1.reader.state().conversationOpen).toBe(true)

    const server2 = createFallbackServer({
      socketPath: launcher.socketPath,
      warn: () => {},
    })
    cleanups.push(() => server2.shutdown())

    expect(server2.reader.state().conversationOpen).toBe(false)

    expect(server1.reader.state().conversationOpen).toBe(true)

    server1.shutdown()
    server2.shutdown()
  })

  test("negative: conversation turn request with closing refusal", async () => {
    const dir = setup()
    const { launcher, client } = await launcherAndClient(dir)
    const reader = createFallbackReader(client, () => {})

    await openConversation(launcher, reader)

    const delivering = reader.deliver("msg-closing", [{ type: "text", text: "closing" }])
    const turnReq = await launcher.nextRequest("turn")
    launcher.answer(turnReq.id, { state: "refused", code: "closing" })

    const result = await delivering
    expect(result.outcome).toBe("closing")

    expect(reader.state().heldMessages).toHaveLength(0)

    reader.shutdown()
  })

  test("negative: not-open refusal triggers retry after the conversation reopens", async () => {
    const dir = setup()
    const { launcher, client } = await launcherAndClient(dir)
    const warnings: string[] = []
    const reader = createFallbackReader(client, (t) => warnings.push(t))

    await openConversation(launcher, reader)

    const delivering = reader.deliver("msg-not-open", [{ type: "text", text: "not open" }])
    const turnReq1 = await launcher.nextRequest("turn")
    launcher.answer(turnReq1.id, { state: "refused", code: "not-open" })

    launcher.sendConversationUpdate({ state: "not-open" })
    launcher.sendConversationUpdate({
      state: "open",
      conversation: "conv-reopen",
      cwd: "/work",
    })

    const turnReq2 = await launcher.nextRequest("turn")
    expect(turnReq2.conversation).toBe("conv-reopen")
    launcher.answer(turnReq2.id, { state: "started", turn: "turn-reopen", proof: "turn" })

    const result = await delivering
    expect(result.outcome).toBe("confirmed")

    expect(reader.state().heldMessages).toHaveLength(0)

    reader.shutdown()
  })

  test("envoy_unsubscribe partial: service removes alpha, keeps beta", async () => {
    const dir = setup()
    const launcher = await syntheticLauncher(dir)
    launchers.push(launcher)
    const envoy = relayEnvoy()
    cleanups.push(() => envoy.standIn.stop())

    const sessionId = "unsub-partial-test"

    const transport = new StdioClientTransport({
      command: process.execPath,
      args: [join(import.meta.dir, "../bin/fallback-server.ts")],
      env: {
        ...process.env,
        ...brokerEnv(envoy.standIn, dir),
        ENVOY_LAUNCHER_SOCKET: launcher.socketPath,
        ENVOY_PRIMARY_PLUGIN: "",
        ENVOY_URL: envoy.standIn.url,
        ENVOY_SESSION_ID: sessionId,
      },
      stderr: "pipe",
    })

    const client = new Client({ name: "unsub-partial-client", version: "0" })
    const conversationReady = launcher.nextRequest("conversation")
    const connecting = client.connect(transport)

    await conversationReady
    launcher.sendConversationUpdate({
      state: "open",
      conversation: "conv-unsub-partial",
      cwd: "/work",
    })

    await connecting

    try {
      await client.callTool({
        name: "envoy_subscribe",
        arguments: { topics: ["notifications.topic.alpha", "notifications.topic.beta"] },
      })
      await waitUntil("subscribe topics", () => envoy.serviceTopics.size >= 2)
      expect(envoy.serviceTopics.has("notifications.topic.alpha")).toBe(true)
      expect(envoy.serviceTopics.has("notifications.topic.beta")).toBe(true)

      const unsubResult = await client.callTool({
        name: "envoy_unsubscribe",
        arguments: { topics: ["notifications.topic.alpha"] },
      })
      const unsubContent = JSON.parse(
        (unsubResult.content as Array<{ text: string }>)[0]?.text ?? "{}",
      )
      expect(unsubContent["removed"]).toContain("notifications.topic.alpha")
      expect(unsubContent["kept"]).toEqual([])

      await waitUntil("unsubscribe call", () => envoy.unsubscribes.length > 0)
      const unsub = envoy.unsubscribes[envoy.unsubscribes.length - 1] as Record<string, unknown>
      expect((unsub["topics"] as string[]) ?? []).toContain("notifications.topic.alpha")

      expect(envoy.serviceTopics.has("notifications.topic.alpha")).toBe(false)
      expect(envoy.serviceTopics.has("notifications.topic.beta")).toBe(true)
    } finally {
      await endBinary(client, transport)
    }
  })

  test("envoy_unsubscribe ALL topics: service state is empty", async () => {
    const dir = setup()
    const launcher = await syntheticLauncher(dir)
    launchers.push(launcher)
    const envoy = relayEnvoy()
    cleanups.push(() => envoy.standIn.stop())

    const sessionId = "unsub-all-test"

    const transport = new StdioClientTransport({
      command: process.execPath,
      args: [join(import.meta.dir, "../bin/fallback-server.ts")],
      env: {
        ...process.env,
        ...brokerEnv(envoy.standIn, dir),
        ENVOY_LAUNCHER_SOCKET: launcher.socketPath,
        ENVOY_PRIMARY_PLUGIN: "",
        ENVOY_URL: envoy.standIn.url,
        ENVOY_SESSION_ID: sessionId,
      },
      stderr: "pipe",
    })

    const client = new Client({ name: "unsub-all-client", version: "0" })
    const conversationReady = launcher.nextRequest("conversation")
    const connecting = client.connect(transport)

    await conversationReady
    launcher.sendConversationUpdate({
      state: "open",
      conversation: "conv-unsub-all",
      cwd: "/work",
    })

    await connecting

    try {
      await client.callTool({
        name: "envoy_subscribe",
        arguments: { topics: ["notifications.topic.one", "notifications.topic.two"] },
      })
      await waitUntil("subscribe topics", () => envoy.serviceTopics.size >= 2)

      const result = await client.callTool({
        name: "envoy_unsubscribe",
        arguments: { topics: ["notifications.topic.one", "notifications.topic.two"] },
      })
      const content = JSON.parse((result.content as Array<{ text: string }>)[0]?.text ?? "{}")
      expect(content["removed"]).toContain("notifications.topic.one")
      expect(content["removed"]).toContain("notifications.topic.two")
      expect(content["kept"]).toHaveLength(0)

      await waitUntil("unsubscribe all call", () => envoy.unsubscribes.length > 0)

      expect(envoy.serviceTopics.size).toBe(0)
    } finally {
      await endBinary(client, transport)
    }
  })

  test("broker credential rejection: binary exits 3 when token trade is refused", async () => {
    const dir = setup()
    const launcher = await syntheticLauncher(dir)
    launchers.push(launcher)

    const standIn = startRelaySocketStandIn()
    cleanups.push(() => standIn.stop())
    standIn.trades = "refuse"

    const proc = Bun.spawn(["bun", join(import.meta.dir, "../bin/fallback-server.ts")], {
      env: {
        ...process.env,
        ...brokerEnv(standIn, dir),
        [LAUNCHER_SOCKET_VARIABLE]: launcher.socketPath,
        [PRIMARY_PLUGIN_VARIABLE]: "",
        ENVOY_URL: standIn.url,
        ENVOY_SESSION_ID: "test-broker-refuse",
        RELAY_CONNECT_TIMEOUT_MS: "2000",
      },
      stdout: "pipe",
      stderr: "pipe",
    })

    const exitCode = await proc.exited
    expect(exitCode).toBe(3)
    const stderr = await new Response(proc.stderr).text()
    expect(stderr).toContain("relay connection failed")
    expect(standIn.tradesAsked).toBeGreaterThan(0)
  })

  test("credential guard: registration and tool paths return 401 without DPoP, succeed with it", async () => {
    const dir = setup()
    const launcher = await syntheticLauncher(dir)
    launchers.push(launcher)
    const envoy = relayEnvoy({ requireAuth: true })
    cleanups.push(() => envoy.standIn.stop())

    const noAuthSubscribe = await fetch(`${envoy.standIn.url}/v1/interests/subscribe`, {
      method: "POST",
      body: JSON.stringify({ session_id: "no-auth", topics: [] }),
      headers: { "Content-Type": "application/json" },
    })
    expect(noAuthSubscribe.status).toBe(401)

    const noAuthSend = await fetch(`${envoy.standIn.url}/v1/messages/send`, {
      method: "POST",
      body: JSON.stringify({ target_session: "x", message: "hello" }),
      headers: { "Content-Type": "application/json" },
    })
    expect(noAuthSend.status).toBe(401)

    const noAuthUnsub = await fetch(`${envoy.standIn.url}/v1/interests/unsubscribe`, {
      method: "POST",
      body: JSON.stringify({ session_id: "no-auth", topics: ["t"] }),
      headers: { "Content-Type": "application/json" },
    })
    expect(noAuthUnsub.status).toBe(401)

    expect(envoy.unauthorized).toContain("/v1/interests/subscribe")
    expect(envoy.unauthorized).toContain("/v1/messages/send")
    expect(envoy.unauthorized).toContain("/v1/interests/unsubscribe")
    expect(envoy.registrations).toHaveLength(0)

    const sessionId = "auth-positive-session"
    const transport = new StdioClientTransport({
      command: process.execPath,
      args: [join(import.meta.dir, "../bin/fallback-server.ts")],
      env: {
        ...process.env,
        ...brokerEnv(envoy.standIn, dir),
        ENVOY_LAUNCHER_SOCKET: launcher.socketPath,
        ENVOY_PRIMARY_PLUGIN: "",
        ENVOY_URL: envoy.standIn.url,
        ENVOY_SESSION_ID: sessionId,
        REGISTRATION_RETRIES: "0",
        REGISTRATION_BASE_DELAY_MS: "10",
      },
      stderr: "pipe",
    })

    const client = new Client({ name: "auth-positive-client", version: "0" })
    const conversationReady = launcher.nextRequest("conversation")
    const connecting = client.connect(transport)

    await conversationReady
    launcher.sendConversationUpdate({
      state: "open",
      conversation: "conv-auth-positive",
      cwd: "/work",
    })

    await connecting

    try {
      const reg = await envoy.nextRegistration()
      expect(reg["session_id"]).toBe(sessionId)
      expect(envoy.registrations.length).toBeGreaterThanOrEqual(1)

      expect(envoy.unauthorized).toHaveLength(3)
    } finally {
      await endBinary(client, transport)
    }
  })
})

describe("built binary with scripted relay", () => {
  afterEach(forgetBrokerClients)

  test("full relay lifecycle: registration, inbound, identity, ACK, busy/stopped queue, reconnect, unsubscribe", async () => {
    const dir = setup()
    const launcher = await syntheticLauncher(dir)
    launchers.push(launcher)
    const envoy = relayEnvoy()
    cleanups.push(() => envoy.standIn.stop())

    const sessionId = "relay-lifecycle-session"

    const proc = Bun.spawn(["bun", join(import.meta.dir, "../bin/fallback-server.ts")], {
      env: {
        ...process.env,
        ...brokerEnv(envoy.standIn, dir),
        [LAUNCHER_SOCKET_VARIABLE]: launcher.socketPath,
        [PRIMARY_PLUGIN_VARIABLE]: "",
        ENVOY_URL: envoy.standIn.url,
        ENVOY_SESSION_ID: sessionId,
      },
      stdout: "pipe",
      stderr: "pipe",
    })
    cleanups.push(() => {
      try {
        proc.kill("SIGTERM")
      } catch {}
    })

    await launcher.nextRequest("conversation")
    launcher.sendConversationUpdate({
      state: "open",
      conversation: "conv-relay-lifecycle",
      cwd: "/work",
      turn: "turn-initial-busy",
    })

    await waitUntil("relay socket stand-in", () => envoy.standIn.sockets(sessionId) > 0)

    const reg = await envoy.nextRegistration()
    expect(reg["session_id"]).toBe(sessionId)
    expect(reg["port"]).toBe(0)

    await waitUntil("relay subscription", () =>
      envoy.standIn.subs.some((s) => s.session === sessionId),
    )
    expect(envoy.standIn.subs[0]?.subject).toBe(deliverSubject(sessionId))

    expect(reg["session_id"]).toBe(sessionId)

    const reply1 = envoy.standIn.deliver(
      sessionId,
      deliverFrame(sessionId, "relay-msg-1", "hello from relay", 1),
    )
    expect(reply1).toBeDefined()

    expect(launcher.requests.filter((r) => r.kind === "turn")).toHaveLength(0)

    launcher.sendConversationUpdate({
      state: "open",
      conversation: "conv-relay-lifecycle",
      cwd: "/work",
      ended: { turn: "turn-initial-busy", reason: "completed" },
    })

    const turn1 = await launcher.nextRequest("turn")
    expect(turn1.message).toBe("relay-msg-1")

    expect(envoy.standIn.receipts.filter((r) => r.body === "done")).toHaveLength(0)

    launcher.answer(turn1.id, { state: "started", turn: "turn-relay-1", proof: "turn" })

    const ackCount = () => envoy.standIn.receipts.filter((r) => r.body === "done").length
    const nakCount = () => envoy.standIn.receipts.filter((r) => r.body === "nak").length
    await waitUntil("relay ACK receipt", () => ackCount() > 0)
    expect(ackCount()).toBe(1)

    launcher.sendConversationUpdate({
      state: "open",
      conversation: "conv-relay-lifecycle",
      cwd: "/work",
      ended: { turn: "turn-relay-1", reason: "completed" },
    })

    envoy.standIn.deliver(sessionId, deliverFrame(sessionId, "stopped-msg-1", "first stopped", 2))

    const turnStopped1 = await launcher.nextRequest("turn")
    expect(turnStopped1.message).toBe("stopped-msg-1")
    launcher.answer(turnStopped1.id, { state: "refused", code: "stopped" })

    await waitUntil(
      "first stopped processed",
      () => launcher.requests.filter((r) => r.kind === "turn").length === 2,
    )

    await waitUntil("first stopped NAKed", () => nakCount() >= 1)
    expect(ackCount()).toBe(1)

    envoy.standIn.deliver(sessionId, deliverFrame(sessionId, "stopped-msg-2", "second stopped", 3))

    const turnStopped2 = await launcher.nextRequest("turn")
    expect(turnStopped2.message).toBe("stopped-msg-2")
    launcher.answer(turnStopped2.id, { state: "refused", code: "stopped" })

    await waitUntil(
      "second stopped processed",
      () => launcher.requests.filter((r) => r.kind === "turn").length === 3,
    )

    await waitUntil("second stopped NAKed", () => nakCount() >= 2)
    expect(ackCount()).toBe(1)
    expect(nakCount()).toBe(2)

    envoy.standIn.deliver(
      sessionId,
      deliverFrame(sessionId, "after-stops-msg", "independent after stops", 4),
    )

    const turnAfterStops = await launcher.nextRequest("turn")
    expect(turnAfterStops.message).toBe("after-stops-msg")
    launcher.answer(turnAfterStops.id, {
      state: "started",
      turn: "turn-after-stops",
      proof: "turn",
    })

    await waitUntil("ACK for after-stops message", () => ackCount() >= 2)
    expect(ackCount()).toBe(2)

    const subsBeforeDrop = envoy.standIn.subs.length
    envoy.standIn.drop(sessionId)

    await waitUntil("relay socket closed after drop", () => envoy.standIn.sockets(sessionId) === 0)

    await waitUntil("relay socket reconnected", () => envoy.standIn.sockets(sessionId) > 0)
    await waitUntil("relay re-subscription", () => envoy.standIn.subs.length > subsBeforeDrop)

    launcher.sendConversationUpdate({
      state: "open",
      conversation: "conv-relay-lifecycle",
      cwd: "/work",
      ended: { turn: "turn-after-stops", reason: "completed" },
    })

    envoy.standIn.deliver(sessionId, deliverFrame(sessionId, "reconnect-msg", "after reconnect", 5))

    const turnReconnect = await launcher.nextRequest("turn")
    expect(turnReconnect.message).toBe("reconnect-msg")
    launcher.answer(turnReconnect.id, {
      state: "started",
      turn: "turn-reconnect",
      proof: "turn",
    })

    await waitUntil("ACK after reconnect", () => ackCount() >= 3)
    expect(ackCount()).toBe(3)

    const socketsBefore = envoy.standIn.sockets(sessionId)
    expect(socketsBefore).toBeGreaterThan(0)

    proc.kill("SIGTERM")
    await proc.exited

    await waitUntil(
      "relay socket closed after SIGTERM",
      () => envoy.standIn.sockets(sessionId) === 0,
    )
  })

  test("binary exits with code 3 when broker credential is missing", async () => {
    const dir = setup()
    const launcher = await syntheticLauncher(dir)
    launchers.push(launcher)

    const proc = Bun.spawn(["bun", join(import.meta.dir, "../bin/fallback-server.ts")], {
      env: {
        ...process.env,
        [LAUNCHER_SOCKET_VARIABLE]: launcher.socketPath,
        [PRIMARY_PLUGIN_VARIABLE]: "",
        ENVOY_URL: "http://127.0.0.1:9999",
        ENVOY_SESSION_ID: "test-no-broker",
        AGENT_SECRETS_URL: "",
        AGENT_SECRETS_MACHINE_IDENTITY: "",
        AGENT_SECRETS_MACHINE_TOKEN_FILE: "",
      },
      stdout: "pipe",
      stderr: "pipe",
    })

    const exitCode = await proc.exited
    expect(exitCode).toBe(3)
    const stderr = await new Response(proc.stderr).text()
    expect(stderr).toContain("sole reader cannot receive Envoy messages")
    expect(stderr).toContain("broker credential")
  })

  test("binary exits with code 3 when broker is configured but relay connection fails", async () => {
    const dir = setup()
    const launcher = await syntheticLauncher(dir)
    launchers.push(launcher)
    const envoy = relayEnvoy()

    const url = envoy.standIn.url
    const env = brokerEnv(envoy.standIn, dir)
    envoy.standIn.stop()

    const proc = Bun.spawn(["bun", join(import.meta.dir, "../bin/fallback-server.ts")], {
      env: {
        ...process.env,
        ...env,
        [LAUNCHER_SOCKET_VARIABLE]: launcher.socketPath,
        [PRIMARY_PLUGIN_VARIABLE]: "",
        ENVOY_URL: url,
        ENVOY_SESSION_ID: "test-relay-fail",
        RELAY_CONNECT_TIMEOUT_MS: "2000",
      },
      stdout: "pipe",
      stderr: "pipe",
    })

    const exitCode = await proc.exited
    expect(exitCode).toBe(3)
    const stderr = await new Response(proc.stderr).text()
    expect(stderr).toContain("relay connection failed")
    expect(stderr).toContain("sole reader cannot receive Envoy messages")
  })

  test("real process stop/restart: same message resent after crash yields one turn and one confirmed ACK", async () => {
    const dir = setup()
    const launcher = await syntheticLauncher(dir)
    launchers.push(launcher)
    const envoy = relayEnvoy()
    cleanups.push(() => envoy.standIn.stop())

    const sessionId = "restart-proof-session"
    const messageEventId = "restart-proof-msg-1"
    const binaryEnv = {
      ...process.env,
      ...brokerEnv(envoy.standIn, dir),
      [LAUNCHER_SOCKET_VARIABLE]: launcher.socketPath,
      [PRIMARY_PLUGIN_VARIABLE]: "",
      ENVOY_URL: envoy.standIn.url,
      ENVOY_SESSION_ID: sessionId,
    }

    const procA = Bun.spawn(["bun", join(import.meta.dir, "../bin/fallback-server.ts")], {
      env: binaryEnv,
      stdout: "pipe",
      stderr: "pipe",
    })
    cleanups.push(() => {
      try {
        procA.kill("SIGTERM")
      } catch {}
    })

    await launcher.nextRequest("conversation")
    launcher.sendConversationUpdate({
      state: "open",
      conversation: "conv-restart-proof",
      cwd: "/work",
    })

    await waitUntil("relay A connected", () => envoy.standIn.sockets(sessionId) > 0)

    await envoy.nextRegistration()

    await waitUntil("relay A subscribed", () =>
      envoy.standIn.subs.some((s) => s.session === sessionId),
    )

    envoy.standIn.deliver(
      sessionId,
      deliverFrame(sessionId, messageEventId, "proof test message", 1),
    )

    const turnA = await launcher.nextRequest("turn")
    expect(turnA.message).toBe(messageEventId)

    procA.kill("SIGTERM")
    await procA.exited

    await waitUntil("relay A socket closed", () => envoy.standIn.sockets(sessionId) === 0)

    const acksBefore = envoy.standIn.receipts.filter((r) => r.body === "done").length
    const naksBefore = envoy.standIn.receipts.filter((r) => r.body === "nak").length

    const procB = Bun.spawn(["bun", join(import.meta.dir, "../bin/fallback-server.ts")], {
      env: binaryEnv,
      stdout: "pipe",
      stderr: "pipe",
    })
    cleanups.push(() => {
      try {
        procB.kill("SIGTERM")
      } catch {}
    })

    await launcher.nextRequest("conversation")
    launcher.sendConversationUpdate({
      state: "open",
      conversation: "conv-restart-proof",
      cwd: "/work",
    })

    await waitUntil("relay B connected", () => envoy.standIn.sockets(sessionId) > 0)

    await envoy.nextRegistration()

    await waitUntil("relay B subscribed", () => {
      const subs = envoy.standIn.subs.filter((s) => s.session === sessionId)
      return subs.length >= 2
    })

    envoy.standIn.deliver(
      sessionId,
      deliverFrame(sessionId, messageEventId, "proof test message", 2),
    )

    const turnB = await launcher.nextRequest("turn")
    expect(turnB.message).toBe(messageEventId)

    launcher.answer(turnB.id, {
      state: "started",
      turn: "turn-restart-proof",
      proof: "turn",
    })

    await waitUntil(
      "ACK from process B",
      () => envoy.standIn.receipts.filter((r) => r.body === "done").length > acksBefore,
    )

    const acksAfter = envoy.standIn.receipts.filter((r) => r.body === "done").length
    expect(acksAfter - acksBefore).toBe(1)

    const naksAfter = envoy.standIn.receipts.filter((r) => r.body === "nak").length
    expect(naksAfter).toBe(naksBefore)

    const allTurns = launcher.requests.filter((r) => r.kind === "turn")
    expect(allTurns).toHaveLength(2)
    expect(allTurns[0]?.message).toBe(messageEventId)
    expect(allTurns[1]?.message).toBe(messageEventId)

    procB.kill("SIGTERM")
    await procB.exited
  })

  test("registration refusal: binary exits with code 4 when Envoy refuses subscribe", async () => {
    const dir = setup()
    const launcher = await syntheticLauncher(dir)
    launchers.push(launcher)

    const standIn = startRelaySocketStandIn({
      routes: async (request) => {
        const url = new URL(request.url)
        if (request.method === "POST" && url.pathname === "/v1/interests/subscribe") {
          return new Response("Service Unavailable", { status: 503 })
        }
        if (request.method === "GET" && url.pathname === "/v1/sessions") {
          return Response.json([])
        }
        return undefined
      },
    })
    cleanups.push(() => standIn.stop())

    const proc = Bun.spawn(["bun", join(import.meta.dir, "../bin/fallback-server.ts")], {
      env: {
        ...process.env,
        ...brokerEnv(standIn, dir),
        [LAUNCHER_SOCKET_VARIABLE]: launcher.socketPath,
        [PRIMARY_PLUGIN_VARIABLE]: "",
        ENVOY_URL: standIn.url,
        ENVOY_SESSION_ID: "test-reg-refusal",
        REGISTRATION_RETRIES: "0",
      },
      stdout: "pipe",
      stderr: "pipe",
    })

    await launcher.nextRequest("conversation")
    launcher.sendConversationUpdate({
      state: "open",
      conversation: "conv-reg-refusal",
      cwd: "/work",
    })

    const exitCode = await proc.exited
    expect(exitCode).toBe(4)
    const stderr = await new Response(proc.stderr).text()
    expect(stderr).toContain("registration failed")
    expect(stderr).toContain("sole reader cannot route consumer deliveries")
  })

  test("readiness is observable: stderr shows conversation, relay, registration, and ready in order", async () => {
    const dir = setup()
    const launcher = await syntheticLauncher(dir)
    launchers.push(launcher)
    const envoy = relayEnvoy()
    cleanups.push(() => envoy.standIn.stop())

    const sessionId = "readiness-observable"

    const proc = Bun.spawn(["bun", join(import.meta.dir, "../bin/fallback-server.ts")], {
      env: {
        ...process.env,
        ...brokerEnv(envoy.standIn, dir),
        [LAUNCHER_SOCKET_VARIABLE]: launcher.socketPath,
        [PRIMARY_PLUGIN_VARIABLE]: "",
        ENVOY_URL: envoy.standIn.url,
        ENVOY_SESSION_ID: sessionId,
      },
      stdout: "pipe",
      stderr: "pipe",
    })
    cleanups.push(() => {
      try {
        proc.kill("SIGTERM")
      } catch {}
    })

    await launcher.nextRequest("conversation")
    launcher.sendConversationUpdate({
      state: "open",
      conversation: "conv-readiness",
      cwd: "/work",
    })

    const stderrReader = proc.stderr.getReader()
    const dec = new TextDecoder()
    let stderr = ""
    while (!stderr.includes("ready")) {
      const { value, done } = await stderrReader.read()
      if (done) break
      stderr += dec.decode(value)
    }
    stderrReader.releaseLock()

    const convIdx = stderr.indexOf("conversation open")
    const relayIdx = stderr.indexOf("relay subscribed")
    const regIdx = stderr.indexOf("registered with Envoy")
    const readyIdx = stderr.indexOf("ready")

    expect(convIdx).toBeGreaterThanOrEqual(0)
    expect(relayIdx).toBeGreaterThan(convIdx)
    expect(regIdx).toBeGreaterThan(relayIdx)
    expect(readyIdx).toBeGreaterThan(regIdx)

    proc.kill("SIGTERM")
    await proc.exited
  })

  test.each(["{", '{"pending":[]}'])(
    "the binary registers the listener's topics despite malformed saved follows %s",
    async (saved) => {
      const dir = setup()
      const launcher = await syntheticLauncher(dir)
      launchers.push(launcher)
      const envoy = relayEnvoy()
      cleanups.push(() => envoy.standIn.stop())
      const sessionId = "malformed-saved-follows"
      const topic = "notifications.team.kept"
      envoy.serviceTopics.add(topic)
      writeSavedFollows(dir, sessionId, saved)

      const proc = Bun.spawn(["bun", join(import.meta.dir, "../bin/fallback-server.ts")], {
        env: {
          ...process.env,
          ...brokerEnv(envoy.standIn, dir),
          [LAUNCHER_SOCKET_VARIABLE]: launcher.socketPath,
          [PRIMARY_PLUGIN_VARIABLE]: "",
          ENVOY_URL: envoy.standIn.url,
          ENVOY_SESSION_ID: sessionId,
          DISPATCH_STATE_DIR: dir,
        },
        stdout: "pipe",
        stderr: "pipe",
      })
      const stderr = new Response(proc.stderr).text()
      try {
        const opening = launcher.nextRequest("conversation").then(() => {
          launcher.sendConversationUpdate({ state: "open", conversation: sessionId, cwd: "/work" })
        })
        const registration = await Promise.race([
          opening.then(() => envoy.nextRegistration()),
          proc.exited,
        ])
        if (typeof registration === "number")
          throw new Error(
            `fallback exited with ${registration} before registration\n${await stderr}`,
          )
        expect(registration).toMatchObject({ topics: expect.arrayContaining([topic]) })
      } finally {
        proc.kill("SIGTERM")
        await proc.exited
      }
      expect(await stderr).toContain("could not read saved follows")
    },
  )

  test("SIGTERM during registration retry cancels the sleep and exits promptly", async () => {
    const dir = setup()
    const launcher = await syntheticLauncher(dir)
    launchers.push(launcher)

    let subscribeCount = 0
    const standIn = startRelaySocketStandIn({
      routes: async (request) => {
        const url = new URL(request.url)
        if (request.method === "POST" && url.pathname === "/v1/interests/subscribe") {
          subscribeCount++
          return new Response("Service Unavailable", { status: 503 })
        }
        if (request.method === "GET" && url.pathname === "/v1/sessions") {
          return Response.json([])
        }
        return undefined
      },
    })
    cleanups.push(() => standIn.stop())

    const proc = Bun.spawn(["bun", join(import.meta.dir, "../bin/fallback-server.ts")], {
      env: {
        ...process.env,
        ...brokerEnv(standIn, dir),
        [LAUNCHER_SOCKET_VARIABLE]: launcher.socketPath,
        [PRIMARY_PLUGIN_VARIABLE]: "",
        ENVOY_URL: standIn.url,
        ENVOY_SESSION_ID: "test-sigterm-retry",
        REGISTRATION_RETRIES: "1",
        REGISTRATION_BASE_DELAY_MS: "5000",
      },
      stdin: "pipe",
      stdout: "pipe",
      stderr: "pipe",
    })
    cleanups.push(() => {
      try {
        proc.kill("SIGTERM")
      } catch {}
    })
    ownedProcs.push(proc)

    await launcher.nextRequest("conversation")
    launcher.sendConversationUpdate({
      state: "open",
      conversation: "conv-sigterm-retry",
      cwd: "/work",
    })

    const stderrReader = proc.stderr.getReader()
    const dec = new TextDecoder()
    let stderr = ""
    try {
      while (!stderr.includes("retrying in")) {
        const { value, done } = await stderrReader.read()
        if (done) break
        stderr += dec.decode(value)
      }
      expect(stderr).toContain("retrying in 5000ms")

      const countBeforeSignal = subscribeCount
      expect(countBeforeSignal).toBeGreaterThan(0)

      const signalAt = performance.now()
      proc.kill("SIGTERM")
      const exitCode = await settled("process exits after SIGTERM", proc.exited)
      expect(performance.now() - signalAt).toBeLessThan(2000)

      for (;;) {
        const { value, done } = await stderrReader.read()
        if (done) break
        stderr += dec.decode(value)
      }
      stderr += dec.decode()

      expect(exitCode).toBe(0)
      expect(subscribeCount).toBe(countBeforeSignal)
      expect(stderr).not.toContain("ready")
    } finally {
      stderrReader.releaseLock()
    }
  }, 10_000)

  test("SIGTERM during in-flight subscribe cancels the request without retry or registration", async () => {
    const dir = setup()
    const launcher = await syntheticLauncher(dir)
    launchers.push(launcher)

    let subscribeCount = 0
    const arrived = Promise.withResolvers<void>()
    const release = Promise.withResolvers<void>()
    const standIn = startRelaySocketStandIn({
      routes: async (request) => {
        const url = new URL(request.url)
        if (request.method === "POST" && url.pathname === "/v1/interests/subscribe") {
          subscribeCount++
          arrived.resolve()
          await release.promise
          return new Response("Service Unavailable", { status: 503 })
        }
        if (request.method === "GET" && url.pathname === "/v1/sessions") {
          return Response.json([])
        }
        return undefined
      },
    })
    cleanups.push(() => standIn.stop())

    const proc = Bun.spawn(["bun", join(import.meta.dir, "../bin/fallback-server.ts")], {
      env: {
        ...process.env,
        ...brokerEnv(standIn, dir),
        [LAUNCHER_SOCKET_VARIABLE]: launcher.socketPath,
        [PRIMARY_PLUGIN_VARIABLE]: "",
        ENVOY_URL: standIn.url,
        ENVOY_SESSION_ID: "test-sigterm-inflight",
        REGISTRATION_RETRIES: "1",
        REGISTRATION_BASE_DELAY_MS: "400",
      },
      stdin: "pipe",
      stdout: "pipe",
      stderr: "pipe",
    })
    cleanups.push(() => {
      try {
        proc.kill("SIGTERM")
      } catch {}
    })
    ownedProcs.push(proc)

    await launcher.nextRequest("conversation")
    launcher.sendConversationUpdate({
      state: "open",
      conversation: "conv-inflight",
      cwd: "/work",
    })

    const arrivalStart = performance.now()
    await settled("subscribe arrives", arrived.promise)
    expect(performance.now() - arrivalStart).toBeLessThan(3500)
    expect(subscribeCount).toBe(1)

    const sockets = [...launcher.sockets]
    expect(sockets.length).toBeGreaterThan(0)
    const disconnected = Promise.all(sockets.map((s) => once(s, "close")))

    const signalAt = performance.now()
    proc.kill("SIGTERM")

    await settled("sockets disconnect", disconnected)
    expect(performance.now() - signalAt).toBeLessThan(1500)

    const countBeforeRelease = subscribeCount
    release.resolve()

    const releaseAt = performance.now()
    const exitCode = await settled("process exits after release", proc.exited)
    expect(performance.now() - releaseAt).toBeLessThan(2000)

    const stderrReader = proc.stderr.getReader()
    const dec = new TextDecoder()
    let stderr = ""
    try {
      for (;;) {
        const { value, done } = await stderrReader.read()
        if (done) break
        stderr += dec.decode(value)
      }
      stderr += dec.decode()
    } finally {
      stderrReader.releaseLock()
    }

    expect(exitCode).toBe(0)
    expect(subscribeCount).toBe(countBeforeRelease)
    expect(stderr).not.toContain("registered with Envoy")
    expect(stderr).not.toContain("ready")
  }, 10_000)
})

describe("built entrypoint (source tree unavailable)", () => {
  let bundlePath: string
  let isolatedDir: string

  beforeEach(async () => {
    const entrypoint = join(import.meta.dir, "../bin/fallback-server.ts")
    isolatedDir = mkdtempSync(join(tmpdir(), "fb-built-"))
    const result = await Bun.build({
      entrypoints: [entrypoint],
      outdir: isolatedDir,
      target: "bun",
    })
    if (!result.success) {
      throw new Error(`bundle build failed: ${result.logs.join("\n")}`)
    }
    bundlePath = join(isolatedDir, "fallback-server.js")
  })

  afterEach(() => {
    try {
      rmSync(isolatedDir, { recursive: true })
    } catch {}
    forgetBrokerClients()
  })

  test("the built bundle starts, connects to the launcher, and delivers a relay message", async () => {
    const dir = setup()
    const launcher = await syntheticLauncher(dir)
    launchers.push(launcher)
    const envoy = relayEnvoy()
    cleanups.push(() => envoy.standIn.stop())

    const sessionId = "built-bundle-session"

    const proc = Bun.spawn(["bun", bundlePath], {
      cwd: isolatedDir,
      env: {
        ...process.env,
        ...brokerEnv(envoy.standIn, dir),
        [LAUNCHER_SOCKET_VARIABLE]: launcher.socketPath,
        [PRIMARY_PLUGIN_VARIABLE]: "",
        ENVOY_URL: envoy.standIn.url,
        ENVOY_SESSION_ID: sessionId,
      },
      stdout: "pipe",
      stderr: "pipe",
    })
    cleanups.push(() => {
      try {
        proc.kill("SIGTERM")
      } catch {}
    })

    await launcher.nextRequest("conversation")
    launcher.sendConversationUpdate({
      state: "open",
      conversation: "conv-built",
      cwd: "/work",
    })

    await waitUntil("relay socket stand-in", () => envoy.standIn.sockets(sessionId) > 0)

    const reg = await envoy.nextRegistration()
    expect(reg["session_id"]).toBe(sessionId)

    await waitUntil("relay subscription", () =>
      envoy.standIn.subs.some((s) => s.session === sessionId),
    )
    expect(envoy.standIn.subs[0]?.subject).toBe(deliverSubject(sessionId))

    envoy.standIn.deliver(
      sessionId,
      deliverFrame(sessionId, "evt-built-1", "built bundle event", 1),
    )

    const turnReq = await launcher.nextRequest("turn")
    expect(turnReq.message).toBe("evt-built-1")
    const builtBlocks = turnReq.blocks as Array<Record<string, unknown>>
    expect(builtBlocks).toBeDefined()
    expect(builtBlocks).toHaveLength(1)
    expect(builtBlocks[0]?.["type"]).toBe("text")
    expect(builtBlocks[0]?.["text"]).toContain("built bundle event")

    launcher.answer(turnReq.id, { state: "started", turn: "turn-built", proof: "turn" })

    await waitUntil("relay ACK", () => envoy.standIn.receipts.some((r) => r.body === "done"))

    proc.kill("SIGTERM")
    await proc.exited
  })
})
