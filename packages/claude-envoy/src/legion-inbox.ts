import { createHash, randomUUID } from "node:crypto"
import { createConnection, type Socket } from "node:net"
import type { DeliveryCapability } from "@legion/contracts"
import type { ModContentBlock, ModEvent } from "../hooks/mod-protocol"
import type {
  ChannelNotification,
  ChannelNotificationOutcome,
  ChannelNotifier,
} from "./envoy-channel-server"

export const INBOX_VARIABLE = "LEGION_CLAUDE_INBOX"

export const INBOX_STOP_VARIABLE = "LEGION_CLAUDE_INBOX_STOP"

export const INBOX_CAPABILITIES = [
  "aside",
  "steer",
] as const satisfies readonly DeliveryCapability[]

const STOP_ANSWER_MS = 3_500
const WATCH_FIRST_ANSWER_MS = 3_500
const WATCH_RECONNECT_MS = 250
const MAX_ANSWER_CHARS = 64 * 1024

export type BridgeStopOutcome =
  | { readonly outcome: "stopped"; readonly withdrawn: readonly string[] }
  | { readonly outcome: "nothing" | "not_taken" }

export type BridgeTurn =
  | { readonly running: false }
  | { readonly running: true; readonly turn: string }

function isId(value: unknown): value is string {
  return typeof value === "string" && value.trim() !== ""
}

function answerFor(line: string, id: string): Record<string, unknown> {
  const parsed: unknown = JSON.parse(line)
  if (parsed === null || typeof parsed !== "object" || !("id" in parsed) || parsed.id !== id) {
    throw new Error(`the Legion inbox did not answer with id ${id}`)
  }
  return parsed as Record<string, unknown>
}

function connectInbox(
  socketPath: string,
  line: (text: string) => void,
  failed: (error: Error) => void,
): Socket {
  const socket = createConnection(socketPath)
  let buffered = ""
  let ended = false
  const fail = (error: Error): void => {
    if (ended) return
    ended = true
    socket.destroy()
    failed(error)
  }
  socket.setEncoding("utf8")
  socket.on("data", (chunk: string) => {
    if (socket.destroyed) return
    buffered += chunk
    try {
      for (let end = buffered.indexOf("\n"); end >= 0; end = buffered.indexOf("\n")) {
        if (end > MAX_ANSWER_CHARS) throw new Error("the Legion inbox answer is too long")
        const text = buffered.slice(0, end)
        buffered = buffered.slice(end + 1)
        line(text)
        if (socket.destroyed) return
      }
      if (buffered.length > MAX_ANSWER_CHARS) throw new Error("the Legion inbox answer is too long")
    } catch (error) {
      fail(error instanceof Error ? error : new Error(String(error)))
    }
  })
  socket.on("error", (error) => fail(new Error(`the Legion inbox ${socketPath}: ${error.message}`)))
  socket.on("close", () =>
    fail(new Error(`the Legion inbox ${socketPath} closed before it answered`)),
  )
  return socket
}

export type BridgeAdmissionCommand = "close" | "status" | "open"

export function bridgeAdmission(
  socketPath: string,
  command: BridgeAdmissionCommand,
): Promise<{ readonly closed: boolean; readonly turn_running: boolean }> {
  const id = randomUUID()
  const result = Promise.withResolvers<{ readonly closed: boolean; readonly turn_running: boolean }>()
  const socket = connectInbox(socketPath, (line) => {
    const answer = answerFor(line, id)
    const state = answer["admission"]
    if (answer["ok"] !== true || typeof state !== "object" || state === null ||
      !("closed" in state) || typeof state.closed !== "boolean" ||
      !("turn_running" in state) || typeof state.turn_running !== "boolean") {
      throw new Error("the Claude Code bridge did not confirm actor admission")
    }
    if ((command === "close" && !state.closed) || (command === "open" && state.closed)) {
      throw new Error("the Claude Code bridge did not change actor admission")
    }
    result.resolve({ closed: state.closed, turn_running: state.turn_running })
  }, result.reject)
  const timer = setTimeout(() => {
    result.reject(new Error("the Claude Code bridge did not answer actor admission"))
  }, 2_000)
  socket.write(`${JSON.stringify({ id, kind: "actor-admission", command })}\n`)
  return result.promise.finally(() => {
    clearTimeout(timer)
    socket.destroy()
  })
}

