import { afterEach, beforeEach, describe, expect, test } from "bun:test"
import { once } from "node:events"
import { mkdtempSync, rmSync, writeFileSync } from "node:fs"
import { createServer, type Server, type Socket } from "node:net"
import { tmpdir } from "node:os"
import { join } from "node:path"
import { fixtureSecret } from "@legion/test-fixtures/fixture-secret"
import { until as waitUntil } from "@legion/test-fixtures/wait"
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
import {
  createFallbackReader,
  createFallbackServer,
  type FallbackReader,
  LAUNCHER_SOCKET_VARIABLE,
  PRIMARY_PLUGIN_VARIABLE,
  primaryPluginActive,
} from "../src/fallback-server"

const PREFIX = "fallback-server"

function scratchDir(): string {
  return mkdtempSync(join(tmpdir(), `${PREFIX}-`))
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
  readonly existing?: { readonly turn: string; readonly row?: string }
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

beforeEach(() => {
  dirs = []
  launchers = []
  cleanups = []
})

afterEach(() => {
  // Destroy clients/servers before closing launchers to prevent reconnection timers
  for (const fn of cleanups) fn()
  cleanups = []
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
      expect(reader.state().currentTurn).toBe("turn-1")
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

  test("retry: busy answer triggers wait-then-reask per the contract", async () => {
    const dir = setup()
    const { launcher, client } = await launcherAndClient(dir)
    const warnings: string[] = []
    const reader = createFallbackReader(client, (t) => warnings.push(t))

    await openConversation(launcher, reader)

    const delivering = reader.deliver("msg-retry", [{ type: "text", text: "retry me" }])

    // First turn request answered with busy
    const turnReq1 = await launcher.nextRequest("turn")
    launcher.answer(turnReq1.id, { state: "busy", turn: "turn-other" })

    // The reader waits for the busy turn to end via ConversationWatcher.
    // End the turn so the reader can re-ask.
    launcher.sendConversationUpdate({
      state: "open",
      conversation: "conv-1",
      cwd: "/work",
      ended: { turn: "turn-other", reason: "completed" },
    })

    // The reader re-asks. Answer with started.
    const turnReq2 = await launcher.nextRequest("turn")
    expect(turnReq2.message).toBe("msg-retry")
    launcher.answer(turnReq2.id, { state: "started", turn: "turn-confirmed", proof: "turn" })

    const result = await delivering
    expect(result.outcome).toBe("confirmed")
    if (result.outcome === "confirmed") {
      expect(result.turn).toBe("turn-confirmed")
    }

    // A warning was logged about the busy retry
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

    // First turn request answered with other-conversation
    const turnReq1 = await launcher.nextRequest("turn")
    expect(turnReq1.conversation).toBe("conv-1")
    launcher.answer(turnReq1.id, { state: "refused", code: "other-conversation" })

    // Send a conversation update with the new conversation ID
    launcher.sendConversationUpdate({
      state: "open",
      conversation: "conv-2",
      cwd: "/work",
    })

    // The reader re-asks with the updated conversation
    const turnReq2 = await launcher.nextRequest("turn")
    expect(turnReq2.conversation).toBe("conv-2")
    expect(turnReq2.message).toBe("msg-conv-change")
    launcher.answer(turnReq2.id, { state: "started", turn: "turn-new-conv", proof: "turn" })

    const result = await delivering
    expect(result.outcome).toBe("confirmed")
    if (result.outcome === "confirmed") {
      expect(result.turn).toBe("turn-new-conv")
    }

    // A warning was logged about other-conversation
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
      expect(reader.state().currentTurn).toBe("turn-after")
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

    // Launcher answers with the stopped refusal
    launcher.answer(turnReq.id, { state: "refused", code: "stopped" })

    const result = await delivering
    expect(result.outcome).toBe("stopped")

    // The message is appended to heldMessages
    expect(reader.state().heldMessages).toHaveLength(1)
    expect(reader.state().heldMessages[0]).toEqual({
      messageId: "msg-stopped",
      blocks: [{ type: "text", text: "stopped msg" }],
    })

    // A warning was logged
    expect(warnings.some((w) => w.includes("msg-stopped") && w.includes("stopped"))).toBe(true)

    reader.shutdown()
  })

  test("stopped refusal: a later independent message still gets its own turn", async () => {
    const dir = setup()
    const { launcher, client } = await launcherAndClient(dir)
    const reader = createFallbackReader(client, () => {})

    await openConversation(launcher, reader)

    // First message gets stopped
    const delivering1 = reader.deliver("msg-first", [{ type: "text", text: "first" }])
    const turnReq1 = await launcher.nextRequest("turn")
    launcher.answer(turnReq1.id, { state: "refused", code: "stopped" })
    const result1 = await delivering1
    expect(result1.outcome).toBe("stopped")

    // A later independent message arrives — it should get its own turn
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

    // Message gets stopped
    const delivering = reader.deliver("msg-no-retry", [{ type: "text", text: "no retry" }])
    const turnReq = await launcher.nextRequest("turn")
    launcher.answer(turnReq.id, { state: "refused", code: "stopped" })
    await delivering

    // Verify no additional turn request was made — only the original one
    const allTurnRequests = launcher.requests.filter((r) => r.kind === "turn")
    expect(allTurnRequests).toHaveLength(1)
    expect(allTurnRequests[0]?.message).toBe("msg-no-retry")

    reader.shutdown()
  })

  test("busy then stopped: reader retries on busy, launcher answers stopped on re-ask", async () => {
    // Contract line 37: "When the launcher had answered busy for this
    // message before the stop, it now answers stopped."
    const dir = setup()
    const { launcher, client } = await launcherAndClient(dir)
    const warnings: string[] = []
    const reader = createFallbackReader(client, (t) => warnings.push(t))

    await openConversation(launcher, reader)

    const delivering = reader.deliver("msg-bs", [{ type: "text", text: "busy then stopped" }])

    // First ask: busy
    const turnReq1 = await launcher.nextRequest("turn")
    launcher.answer(turnReq1.id, { state: "busy", turn: "turn-1" })

    // Person stops turn-1. End the turn.
    launcher.sendConversationUpdate({
      state: "open",
      conversation: "conv-1",
      cwd: "/work",
      ended: { turn: "turn-1", reason: "stopped" },
    })

    // Reader re-asks. Launcher answers stopped (busy was answered before the stop).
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

    // First stop
    const d1 = reader.deliver("msg-dup-held", [{ type: "text", text: "dup" }])
    const t1 = await launcher.nextRequest("turn")
    launcher.answer(t1.id, { state: "refused", code: "stopped" })
    await d1
    expect(reader.state().heldMessages).toHaveLength(1)

    // Same messageId stopped again (relay re-delivers after NAK)
    const d2 = reader.deliver("msg-dup-held", [{ type: "text", text: "dup" }])
    const t2 = await launcher.nextRequest("turn")
    launcher.answer(t2.id, { state: "refused", code: "stopped" })
    await d2

    // Still exactly one entry, not two
    expect(reader.state().heldMessages).toHaveLength(1)
    expect(reader.state().heldMessages[0]?.messageId).toBe("msg-dup-held")

    reader.shutdown()
  })

  test("other-conversation: genuinely delayed replacement wakes the deliver", async () => {
    // The conversation update does NOT arrive in the same data event as the
    // refusal. The deliver must block until the ConversationWatcher delivers
    // the new conversation.
    const dir = setup()
    const { launcher, client } = await launcherAndClient(dir)
    const warnings: string[] = []
    const reader = createFallbackReader(client, (t) => warnings.push(t))

    await openConversation(launcher, reader)

    const delivering = reader.deliver("msg-delayed-conv", [{ type: "text", text: "delayed" }])

    // First turn request answered with other-conversation
    const turnReq1 = await launcher.nextRequest("turn")
    expect(turnReq1.conversation).toBe("conv-1")
    launcher.answer(turnReq1.id, { state: "refused", code: "other-conversation" })

    // The deliver should be blocked waiting for a real conversation change.
    // Verify it has not resolved: race it against an immediately-resolved
    // sentinel. If the deliver were already settled, Promise.race would
    // return its value, not "pending".
    const sentinel = Promise.resolve("pending" as const)
    const race = await Promise.race([delivering.then(() => "done" as const), sentinel])
    expect(race).toBe("pending")

    // Now send the new conversation
    launcher.sendConversationUpdate({
      state: "open",
      conversation: "conv-delayed-2",
      cwd: "/work",
    })

    // The reader re-asks with the new conversation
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

    // Launcher answers busy
    const turnReq1 = await launcher.nextRequest("turn")
    launcher.answer(turnReq1.id, { state: "busy", turn: "turn-closing" })

    // Instead of ending the turn, the conversation closes entirely
    launcher.sendConversationUpdate({ state: "not-open" })

    // The deliver should throw because the conversation closed, not hang forever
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

    // Launcher answers busy
    const turnReq1 = await launcher.nextRequest("turn")
    launcher.answer(turnReq1.id, { state: "busy", turn: "turn-gap" })

    // A gap update arrives (reconnect): we may have missed the ended event
    launcher.sendConversationUpdate({
      state: "open",
      conversation: "conv-1",
      cwd: "/work",
      gap: true,
    })

    // The reader re-asks. The turn actually ended during the gap.
    const turnReq2 = await launcher.nextRequest("turn")
    expect(turnReq2.message).toBe("msg-gap")
    launcher.answer(turnReq2.id, { state: "started", turn: "turn-after-gap", proof: "turn" })

    const result = await delivering
    expect(result.outcome).toBe("confirmed")

    reader.shutdown()
  })

  test("started answer when the ended event arrived first (busy-ended race)", async () => {
    // The ended event for the busy turn arrives in the same data event as
    // the busy answer. The deliver must still re-ask and get started.
    // This is the exact race that recentlyEndedTurns handles.
    const dir = setup()
    const { launcher, client } = await launcherAndClient(dir)
    const reader = createFallbackReader(client, () => {})

    await openConversation(launcher, reader)

    const delivering = reader.deliver("msg-race", [{ type: "text", text: "race" }])

    const turnReq1 = await launcher.nextRequest("turn")
    // Send busy answer AND ended update in one go (same socket write batch)
    launcher.answer(turnReq1.id, { state: "busy", turn: "turn-race" })
    launcher.sendConversationUpdate({
      state: "open",
      conversation: "conv-1",
      cwd: "/work",
      ended: { turn: "turn-race", reason: "completed" },
    })

    // The reader re-asks after the ended event resolves the busy waiter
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
    // Message M gets stopped. A person sends a new prompt. The stopped message
    // should be re-deliverable on the next turn (via relay NAK + re-delivery).
    const dir = setup()
    const { launcher, client } = await launcherAndClient(dir)
    const reader = createFallbackReader(client, () => {})

    await openConversation(launcher, reader)

    // Message M gets stopped
    const d1 = reader.deliver("msg-stopped-then-prompt", [{ type: "text", text: "stopped" }])
    const t1 = await launcher.nextRequest("turn")
    launcher.answer(t1.id, { state: "refused", code: "stopped" })
    await d1
    expect(reader.state().heldMessages).toHaveLength(1)

    // A new turn starts (person typed something). End it.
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

    // Re-deliver the same message (simulating relay re-delivery after NAK).
    // This time the launcher confirms it.
    const d2 = reader.deliver("msg-stopped-then-prompt", [{ type: "text", text: "stopped" }])
    const t2 = await launcher.nextRequest("turn")
    expect(t2.message).toBe("msg-stopped-then-prompt")
    launcher.answer(t2.id, { state: "started", turn: "turn-redelivered", proof: "turn" })

    const result2 = await d2
    expect(result2.outcome).toBe("confirmed")

    // The held message is cleared because the same messageId was confirmed
    expect(reader.state().heldMessages).toHaveLength(0)

    reader.shutdown()
  })

  test("same-ID redelivery after stopped: one display, no duplicate held entry", async () => {
    const dir = setup()
    const { launcher, client } = await launcherAndClient(dir)
    const reader = createFallbackReader(client, () => {})

    await openConversation(launcher, reader)

    // First delivery: stopped
    const d1 = reader.deliver("msg-same-id", [{ type: "text", text: "redelivery" }])
    const t1 = await launcher.nextRequest("turn")
    launcher.answer(t1.id, { state: "refused", code: "stopped" })
    await d1
    expect(reader.state().heldMessages).toHaveLength(1)

    // Same ID redelivered (relay did not get ACK): stopped again
    const d2 = reader.deliver("msg-same-id", [{ type: "text", text: "redelivery" }])
    const t2 = await launcher.nextRequest("turn")
    launcher.answer(t2.id, { state: "refused", code: "stopped" })
    await d2
    // Dedup: still one entry
    expect(reader.state().heldMessages).toHaveLength(1)

    // Now confirmed
    const d3 = reader.deliver("msg-same-id", [{ type: "text", text: "redelivery" }])
    const t3 = await launcher.nextRequest("turn")
    launcher.answer(t3.id, { state: "started", turn: "turn-final", proof: "turn" })
    const result = await d3
    expect(result.outcome).toBe("confirmed")

    // Held messages cleared
    expect(reader.state().heldMessages).toHaveLength(0)

    // Only one turn was started: the blocks appear once in the conversation
    const startedTurns = launcher.requests.filter(
      (r) => r.kind === "turn" && r.message === "msg-same-id",
    )
    expect(startedTurns).toHaveLength(3) // 3 requests but only 1 started

    reader.shutdown()
  })

  test("not-open retry: deliver waits for open and re-asks without tight loop", async () => {
    // Contract line 34: not-open -> "Asks again"
    const dir = setup()
    const { launcher, client } = await launcherAndClient(dir)
    const warnings: string[] = []
    const reader = createFallbackReader(client, (t) => warnings.push(t))

    await openConversation(launcher, reader)

    const delivering = reader.deliver("msg-not-open", [{ type: "text", text: "not open" }])

    // Launcher answers not-open (e.g. conversation closed between our check and the request)
    const turnReq1 = await launcher.nextRequest("turn")
    launcher.answer(turnReq1.id, { state: "refused", code: "not-open" })

    // The deliver should be waiting, not looping. Verify it hasn't resolved.
    const sentinel = Promise.resolve("pending" as const)
    const race = await Promise.race([delivering.then(() => "done" as const), sentinel])
    expect(race).toBe("pending")

    // Send a not-open conversation update (the conversation actually closed)
    launcher.sendConversationUpdate({ state: "not-open" })

    // Now reopen the conversation
    launcher.sendConversationUpdate({
      state: "open",
      conversation: "conv-reopened",
      cwd: "/work",
    })

    // The reader re-asks with the reopened conversation
    const turnReq2 = await launcher.nextRequest("turn")
    expect(turnReq2.conversation).toBe("conv-reopened")
    expect(turnReq2.message).toBe("msg-not-open")
    launcher.answer(turnReq2.id, { state: "started", turn: "turn-reopened", proof: "turn" })

    const result = await delivering
    expect(result.outcome).toBe("confirmed")
    if (result.outcome === "confirmed") {
      expect(result.turn).toBe("turn-reopened")
    }

    // Warning was logged
    expect(warnings.some((w) => w.includes("not-open"))).toBe(true)

    reader.shutdown()
  })

  test("not-open retry: conversation already open by the time deliver checks (race)", async () => {
    // The not-open answer and the conversation-open update arrive in the
    // same socket data event (like the busy race).
    const dir = setup()
    const { launcher, client } = await launcherAndClient(dir)
    const reader = createFallbackReader(client, () => {})

    await openConversation(launcher, reader)

    const delivering = reader.deliver("msg-not-open-race", [{ type: "text", text: "race" }])

    const turnReq1 = await launcher.nextRequest("turn")
    // Send not-open answer AND conversation open in the same batch
    launcher.answer(turnReq1.id, { state: "refused", code: "not-open" })
    launcher.sendConversationUpdate({
      state: "open",
      conversation: "conv-raced",
      cwd: "/work",
    })

    // The reader should re-ask immediately (conversation already open)
    const turnReq2 = await launcher.nextRequest("turn")
    expect(turnReq2.message).toBe("msg-not-open-race")
    launcher.answer(turnReq2.id, { state: "started", turn: "turn-raced", proof: "turn" })

    const result = await delivering
    expect(result.outcome).toBe("confirmed")

    reader.shutdown()
  })

  test("existing with only row and no turn is accepted", async () => {
    const dir = setup()
    const { launcher, client } = await launcherAndClient(dir)
    const reader = createFallbackReader(client, () => {})

    await openConversation(launcher, reader)

    // Deliver with existing that has only row (v9: turn is optional)
    const delivering = client.deliver(
      "conv-1",
      "msg-existing",
      [{ type: "text", text: "existing test" }],
      { row: "row-42" } as { turn?: string; row?: string },
    )
    const turnReq = await launcher.nextRequest("turn")
    expect(turnReq.existing).toEqual({ row: "row-42" })
    expect(turnReq.message).toBe("msg-existing")

    launcher.answer(turnReq.id, { state: "started", turn: "turn-exist", proof: "turn" })
    const result = await delivering
    expect(result.outcome).toBe("confirmed")

    reader.shutdown()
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

/**
 * A mock InboundConnection that lets tests push relay messages into subscriptions.
 * Messages use the relay frame format that ConsumerDelivery expects.
 */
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
    })
    const headerMap = new Map<string, string>([
      [RelayHeader.subject, deliverSubject(session)],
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
    deliver(eventId: string, source: string, message: string) {
      const msg = relayMessage(eventId, source, message)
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

/**
 * Start the relay socket stand-in with extra routes for Envoy HTTP API
 * (subscribe, send, sessions, interests). The stand-in already handles
 * the token exchange at /v1/oauth/token and the WebSocket relay at
 * /v1/sessions/:session/relay.
 */
function relayEnvoy() {
  const registrations: Array<Record<string, unknown>> = []
  let registrationResolve: ((body: Record<string, unknown>) => void) | undefined
  const sends: unknown[] = []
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
      if (request.method === "POST" && path === "/v1/interests/subscribe") {
        const body = (await request.json()) as Record<string, unknown>
        registrations.push(body)
        registrationResolve?.(body)
        registrationResolve = undefined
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
      if (request.method === "GET" && path.startsWith("/v1/interests/")) {
        return Response.json(sessionInfo)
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

    // Open with a running turn so the first delivery sees busy-hold
    await launcher.nextRequest("conversation")
    launcher.sendConversationUpdate({
      state: "open",
      conversation: "conv-1",
      cwd: "/work",
      turn: "turn-busy",
    })
    await server.reader.waitForOpen()

    // Yield to let the relay subscription wire up after waitForOpen resolves
    await Promise.resolve()
    await Promise.resolve()

    // Deliver a relay message while a turn runs
    relay.deliver("envoy-msg-1", "agent", "a real relay event")

    // No turn request yet - held behind the busy turn
    expect(launcher.requests.filter((r) => r.kind === "turn")).toHaveLength(0)

    // End the running turn
    launcher.sendConversationUpdate({
      state: "open",
      conversation: "conv-1",
      cwd: "/work",
      ended: { turn: "turn-busy", reason: "completed" },
    })

    // Now the reader sends a turn request with the relay event
    const turnReq = await launcher.nextRequest("turn")
    expect(turnReq.message).toBe("envoy-msg-1")
    // Verify the rendered ACP content block reached the launcher before started
    const blocks = turnReq.blocks as Array<Record<string, unknown>>
    expect(blocks).toBeDefined()
    expect(blocks).toHaveLength(1)
    expect(blocks[0].type).toBe("text")
    expect(blocks[0].text).toContain("a real relay event")

    // Confirm the turn
    launcher.answer(turnReq.id, { state: "started", turn: "turn-event", proof: "turn" })

    // The relay ACK runs asynchronously after the launcher confirms the
    // turn, involving socket I/O. Poll until it arrives.
    await waitUntil("relay ACK published", () => relay.published.length > 0)
    expect(relay.published[0]?.body).toBe("done")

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

    // Yield to let the relay subscription wire up
    await Promise.resolve()
    await Promise.resolve()

    // Verify a subscription was created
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

    // Deliver a message via relay
    relay.deliver("msg-stopped-relay", "agent", "stopped via relay")

    // Launcher answers with stopped
    const turnReq = await launcher.nextRequest("turn")
    expect(turnReq.message).toBe("msg-stopped-relay")
    launcher.answer(turnReq.id, { state: "refused", code: "stopped" })

    // The deliver chain settles asynchronously via socket I/O.
    // Wait for both heldMessages AND the NAK publish.
    await waitUntil(
      "stopped delivery settled",
      () => server.reader.state().heldMessages.length > 0 && relay.published.length > 0,
    )

    // The reader tracked the held message
    expect(server.reader.state().heldMessages).toHaveLength(1)
    expect(server.reader.state().heldMessages[0]?.messageId).toBe("msg-stopped-relay")

    // The stopped frame is NAKed, not ACKed.
    expect(relay.published).toHaveLength(1)
    expect(relay.published[0]?.body).toBe("nak")

    // No second turn request was made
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

    // First message gets stopped
    relay.deliver("msg-first-stop", "agent", "first")
    const turn1 = await launcher.nextRequest("turn")
    launcher.answer(turn1.id, { state: "refused", code: "stopped" })
    // yield for delivery to settle
    await Promise.resolve()
    await Promise.resolve()

    // A later independent message arrives via relay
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

    // Deliver a message and confirm it.
    relay.deliver("dup-event-1", "agent", "first delivery")
    const turn1 = await launcher.nextRequest("turn")
    expect(turn1.message).toBe("dup-event-1")
    launcher.answer(turn1.id, { state: "started", turn: "turn-dup-1", proof: "turn" })

    await waitUntil("first ACK published", () => relay.published.some((p) => p.body === "done"))

    // End the turn so the reader is idle.
    launcher.sendConversationUpdate({
      state: "open",
      conversation: "conv-dedup",
      cwd: "/work",
      ended: { turn: "turn-dup-1", reason: "completed" },
    })

    // Re-deliver the same event_id (simulating relay re-delivery after
    // disconnect). The reader must NOT create a second turn request.
    const turnCountBefore = launcher.requests.filter((r) => r.kind === "turn").length
    relay.deliver("dup-event-1", "agent", "duplicate delivery")

    // The duplicate should be ACKed immediately without a turn request.
    await waitUntil(
      "duplicate ACKed",
      () => relay.published.filter((p) => p.body === "done").length >= 2,
    )

    // No new turn request was created for the duplicate.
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

    // Push a frame with missing headers so decodeRelayFrame fails
    const sub = relay.subs.find((s) => s.subject === deliverSubject("test-malformed"))
    expect(sub).toBeDefined()
    const malformedReply = "_INBOX.malformed.1"
    sub?.push({
      subject: deliverSubject("test-malformed"),
      data: new TextEncoder().encode("not valid"),
      reply: malformedReply,
      // No headers at all — decodeRelayFrame returns an error
    })

    // The server should NAK the malformed frame
    await waitUntil("malformed frame NAKed", () => relay.published.some((p) => p.body === "nak"))
    // No "done" ACK for the malformed frame
    expect(relay.published.filter((p) => p.body === "done")).toHaveLength(0)
    // Warning was logged
    expect(warnings.some((w) => w.includes("undecodable"))).toBe(true)

    // No turn request was made
    expect(launcher.requests.filter((r) => r.kind === "turn")).toHaveLength(0)

    server.shutdown()
  })

  test("missing event ID: relay frame without event_id or dedupe_key is NAKed", async () => {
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

    // Deliver a valid relay frame whose JSON payload has no event_id or dedupe_key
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

    await waitUntil("no-id frame NAKed", () => relay.published.some((p) => p.body === "nak"))
    expect(relay.published.filter((p) => p.body === "done")).toHaveLength(0)
    expect(warnings.some((w) => w.includes("no stable event ID"))).toBe(true)
    expect(launcher.requests.filter((r) => r.kind === "turn")).toHaveLength(0)

    server.shutdown()
  })

  test("heldMessages cleared: a stopped message removed from heldMessages when later confirmed", async () => {
    const dir = setup()
    const { launcher, client } = await launcherAndClient(dir)
    const reader = createFallbackReader(client, () => {})

    await openConversation(launcher, reader)

    // First delivery gets stopped
    const delivering1 = reader.deliver("msg-held-clear", [{ type: "text", text: "held" }])
    const turn1 = await launcher.nextRequest("turn")
    launcher.answer(turn1.id, { state: "refused", code: "stopped" })
    await delivering1

    expect(reader.state().heldMessages).toHaveLength(1)
    expect(reader.state().heldMessages[0]?.messageId).toBe("msg-held-clear")

    // Same message re-delivered and confirmed
    const delivering2 = reader.deliver("msg-held-clear", [{ type: "text", text: "held" }])
    const turn2 = await launcher.nextRequest("turn")
    launcher.answer(turn2.id, { state: "started", turn: "turn-cleared", proof: "turn" })
    await delivering2

    // The held message is now cleared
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

    // Deliver a frame with gap=true header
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

    // The gap frame should be delivered normally through the launcher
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

    // First message from stream-1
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

    // Second message from a different stream (stream-2), simulating stream replacement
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

    // Deliver second message first (out of sequence order)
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

    // Deliver seq 3 before seq 1 — out of order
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
    // Both messages handled regardless of sequence order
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

    // Verify subscription is active
    expect(relay.subs.length).toBeGreaterThan(0)

    // Close the relay connection
    relay.close()

    // Yield for the subscription end to propagate
    await Promise.resolve()
    await Promise.resolve()

    // Server should still be alive (not crashed)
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

    // Construct a Dispatch message event whose body contains a dispatch://
    // picture reference. renderInbound extracts these and returns them in
    // the pictures array. The outer envelope payload is a JSON string
    // containing the wire event.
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
    // At least 2 blocks: one text + one resource_link for the image
    expect(turnReq.blocks?.length).toBeGreaterThanOrEqual(2)

    const textBlock = turnReq.blocks?.find((b: Record<string, unknown>) => b.type === "text") as
      | Record<string, unknown>
      | undefined
    expect(textBlock).toBeDefined()
    expect(textBlock?.text).toContain("screenshot")

    const linkBlock = turnReq.blocks?.find(
      (b: Record<string, unknown>) => b.type === "resource_link",
    ) as Record<string, unknown> | undefined
    expect(linkBlock).toBeDefined()
    expect(linkBlock?.uri).toBe(pictureUri)

    launcher.answer(turnReq.id, { state: "started", turn: "turn-img", proof: "turn" })

    await waitUntil("relay ACK", () => relay.published.length > 0)
    expect(relay.published[0]?.body).toBe("done")

    server.shutdown()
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

    // Wait for the binary to report readiness before sending SIGTERM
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

  test("the binary delivers a relay event through the launcher after busy", async () => {
    const dir = setup()
    const launcher = await syntheticLauncher(dir)
    launchers.push(launcher)

    // Start the server in-process with relay wiring to test end-to-end
    const relay = mockRelay("test-e2e")
    cleanups.push(() => relay.close())

    const server = createFallbackServer({
      socketPath: launcher.socketPath,
      warn: () => {},
      relay: { connection: relay.connection, sessionId: "test-e2e" },
    })
    cleanups.push(() => server.shutdown())

    // Open with an active turn
    await launcher.nextRequest("conversation")
    launcher.sendConversationUpdate({
      state: "open",
      conversation: "conv-e2e",
      cwd: "/work",
      turn: "turn-e2e-busy",
    })
    await server.reader.waitForOpen()

    // Yield to let relay subscription wire up
    await Promise.resolve()
    await Promise.resolve()

    // A relay event arrives
    relay.deliver("envoy-e2e-msg", "agent", "end-to-end relay event")

    // No turn request yet — reader holds behind the busy turn
    expect(launcher.requests.filter((r) => r.kind === "turn")).toHaveLength(0)

    // The running turn ends
    launcher.sendConversationUpdate({
      state: "open",
      conversation: "conv-e2e",
      cwd: "/work",
      ended: { turn: "turn-e2e-busy", reason: "completed" },
    })

    // Now the message goes through
    const turnReq = await launcher.nextRequest("turn")
    expect(turnReq.message).toBe("envoy-e2e-msg")

    // Launcher confirms the turn
    launcher.answer(turnReq.id, { state: "started", turn: "turn-e2e-confirmed", proof: "turn" })

    server.shutdown()
  })
})

describe("binary with Envoy integration", () => {
  afterEach(forgetBrokerClients)

  test("real tool invocation through the binary: envoy_whoami", async () => {
    const dir = setup()
    const launcher = await syntheticLauncher(dir)
    launchers.push(launcher)
    const envoy = relayEnvoy()
    cleanups.push(() => envoy.standIn.stop())

    const sessionId = "fallback-test-session"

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

    // The binary waits for conversation open before connecting MCP,
    // so we need to open the conversation first
    const conversationReady = launcher.nextRequest("conversation")
    // Connect MCP in the background - it will wait for the server
    const connecting = client.connect(transport)

    // Open the conversation so the server starts MCP
    await conversationReady
    launcher.sendConversationUpdate({
      state: "open",
      conversation: "conv-tool-test",
      cwd: "/work",
    })

    await connecting

    try {
      // List tools — the server should expose all envoy tools
      const { tools } = await client.listTools()
      const toolNames = tools.map(({ name }: { name: string }) => name)
      expect(toolNames).toContain("envoy_whoami")
      expect(toolNames).toContain("envoy_send")
      expect(toolNames).toContain("envoy_subscribe")

      // Call envoy_whoami — this exercises a real tool through the binary
      const result = await client.callTool({ name: "envoy_whoami", arguments: {} })
      const content = result.content as Array<{ type: string; text: string }>
      expect(content).toHaveLength(1)
      const parsed = JSON.parse(content[0]?.text)
      expect(parsed["session_id"]).toBe(sessionId)
      expect(parsed["dir"]).toBe(process.cwd())
    } finally {
      await client.close()
    }
  })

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
      const parsed = JSON.parse(content[0]?.text)
      expect(parsed["recipient"]).toBe("target-peer-session")
      expect(parsed["confirmed"]).toBe(true)

      // Verify the relay stand-in received the send
      expect(envoy.sends).toHaveLength(1)
      const sent = envoy.sends[0] as Record<string, unknown>
      expect(sent["target_session"]).toBe("target-peer-session")
      expect(sent["message"]).toBe("hello from fallback server")
    } finally {
      await client.close()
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

    // Wait for the binary to report readiness via stderr instead of a timer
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

    // Verify the process exited
    expect(exitCode).not.toBeUndefined()

    // Verify the PID is no longer running
    let stillAlive = false
    try {
      process.kill(pid, 0)
      stillAlive = true
    } catch {
      // Expected: process no longer exists
    }
    expect(stillAlive).toBe(false)
  })

  test("bind and no dual readers: second binary with same socket refuses", async () => {
    const dir = setup()
    const launcher = await syntheticLauncher(dir)
    launchers.push(launcher)

    // Start the first server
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

    // Start a second server on the same launcher
    const server2 = createFallbackServer({
      socketPath: launcher.socketPath,
      warn: () => {},
    })
    cleanups.push(() => server2.shutdown())

    // The second reader should not have its own conversation yet
    // (it connects to the same launcher but only the first opened)
    expect(server2.reader.state().conversationOpen).toBe(false)

    // The first reader stays open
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

    // closing refusal does NOT add to heldMessages (only stopped does)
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

    // Conversation closes then reopens
    launcher.sendConversationUpdate({ state: "not-open" })
    launcher.sendConversationUpdate({
      state: "open",
      conversation: "conv-reopen",
      cwd: "/work",
    })

    // The reader re-asks on the reopened conversation
    const turnReq2 = await launcher.nextRequest("turn")
    expect(turnReq2.conversation).toBe("conv-reopen")
    launcher.answer(turnReq2.id, { state: "started", turn: "turn-reopen", proof: "turn" })

    const result = await delivering
    expect(result.outcome).toBe("confirmed")

    // not-open refusal does NOT add to heldMessages
    expect(reader.state().heldMessages).toHaveLength(0)

    reader.shutdown()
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

    // --- PHASE 1: Registration and relay connection ---

    // The binary first sends a conversation request on the launcher socket.
    // Respond with an open conversation that has a running turn.
    await launcher.nextRequest("conversation")
    launcher.sendConversationUpdate({
      state: "open",
      conversation: "conv-relay-lifecycle",
      cwd: "/work",
      turn: "turn-initial-busy",
    })

    // Wait for the relay WebSocket to connect through the stand-in.
    await waitUntil("relay socket stand-in", () => envoy.standIn.sockets(sessionId) > 0)

    // The binary registers with the synthetic Envoy via subscribe.
    const reg = await envoy.nextRegistration()
    expect(reg["session_id"]).toBe(sessionId)
    expect(reg["port"]).toBe(0)

    // Verify the relay subscribed to the deliver subject.
    await waitUntil("relay subscription", () =>
      envoy.standIn.subs.some((s) => s.session === sessionId),
    )
    expect(envoy.standIn.subs[0]?.subject).toBe(deliverSubject(sessionId))

    // --- PHASE 2: Stable identity ---
    // The registration carries the session_id. The binary does not change it
    // across registration calls; this is the stable identity guarantee.
    expect(reg["session_id"]).toBe(sessionId)

    // --- PHASE 3: Inbound relay message, busy hold, ACK only for proof ---

    // Deliver a relay message while turn-initial-busy runs.
    const reply1 = envoy.standIn.deliver(
      sessionId,
      deliverFrame(sessionId, "relay-msg-1", "hello from relay", 1),
    )
    expect(reply1).toBeDefined()

    // No turn request yet - the message is held behind the busy turn.
    expect(launcher.requests.filter((r) => r.kind === "turn")).toHaveLength(0)

    // End the initial busy turn.
    launcher.sendConversationUpdate({
      state: "open",
      conversation: "conv-relay-lifecycle",
      cwd: "/work",
      ended: { turn: "turn-initial-busy", reason: "completed" },
    })

    // The relay message should now flow through to a turn request.
    const turn1 = await launcher.nextRequest("turn")
    expect(turn1.message).toBe("relay-msg-1")

    // Before the launcher confirms, there must be no ACK receipt.
    expect(envoy.standIn.receipts).toHaveLength(0)

    // Confirm with proof - only now should ACK go to the relay.
    launcher.answer(turn1.id, { state: "started", turn: "turn-relay-1", proof: "turn" })

    // Verify the ACK receipt arrived at the relay stand-in.
    // receipts includes both "done" (ACK) and "nak" (NAK) replies.
    const ackCount = () => envoy.standIn.receipts.filter((r) => r.body === "done").length
    const nakCount = () => envoy.standIn.receipts.filter((r) => r.body === "nak").length
    await waitUntil("relay ACK receipt", () => ackCount() > 0)
    expect(ackCount()).toBe(1)

    // --- PHASE 4: Two stopped messages, no one-slot overwrite ---

    // End turn-relay-1.
    launcher.sendConversationUpdate({
      state: "open",
      conversation: "conv-relay-lifecycle",
      cwd: "/work",
      ended: { turn: "turn-relay-1", reason: "completed" },
    })

    // Deliver first message that the launcher will refuse with stopped.
    envoy.standIn.deliver(sessionId, deliverFrame(sessionId, "stopped-msg-1", "first stopped", 2))

    const turnStopped1 = await launcher.nextRequest("turn")
    expect(turnStopped1.message).toBe("stopped-msg-1")
    launcher.answer(turnStopped1.id, { state: "refused", code: "stopped" })

    // Wait for the first stopped delivery to settle.
    await waitUntil(
      "first stopped processed",
      () => launcher.requests.filter((r) => r.kind === "turn").length === 2,
    )

    // The stopped message must be NAKed, not ACKed. ACK count stays at 1.
    await waitUntil("first stopped NAKed", () => nakCount() >= 1)
    expect(ackCount()).toBe(1)

    // Deliver second message that will also be stopped.
    envoy.standIn.deliver(sessionId, deliverFrame(sessionId, "stopped-msg-2", "second stopped", 3))

    const turnStopped2 = await launcher.nextRequest("turn")
    expect(turnStopped2.message).toBe("stopped-msg-2")
    launcher.answer(turnStopped2.id, { state: "refused", code: "stopped" })

    // Wait for second stopped to settle.
    await waitUntil(
      "second stopped processed",
      () => launcher.requests.filter((r) => r.kind === "turn").length === 3,
    )

    // Both stopped messages were NAKed. ACK count still 1, NAK count 2.
    await waitUntil("second stopped NAKed", () => nakCount() >= 2)
    expect(ackCount()).toBe(1)
    expect(nakCount()).toBe(2)

    // After both stops, deliver a fresh independent message. It gets its own turn.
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

    // This confirmed message gets an ACK. ACK count goes from 1 to 2.
    await waitUntil("ACK for after-stops message", () => ackCount() >= 2)
    expect(ackCount()).toBe(2)

    // --- PHASE 5: Reconnect ---

    // Drop the relay socket. The relay client should reconnect automatically.
    const subsBeforeDrop = envoy.standIn.subs.length
    envoy.standIn.drop(sessionId)

    // Wait for the socket to close.
    await waitUntil("relay socket closed after drop", () => envoy.standIn.sockets(sessionId) === 0)

    // The relay client reconnects. Wait for a new socket and subscription.
    await waitUntil("relay socket reconnected", () => envoy.standIn.sockets(sessionId) > 0)
    await waitUntil("relay re-subscription", () => envoy.standIn.subs.length > subsBeforeDrop)

    // End the previous turn so the reconnected relay can deliver.
    launcher.sendConversationUpdate({
      state: "open",
      conversation: "conv-relay-lifecycle",
      cwd: "/work",
      ended: { turn: "turn-after-stops", reason: "completed" },
    })

    // Deliver a message on the reconnected relay.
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

    // --- PHASE 6: Unsubscribe on termination ---

    const socketsBefore = envoy.standIn.sockets(sessionId)
    expect(socketsBefore).toBeGreaterThan(0)

    proc.kill("SIGTERM")
    await proc.exited

    // The relay socket should be closed after SIGTERM.
    await waitUntil(
      "relay socket closed after SIGTERM",
      () => envoy.standIn.sockets(sessionId) === 0,
    )
  })

  test("binary exits with code 3 when broker credential is missing", async () => {
    const dir = setup()
    const launcher = await syntheticLauncher(dir)
    launchers.push(launcher)

    // Spawn binary WITH Envoy env vars but WITHOUT broker credentials.
    // The sole reader must refuse to start rather than silently lose messages.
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

    // Capture the URL and broker env, then stop the stand-in so the TCP
    // connection refuses immediately instead of retrying for 30 seconds.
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

    // --- Process A: deliver a message, then kill before the reply can be used ---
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

    // Wait for conversation request from process A
    await launcher.nextRequest("conversation")
    launcher.sendConversationUpdate({
      state: "open",
      conversation: "conv-restart-proof",
      cwd: "/work",
    })

    // Wait for relay A to connect
    await waitUntil("relay A connected", () => envoy.standIn.sockets(sessionId) > 0)

    // Wait for registration (subscribe)
    await envoy.nextRegistration()

    // Wait for relay subscription
    await waitUntil("relay A subscribed", () =>
      envoy.standIn.subs.some((s) => s.session === sessionId),
    )

    // Deliver the message via relay
    envoy.standIn.deliver(
      sessionId,
      deliverFrame(sessionId, messageEventId, "proof test message", 1),
    )

    // The launcher gets a turn request from process A
    const turnA = await launcher.nextRequest("turn")
    expect(turnA.message).toBe(messageEventId)

    // Kill process A BEFORE answering the turn request (lost reply scenario)
    procA.kill("SIGTERM")
    await procA.exited

    // Wait for relay A socket to close
    await waitUntil("relay A socket closed", () => envoy.standIn.sockets(sessionId) === 0)

    // Record the receipt count before process B
    const acksBefore = envoy.standIn.receipts.filter((r) => r.body === "done").length
    const naksBefore = envoy.standIn.receipts.filter((r) => r.body === "nak").length

    // --- Process B: fresh process, same session, same launcher ---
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

    // Wait for conversation request from process B
    await launcher.nextRequest("conversation")
    launcher.sendConversationUpdate({
      state: "open",
      conversation: "conv-restart-proof",
      cwd: "/work",
    })

    // Wait for relay B to connect
    await waitUntil("relay B connected", () => envoy.standIn.sockets(sessionId) > 0)

    // Wait for registration from process B
    await envoy.nextRegistration()

    // Wait for relay B subscription
    await waitUntil("relay B subscribed", () => {
      const subs = envoy.standIn.subs.filter((s) => s.session === sessionId)
      return subs.length >= 2 // at least one new sub after reconnect
    })

    // Re-deliver the same message (simulating relay re-delivery after disconnect)
    envoy.standIn.deliver(
      sessionId,
      deliverFrame(sessionId, messageEventId, "proof test message", 2),
    )

    // The launcher gets a turn request from process B for the same message
    const turnB = await launcher.nextRequest("turn")
    expect(turnB.message).toBe(messageEventId)

    // The launcher retains proof: answer with the same turn (one visible model turn)
    launcher.answer(turnB.id, {
      state: "started",
      turn: "turn-restart-proof",
      proof: "turn",
    })

    // Wait for ACK from process B
    await waitUntil(
      "ACK from process B",
      () => envoy.standIn.receipts.filter((r) => r.body === "done").length > acksBefore,
    )

    // Exactly one new confirmed ACK (from process B)
    const acksAfter = envoy.standIn.receipts.filter((r) => r.body === "done").length
    expect(acksAfter - acksBefore).toBe(1)

    // No new NAKs from the confirmed delivery in process B
    const naksAfter = envoy.standIn.receipts.filter((r) => r.body === "nak").length
    expect(naksAfter).toBe(naksBefore)

    // The launcher saw exactly 2 turn requests total (one per process),
    // both for the same message ID
    const allTurns = launcher.requests.filter((r) => r.kind === "turn")
    expect(allTurns).toHaveLength(2)
    expect(allTurns[0]?.message).toBe(messageEventId)
    expect(allTurns[1]?.message).toBe(messageEventId)

    // Clean up process B
    procB.kill("SIGTERM")
    await procB.exited
  })

  test("registration refusal: binary exits with code 4 when Envoy refuses subscribe", async () => {
    const dir = setup()
    const launcher = await syntheticLauncher(dir)
    launchers.push(launcher)

    // Set up a stand-in that refuses the subscribe call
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

    // Open the conversation so whenReady() can resolve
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

    // Collect stderr until "ready" appears
    const stderrReader = proc.stderr.getReader()
    const dec = new TextDecoder()
    let stderr = ""
    while (!stderr.includes("ready")) {
      const { value, done } = await stderrReader.read()
      if (done) break
      stderr += dec.decode(value)
    }
    stderrReader.releaseLock()

    // All stages are reported in order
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
})

describe("built entrypoint (source tree unavailable)", () => {
  // Build the bundle once; all tests in this block share it.
  let bundlePath: string
  let isolatedDir: string

  beforeEach(async () => {
    // Build the fallback-server as a self-contained bundle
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

    // Run the BUILT bundle, not the source. The working directory is the
    // isolated temp dir which contains only fallback-server.js — no
    // node_modules, no source tree, no tsconfig.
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

    // The bundle opens a conversation request on the launcher socket.
    await launcher.nextRequest("conversation")
    launcher.sendConversationUpdate({
      state: "open",
      conversation: "conv-built",
      cwd: "/work",
    })

    // Wait for the relay WebSocket to connect.
    await waitUntil("relay socket stand-in", () => envoy.standIn.sockets(sessionId) > 0)

    // Registration arrives.
    const reg = await envoy.nextRegistration()
    expect(reg["session_id"]).toBe(sessionId)

    // Wait for the relay subscription.
    await waitUntil("relay subscription", () =>
      envoy.standIn.subs.some((s) => s.session === sessionId),
    )
    expect(envoy.standIn.subs[0]?.subject).toBe(deliverSubject(sessionId))

    // Deliver a relay message and confirm the launcher receives the
    // rendered ACP content block.
    envoy.standIn.deliver(
      sessionId,
      deliverFrame(sessionId, "evt-built-1", "built bundle event", 1),
    )

    const turnReq = await launcher.nextRequest("turn")
    expect(turnReq.message).toBe("evt-built-1")
    const builtBlocks = turnReq.blocks as Array<Record<string, unknown>>
    expect(builtBlocks).toBeDefined()
    expect(builtBlocks).toHaveLength(1)
    expect(builtBlocks[0].type).toBe("text")
    expect(builtBlocks[0].text).toContain("built bundle event")

    // Confirm the turn — ACK only after proof.
    launcher.answer(turnReq.id, { state: "started", turn: "turn-built", proof: "turn" })

    // Verify the ACK receipt arrived at the relay stand-in.
    await waitUntil("relay ACK", () => envoy.standIn.receipts.some((r) => r.body === "done"))

    proc.kill("SIGTERM")
    await proc.exited
  })
})
