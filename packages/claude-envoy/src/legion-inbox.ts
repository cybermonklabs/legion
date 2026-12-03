import { randomUUID } from "node:crypto"
import { createConnection, type Socket } from "node:net"
import type { DeliveryCapability } from "@legion/contracts"
import type { ModContentBlock, ModEvent } from "../hooks/mod-protocol"
import { rememberBounded } from "./bounded-set"
import { claudeMidTurnMessage } from "./claude-rows"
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

const ATTACHMENT_ECHO_PREFIX = "[claude-envoy attachment:"
// Keep only correlation tokens, not the attachment data. The two mod event queues
// (`hooks/mod.ts` and `mod-link.ts`) can each hold 2048 events.
const RECENT_ATTACHMENT_WRITES = 4_096

interface InboxNotifier extends ChannelNotifier {
  isAttachmentEcho(event: Extract<ModEvent, { kind: "append" }>): boolean
}

/**
 * A notifier that writes each delivery to the bridge's inbox at `socketPath`, one JSON line
 * `{id, content}` (the envelope's `event_id`, else a fresh id; the rendered content), and resolves
 * once the bridge answers `{id, ok: true}`. A line whose delivery carries more than its text - a
 * person's own message and the pictures it embeds - also carries `blocks`, Claude Code's own
 * content blocks for it (INFRA-1026); `content` stays the text, so a bridge that does not know
 * the field delivers the message as it always did. An attachment card's text joins its native
 * text blocks with newlines, including the bridge-only marker, to match the Go bridge's echo
 * comparison. The bridge answers `ok` only when Claude Code re-emits the user message
 * (`--replay-user-messages`), once a step took it. A relayed frame is answered `done` then
 * and `nak` if the bridge cannot deliver it. An error answer, a closed socket or an answer
 * for another id rejects. The bridge answers one connection's lines in order, so one
 * connection, opened on first use and again after it closes, carries every delivery.
 */
export function createInboxNotifier(socketPath: string): InboxNotifier {
  let socket: Socket | undefined
  let buffered = ""
  const attachmentWrites = new Set<string>()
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
      let { content, blocks } = notification
      if (notification.attachmentCard === true) {
        const marker = `${ATTACHMENT_ECHO_PREFIX}${randomUUID()}]`
        // Register before sending. A mod event can arrive before or after the bridge's ack,
        // and the native prompt and the queued composer row can both echo this write.
        rememberBounded(attachmentWrites, marker, RECENT_ATTACHMENT_WRITES)
        const markedBlocks: ModContentBlock[] = [
          { type: "text", text: marker },
          ...notification.blocks,
        ]
        const text: string[] = []
        for (const block of markedBlocks) {
          if (block.type === "text" && typeof block["text"] === "string") text.push(block["text"])
        }
        content = text.join("\n")
        blocks = markedBlocks
      }
      connected().write(
        `${JSON.stringify({
          id,
          content,
          ...(blocks === undefined ? {} : { blocks }),
        })}\n`,
      )
      return settle.promise
    },
    isAttachmentEcho({ door, message }): boolean {
      if (attachmentWrites.size === 0 || (door !== "prompt" && door !== "delivery")) return false
      const text = message.content.find((block) => block.type === "text")?.["text"]
      if (typeof text !== "string") return false
      const projected =
        door === "delivery" && text.includes(ATTACHMENT_ECHO_PREFIX)
          ? (claudeMidTurnMessage(text) ?? text)
          : text
      if (!projected.startsWith(ATTACHMENT_ECHO_PREFIX)) return false
      const newline = projected.indexOf("\n")
      return attachmentWrites.has(newline === -1 ? projected : projected.slice(0, newline))
    },
  }
}
