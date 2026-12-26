import { expect } from "bun:test"
import { randomUUID } from "node:crypto"
import { once } from "node:events"
import { createConnection, createServer, type Socket } from "node:net"
import { join } from "node:path"
import type { ModContentBlock } from "../hooks/mod-protocol"
import { createChannelDelivery } from "../src/envoy-channel-server"
import {
  createInboxNotifier,
  type InboxNotifier,
  type PaneCardInbox,
  trackPaneCards,
} from "../src/legion-inbox"
import { SessionIdentity } from "../src/session-identity"
import { SESSION, settle } from "./agent-stream-harness"
import { openDelivery, waitFor } from "./channel-session-harness"

export interface PaneBridgeLine {
  readonly id: string
  readonly content?: string
  readonly blocks?: readonly { readonly type: string; readonly text?: string }[]
  readonly message?: string
  readonly kind?: string
}

export interface PaneBridge {
  readonly socketPath: string
  readonly lines: readonly PaneBridgeLine[]
  readonly watches: readonly string[]
  take(id: string): void
  input(line: string, uuid?: string): string
  task(uuid?: string): string
  report(report: Record<string, unknown>): void
  dropWatches(): void
  write(line: PaneBridgeLine): Promise<void>
  close(): Promise<void>
}

export interface PaneBridgeOptions {
  readonly answer?: "taken" | "held"
  readonly bridge?: "reporting" | "older"
}

export async function paneBridge(
  dir: string,
  options: PaneBridgeOptions = {},
): Promise<PaneBridge> {
  const socketPath = join(dir, "inbox.sock")
  const lines: PaneBridgeLine[] = []
  const watches: string[] = []
  const backlog: Record<string, unknown>[] = []
  const watchers = new Map<Socket, string>()
  const held = new Map<string, Socket>()
  const handWritten = new Set<string>()
  const sockets = new Set<Socket>()
  const send = (socket: Socket, line: object): void => {
    socket.write(`${JSON.stringify(line)}\n`)
  }
  const server = createServer((socket) => {
    sockets.add(socket)
    socket.on("close", () => {
      sockets.delete(socket)
      watchers.delete(socket)
    })
    let buffered = ""
    socket.setEncoding("utf8")
    socket.on("data", (chunk: string) => {
      buffered += chunk
      for (let end = buffered.indexOf("\n"); end >= 0; end = buffered.indexOf("\n")) {
        const line = JSON.parse(buffered.slice(0, end)) as PaneBridgeLine
        buffered = buffered.slice(end + 1)
        if (line.kind === "inputs") {
          watches.push(line.id)
          if (options.bridge === "older") {
            send(socket, {
              error: "the bridge reads no inbox line of kind inputs",
              id: line.id,
              ok: false,
            })
            continue
          }
          send(socket, { id: line.id, ok: true })
          for (const report of backlog) send(socket, { id: line.id, ...report })
          watchers.set(socket, line.id)
          continue
        }
        lines.push(line)
        if (options.answer === "held" && !handWritten.has(line.id)) held.set(line.id, socket)
        else send(socket, { id: line.id, ok: true })
      }
    })
  })
  server.listen(socketPath)
  await once(server, "listening")
  const report = (fields: Record<string, unknown>): void => {
    backlog.push(fields)
    for (const [socket, id] of watchers) send(socket, { id, ...fields })
  }
  return {
    socketPath,
    lines,
    watches,
    take(id) {
      const socket = held.get(id)
      if (socket === undefined) throw new Error(`the bridge holds no line ${id}`)
      held.delete(id)
      send(socket, { id, ok: true })
    },
    input(line, uuid = randomUUID()) {
      report({ line, source: "inbox", uuid })
      return uuid
    },
    task(uuid = randomUUID()) {
      report({ source: "bridge", uuid })
      return uuid
    },
    report,
    dropWatches() {
      for (const socket of watchers.keys()) socket.destroy()
      watchers.clear()
    },
    async write(line) {
      handWritten.add(line.id)
      const socket = createConnection(socketPath)
      sockets.add(socket)
      await once(socket, "connect")
      const answered = once(socket, "data")
      send(socket, line)
      await answered
      socket.destroy()
    },
    async close() {
      for (const socket of sockets) socket.destroy()
      const closed = once(server, "close")
      server.close()
      await closed
    },
  }
}