export function createInboxNotifier(socketPath: string): {
  notification(notification: ChannelNotification): Promise<ChannelNotificationOutcome>
} {
  interface Connection {
    readonly socket: Socket
    readonly waiting: {
      readonly id: string
      readonly settle: PromiseWithResolvers<ChannelNotificationOutcome>
    }[]
  }
  let current: Connection | undefined
  const connected = (): Connection => {
    if (current !== undefined && !current.socket.destroyed) return current
    const waiting: Connection["waiting"] = []
    const socket = connectInbox(
      socketPath,
      (line) => {
        const pending = waiting[0]
        if (pending === undefined) throw new Error("the Legion inbox sent an unsolicited answer")
        const answer = answerFor(line, pending.id)
        waiting.shift()
        if (answer["ok"] === true) pending.settle.resolve("taken")
        else if (answer["ok"] === false && answer["code"] === "withdrawn") {
          const reason = answer["error"]
          pending.settle.resolve({
            outcome: "withdrawn",
            reason:
              typeof reason === "string" && reason.trim() !== ""
                ? reason
                : "the bridge gave no reason",
          })
        } else {
          const reason = typeof answer["error"] === "string" ? answer["error"] : `answered ${line}`
          pending.settle.reject(
            new Error(`the Legion inbox refused delivery ${pending.id}: ${reason}`),
          )
        }
      },
      (error) => {
        if (current?.socket === socket) current = undefined
        for (const pending of waiting.splice(0)) pending.settle.reject(error)
      },
    )
    current = { socket, waiting }
    return current
  }

  return {
    notification(notification) {
      const id = notification.eventId ?? randomUUID()
      const settle = Promise.withResolvers<ChannelNotificationOutcome>()
      const connection = connected()
      connection.waiting.push({ id, settle })
      connection.socket.write(
        `${JSON.stringify({
          id,
          content: notification.content,
          blocks: notification.blocks,
          message: notification.messageId,
          carried: notification.carried,
        })}\n`,
      )
      return settle.promise
    },
  }
}

export function stopTurn(
  socketPath: string,
  turn: string,
  signal?: AbortSignal,
): Promise<BridgeStopOutcome> {
  if (!isId(turn)) return Promise.reject(new Error("a Legion inbox stop needs a turn id"))
  if (signal?.aborted === true) {
    return Promise.reject(new Error("the channel server is shutting down"))
  }
  const id = randomUUID()
  const result = Promise.withResolvers<BridgeStopOutcome>()
  const socket = connectInbox(
    socketPath,
    (line) => {
      const answer = answerFor(line, id)
      if (answer["ok"] !== true) {
        const reason = typeof answer["error"] === "string" ? answer["error"] : line
        throw new Error(`the Legion inbox refused the stop: ${reason}`)
      }
      const outcome = answer["outcome"]
      const withdrawn: unknown = answer["withdrawn"]
      if (outcome === "stopped" && Array.isArray(withdrawn) && withdrawn.every(isId)) {
        result.resolve({ outcome, withdrawn })
      } else if ((outcome === "nothing" || outcome === "not_taken") && withdrawn === undefined) {
        result.resolve({ outcome })
      } else {
        throw new Error("the Legion inbox answered the stop with an invalid outcome")
      }
    },
    result.reject,
  )
  const timer = setTimeout(() => result.resolve({ outcome: "not_taken" }), STOP_ANSWER_MS)
  const abort = (): void => result.reject(new Error("the channel server is shutting down"))
  signal?.addEventListener("abort", abort)
  socket.write(`${JSON.stringify({ id, kind: "stop", turn })}\n`)
  return result.promise.finally(() => {
    clearTimeout(timer)
    signal?.removeEventListener("abort", abort)
    socket.destroy()
  })
}

