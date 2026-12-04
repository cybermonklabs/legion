import { createHash, randomUUID } from "node:crypto"
import { createConnection, type Socket } from "node:net"
import type { DeliveryCapability } from "@legion/contracts"
import type { ModEvent } from "../hooks/mod-protocol"
import type { ChannelNotification, ChannelNotifier } from "./envoy-channel-server"

/**
 * The variable `legion claude-bridge` exports to Claude Code, and so to this server, naming its
 * inbox socket (`packages/daemon/internal/claudebridge/inbox.go`): in a Legion pane each Envoy
 * delivery goes there and the bridge sends it to Claude Code as a user turn, which is what makes
 * a person's own message a turn of the pane's own conversation.
 */
export const INBOX_VARIABLE = "LEGION_CLAUDE_INBOX"

/**
 * The delivery modes a session whose deliveries go to the bridge's inbox advertises. The bridge
 * (`deliver` in `packages/daemon/internal/claudebridge/bridge.go`) starts a turn with a delivery
 * when Claude Code is idle and otherwise sends it as the next user message of the turn running,
 * once Claude Code ends its current reply: a Send. An Aside gets the same handling, which keeps
 * its promise: the message joins the main conversation without interrupting the work in hand.
 * The inbox line carries no mode, since the bridge treats both alike. `btw` stays off: the bridge
 * runs no side turn.
 */
export const INBOX_CAPABILITIES = [
  "aside",
  "steer",
] as const satisfies readonly DeliveryCapability[]

/** `InboxAnswer`: the bridge's line back for one delivery, once Claude Code took it or cannot. */
interface InboxAnswer {
  readonly id: string
  readonly ok?: boolean
  readonly error?: string
}

/**
 * A notifier that writes each delivery to the bridge's inbox at `socketPath`, one JSON line
 * `{id, content}` (the envelope's `event_id`, else a fresh id; the rendered content), and resolves
 * once the bridge answers `{id, ok: true}`. A line whose delivery carries more than its text - a
 * person's own message and the pictures it embeds - also carries `blocks`, Claude Code's own
 * content blocks for it (INFRA-1026); `content` stays the text, so a bridge that does not know
 * the field delivers the message as it always did. The bridge answers `ok` only when Claude Code
 * re-emits that user message (`--replay-user-messages`), that is once it took the delivery into a
 * step, and an error when Claude Code never takes it: a relayed frame is answered `done` on the
 * one and `nak` on the other. An answer with an error, a closed socket or an answer for another
 * id rejects. The bridge answers one connection's lines in order, so one connection, opened on
 * first use and again after it closes, carries every delivery.
 */
export function createInboxNotifier(socketPath: string): ChannelNotifier {
  let socket: Socket | undefined
  let buffered = ""
  const waiting: {
    readonly id: string
    readonly settle: PromiseWithResolvers<void>
  }[] = []

  const fail = (error: Error): void => {
    for (const pending of waiting.splice(0)) pending.settle.reject(error)
  }

  const answer = (line: string): void => {
    const pending = waiting.shift()
    if (pending === undefined) return
    let parsed: InboxAnswer
    try {
      parsed = JSON.parse(line) as InboxAnswer
    } catch {
      pending.settle.reject(new Error(`the Legion inbox answered ${JSON.stringify(line)}`))
      return
    }
    if (parsed.ok === true && parsed.id === pending.id) pending.settle.resolve()
    else {
      pending.settle.reject(
        new Error(
          `the Legion inbox refused delivery ${pending.id}: ${parsed.error ?? `answered ${line}`}`,
        ),
      )
    }
  }

  const connected = (): Socket => {
    if (socket !== undefined && !socket.destroyed) return socket
    buffered = ""
    const opened = createConnection(socketPath)
    opened.setEncoding("utf8")
    opened.on("data", (chunk: string) => {
      buffered += chunk
      for (let end = buffered.indexOf("\n"); end >= 0; end = buffered.indexOf("\n")) {
        const line = buffered.slice(0, end)
        buffered = buffered.slice(end + 1)
        answer(line)
      }
    })
    opened.on("error", (error) =>
      fail(new Error(`the Legion inbox ${socketPath}: ${error.message}`)),
    )
    opened.on("close", () => {
      fail(new Error(`the Legion inbox ${socketPath} closed before it answered`))
      if (socket === opened) socket = undefined
    })
    socket = opened
    return opened
  }

  return {
    notification(notification: ChannelNotification): Promise<void> {
      const id = notification.eventId ?? randomUUID()
      const settle = Promise.withResolvers<void>()
      waiting.push({ id, settle })
      // `blocks` is additional: `content` is the message's text whatever a reader makes of the
      // blocks, so a bridge that does not know the field delivers the message as it always did.
      connected().write(
        `${JSON.stringify({
          id,
          content: notification.content,
          ...(notification.blocks === undefined ? {} : { blocks: notification.blocks }),
        })}\n`,
      )
      return settle.promise
    },
  }
}