export interface WrittenCard<T> {
  readonly accepted: Promise<T>
  readonly ack: () => void
  readonly blocks: readonly ModContentBlock[]
  readonly text: string
  readonly wentIn: (uuid: string) => Promise<void>
}

export interface PaneInbox {
  readonly bridge: PaneBridge
  readonly inbox: InboxNotifier
  readonly paneCards: PaneCardInbox
  readonly wentIn: (line: string, uuid: string) => Promise<void>
  readonly stranger: (uuid: string) => Promise<void>
  readonly send: (eventId: string, words: string) => Promise<WrittenCard<unknown>>
  readonly frame: (raw: string, subject?: string) => Promise<WrittenCard<unknown>>
  readonly notice: (content: string) => Promise<WrittenCard<unknown>>
  readonly close: () => Promise<void>
}

export async function paneInbox(
  dir: string,
  routing?: Parameters<typeof createChannelDelivery>[0]["routing"],
  bridgeBuild: PaneBridgeOptions["bridge"] = "reporting",
): Promise<PaneInbox> {
  const bridge = await paneBridge(dir, { answer: "held", bridge: bridgeBuild })
  const inbox = createInboxNotifier(bridge.socketPath)
  const unwatch = inbox.watchInputs()
  const paneCards = trackPaneCards(inbox)
  const delivery = createChannelDelivery({
    identity: new SessionIdentity(SESSION, "/tmp"),
    notifier: paneCards,
    reply: async () => {},
    ...(routing === undefined ? {} : { routing }),
    stderr: () => {},
  })
  const wentIn = async (line: string, uuid: string): Promise<void> => {
    bridge.input(line, uuid)
    const after = bridge.task()
    await waitFor(async () => paneCards.senderOf(after).kind === "bridge", `the report of ${uuid}`)
  }
  const writeCard = async <T>(write: () => Promise<T>): Promise<WrittenCard<T>> => {
    const index = bridge.lines.length
    const accepted = write()
    await settle()
    await waitFor(async () => bridge.lines.length > index, "the bridge to read the card")
    const line = bridge.lines[index]
    if (line?.blocks === undefined || line.content === undefined) {
      throw new Error("The bridge read no card's blocks")
    }
    const blocks: ModContentBlock[] = [...line.blocks]
    expect(blocks).toHaveLength(2)
    expect(blocks.map((block) => block["text"]).join("\n")).toBe(line.content)
    return {
      accepted,
      ack: () => bridge.take(line.id),
      blocks,
      text: line.content,
      wentIn: (uuid) => wentIn(line.id, uuid),
    }
  }
  return {
    bridge,
    inbox,
    paneCards,
    wentIn,
    stranger: (uuid) => wentIn(`hand-written-${uuid}`, uuid),
    send(eventId, words) {
      const subject = `notifications.agent.${SESSION}`
      return writeCard(() =>
        delivery.enqueue(
          {
            subject,
            raw: JSON.stringify({
              event_id: eventId,
              issued_at: 1_760_000_000_000,
              payload_summary: words,
              source: "agent",
              source_session: "sample-sender",
              topic: subject,
            }),
          },
          openDelivery,
        ),
      )
    },
    frame(raw, subject = `notifications.agent.${SESSION}`) {
      return writeCard(() => delivery.enqueue({ subject, raw }, openDelivery))
    },
    notice(content) {
      return writeCard(() => delivery.notice(content, SESSION))
    },
    async close() {
      unwatch()
      await bridge.close()
    },
  }
}