export function watchTurns(
  socketPath: string,
  report: (turn: BridgeTurn | undefined) => void,
  signal?: AbortSignal,
): () => void {
  let socket: Socket | undefined
  let firstAnswer: ReturnType<typeof setTimeout> | undefined
  let reconnect: ReturnType<typeof setTimeout> | undefined
  let hasState = false
  const open = (): void => {
    const id = randomUUID()
    const lost = (): void => {
      if (socket !== opened) return
      socket = undefined
      clearTimeout(firstAnswer)
      opened.destroy()
      reconnect = setTimeout(open, WATCH_RECONNECT_MS)
      if (hasState) {
        hasState = false
        report(undefined)
      }
    }
    const opened = connectInbox(
      socketPath,
      (line) => {
        const answer = answerFor(line, id)
        const running = answer["running"]
        const turn = answer["turn"]
        if (running === true && isId(turn)) {
          clearTimeout(firstAnswer)
          hasState = true
          report({ running, turn })
        } else if (running === false && turn === undefined) {
          clearTimeout(firstAnswer)
          hasState = true
          report({ running })
        } else {
          throw new Error("the Legion inbox answered the watch with an invalid turn state")
        }
      },
      lost,
    )
    socket = opened
    firstAnswer = setTimeout(lost, WATCH_FIRST_ANSWER_MS)
    opened.write(`${JSON.stringify({ id, kind: "turns" })}\n`)
  }
  const close = (): void => {
    signal?.removeEventListener("abort", close)
    clearTimeout(reconnect)
    clearTimeout(firstAnswer)
    const opened = socket
    socket = undefined
    opened?.destroy()
  }
  if (signal?.aborted !== true) {
    signal?.addEventListener("abort", close)
    open()
  }
  return close
}

export interface PaneCard {
  readonly text: string
  readonly dispatchMessageId?: string
}

export interface PaneCardInbox extends ChannelNotifier {
  readonly card: NonNullable<ChannelNotifier["card"]>
  readonly take: (event: ModEvent) => PaneCard | undefined
  readonly move: (sessionId: string | undefined) => void
}

const PANE_CARD_PREFIX = "envoy:\n"
const PANE_CARD_LIMIT = 64
const PANE_CARD_ECHO_MS = 30_000

export function paneCardText(content: readonly ModContentBlock[]): string | undefined {
  if (content.length !== 2) return undefined
  const [head, tail] = content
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
  return `${first}\n${last}`
}

export function trackPaneCards(inbox: ChannelNotifier, sessionId: string): PaneCardInbox {
  type Expected = {
    readonly digest: string
    readonly dispatchMessageId?: string
    expiry?: NodeJS.Timeout
  }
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
        return (await inbox.notification(input)) ?? undefined
      }
      const entry: Expected = {
        digest: createHash("sha256").update(content).digest("base64"),
        ...(input.dispatchMessageId === undefined
          ? {}
          : { dispatchMessageId: input.dispatchMessageId }),
      }
      if (waiting.size === PANE_CARD_LIMIT) {
        const oldest = waiting.values().next().value
        if (oldest !== undefined) remove(oldest)
      }
      waiting.add(entry)
      let outcome: ChannelNotificationOutcome | undefined
      try {
        outcome =
          (await inbox.notification({
            ...input,
            blocks: [
              { type: "text", text: content.slice(0, split) },
              { type: "text", text: content.slice(split + 1) },
            ],
          })) ?? undefined
      } catch (error) {
        remove(entry)
        throw error
      }
      if (waiting.has(entry)) {
        entry.expiry = setTimeout(() => remove(entry), PANE_CARD_ECHO_MS).unref()
      }
      return outcome
    },
    take(event) {
      if (
        waiting.size === 0 ||
        event.kind !== "append" ||
        event.door !== "prompt" ||
        event.origin.kind !== "unclassified" ||
        event.message.type !== "user" ||
        event.message.isMeta === true
      ) {
        return undefined
      }
      const text = paneCardText(event.message.content)
      if (text === undefined) return undefined
      const digest = createHash("sha256").update(text).digest("base64")
      for (const entry of waiting) {
        if (entry.digest !== digest) continue
        remove(entry)
        return entry.dispatchMessageId === undefined
          ? { text }
          : { text, dispatchMessageId: entry.dispatchMessageId }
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