export interface PaneCardInbox extends ChannelNotifier {
  readonly card: ChannelNotifier["notification"]
  /** Consume the expectation once, returning the rendered card from the observed row itself. */
  readonly take: (event: ModEvent) => string | undefined
  readonly move: (sessionId: string | undefined) => void
}

const PANE_CARD_PREFIX = "envoy:\n"
// The delivery queue sends one card at a time. Only acknowledged cards whose mod event has
// not arrived can accumulate here. Never keep their text, or keep waiting after a handover.
const PANE_CARD_LIMIT = 64
const PANE_CARD_ECHO_MS = 30_000

/** The bridge sends cards and people's input as SDK prompts. On 2.1.310 both can reach the mod as
 *  unclassified. Only the card writer splits the rendered text at its last newline; the bridge
 *  already rejoins blocks with newlines when matching its ACK. A person's one text block does
 *  not match even when it carries the exact same words. */
export function trackPaneCards(inbox: ChannelNotifier, sessionId: string): PaneCardInbox {
  type Expected = { readonly digest: string; expiry?: NodeJS.Timeout }
  let session: string | undefined = sessionId
  const waiting = new Set<Expected>()
  const remove = (entry: Expected): void => {
    waiting.delete(entry)
    clearTimeout(entry.expiry)
  }

  return {
    notification: (input) => inbox.notification(input),
    async card(input) {
      const { content } = input
      const split = content.lastIndexOf("\n")
      if (
        session === undefined ||
        !content.startsWith(PANE_CARD_PREFIX) ||
        split < PANE_CARD_PREFIX.length ||
        split === content.length - 1
      ) {
        await inbox.notification(input)
        return
      }
      const entry: Expected = { digest: createHash("sha256").update(content).digest("base64") }
      if (waiting.size === PANE_CARD_LIMIT) {
        const oldest = waiting.values().next().value
        if (oldest !== undefined) remove(oldest)
      }
      waiting.add(entry)
      try {
        await inbox.notification({
          ...input,
          blocks: [
            { type: "text", text: content.slice(0, split) },
            { type: "text", text: content.slice(split + 1) },
          ],
        })
      } catch (error) {
        remove(entry)
        throw error
      }
      // Claude already echoed the input. Its mod event may have come first, or may still be
      // queued behind an earlier event. The bridge itself can queue a delivery for much longer.
      if (waiting.has(entry)) {
        entry.expiry = setTimeout(() => remove(entry), PANE_CARD_ECHO_MS).unref()
      }
    },
    take(event) {
      if (
        waiting.size === 0 ||
        event.kind !== "append" ||
        event.door !== "prompt" ||
        event.origin.kind !== "unclassified" ||
        event.message.type !== "user" ||
        event.message.isMeta === true ||
        event.message.content.length !== 2
      ) {
        return undefined
      }
      const [head, tail] = event.message.content
      const first = head?.type === "text" ? head["text"] : undefined
      const last = tail?.type === "text" ? tail["text"] : undefined
      if (
        typeof first !== "string" ||
        !first.startsWith(PANE_CARD_PREFIX) ||
        typeof last !== "string" ||
        last === "" ||
        last.includes("\n")
      ) {
        return undefined
      }
      const digest = createHash("sha256").update(first).update("\n").update(last).digest("base64")
      for (const entry of waiting) {
        if (entry.digest !== digest) continue
        remove(entry)
        return `${first}\n${last}`
      }
      return undefined
    },
    move(next) {
      if (next === session) return
      session = next
      for (const entry of waiting) remove(entry)
    },
  }
}
