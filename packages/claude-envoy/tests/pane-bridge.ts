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

/** One line a client wrote to the bridge's inbox, as `claudebridge/inbox.go` reads one. */
export interface PaneBridgeLine {
  readonly id: string
  readonly content?: string
  readonly blocks?: readonly { readonly type: string; readonly text?: string }[]
  readonly message?: string
  readonly kind?: string
}

export interface PaneBridge {
  readonly socketPath: string
  /** Every delivery line the bridge read, in order. */
  readonly lines: readonly PaneBridgeLine[]
  /** The ids of the inputs lines the bridge read, answered or refused, in order. */
  readonly watches: readonly string[]
  /** Answers the delivery line `id` as taken, as the bridge does once Claude Code took it. */
  take(id: string): void
  /** Reports to every inputs watch, and keeps for a later one, that the line `id` went in as the
   *  input `uuid` (`InboxInputReport`, source "inbox"). */
  input(line: string, uuid?: string): string
  /** Reports the bridge's own prompt, the daemon's task, under `uuid` (source "bridge"). */
  task(uuid?: string): string
  /** Reports `report` to every inputs watch as given, with the watch's id put in front. */
  report(report: Record<string, unknown>): void
  /** Closes every inputs watch, as the bridge closes one that falls behind. */
  dropWatches(): void
  /** Writes `line` to the inbox on a connection of its own, as any client of the socket can, and
   *  resolves once the bridge has answered it as taken. */
  write(line: PaneBridgeLine): Promise<void>
  close(): Promise<void>
}

export interface PaneBridgeOptions {
  /** `taken` answers each delivery as soon as it is read; `held` waits for `take`. */
  readonly answer?: "taken" | "held"
  /** `older` refuses an inputs line as a bridge from before the watch does: the error it gives
   *  any line kind it does not read. */
  readonly bridge?: "reporting" | "older"
}

/**
 * A stand-in for the Claude Code bridge's inbox socket (`packages/daemon/internal/claudebridge/
 * inbox.go`): it reads delivery lines and answers each, and serves the inputs watch, answering its
 * line ok and then reporting each input, the backlog first. The socket goes in `dir`, which its
 * caller makes where a socket path fits (`socketRoot`).
 */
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
  /** The ids of the lines `write` puts in, which the bridge answers at once in either mode. */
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

/** A card the pane's inbox wrote to the stand-in bridge (`paneInbox`). */
export interface WrittenCard<T> {
  /** What the delivery queue settled the card's frame with. */
  readonly accepted: Promise<T>
  /** Answers the card's line as taken, as the bridge does once Claude Code took it. */
  readonly ack: () => void
  /** The two text blocks the card writer split the card into. */
  readonly blocks: readonly ModContentBlock[]
  readonly text: string
  /** Reports that the card's line went in as the input `uuid`, once the plugin has read it. */
  readonly wentIn: (uuid: string) => Promise<void>
}

/** A pane's inbox on a stand-in bridge (`paneInbox`). */
export interface PaneInbox {
  readonly bridge: PaneBridge
  /** The pane's inbox itself, which writes the reminders and Sends no card writer writes. */
  readonly inbox: InboxNotifier
  readonly paneCards: PaneCardInbox
  /** Reports that the line `line` went in as the input `uuid`, once the plugin has read it. */
  readonly wentIn: (line: string, uuid: string) => Promise<void>
  /** Reports `uuid` as the input of a line no client in the test wrote, once the plugin read it. */
  readonly stranger: (uuid: string) => Promise<void>
  /** Delivers an agent's Envoy message of `words` under `eventId`. */
  readonly send: (eventId: string, words: string) => Promise<WrittenCard<unknown>>
  /** Delivers the frame `raw` as Envoy carried it on `subject`. */
  readonly frame: (raw: string, subject?: string) => Promise<WrittenCard<unknown>>
  readonly notice: (content: string) => Promise<WrittenCard<unknown>>
  readonly close: () => Promise<void>
}

/**
 * A pane's inbox, as the channel server builds one, writing to a stand-in bridge in `dir` that
 * holds each line's answer until the test gives it (`WrittenCard`'s `ack`) and reports each input
 * when the test says which line it came with.
 */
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
  // The bridge writes a watch's reports in order, so once a report sent after this one is read,
  // this one is.
  const wentIn = async (line: string, uuid: string): Promise<void> => {
    bridge.input(line, uuid)
    const after = bridge.task()
    await waitFor(async () => paneCards.senderOf(after).kind === "bridge", `the report of ${uuid}`)
  }
  const writeCard = async <T>(write: () => Promise<T>): Promise<WrittenCard<T>> => {
    const index = bridge.lines.length
    const accepted = write()
    await settle()
    // A frame the router reads first reaches the inbox after the router's own awaits.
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
