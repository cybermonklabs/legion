import { randomUUID } from "node:crypto"
import { createConnection, type Socket } from "node:net"
import type { DeliveryCapability } from "@legion/contracts"
import { rememberBoundedEntry } from "@legion/pi-shared/bounded-set"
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

// The bridge queues an input's report just before the input, on a writer of its own, so a report
// can trail its row; the bound also covers one watch reconnect (`WATCH_RECONNECT_MS`).
export const INPUT_REPORT_WAIT_MS = 1_000

// Many times the 64 lines the bridge holds for a client: a card queued behind a long turn becomes
// a row long after its line.
const PANE_RECORDS_MAX = 1_000

export type BridgeStopOutcome =
  | { readonly outcome: "stopped"; readonly withdrawn: readonly string[] }
  | { readonly outcome: "nothing" | "not_taken" }

export type BridgeTurn =
  | { readonly running: false }
  | { readonly running: true; readonly turn: string }

export type PaneLine =
  | { readonly kind: "send"; readonly dispatchMessageId: string }
  | { readonly kind: "card"; readonly dispatchMessageId?: string }
  | { readonly kind: "reminder" }

export type PaneRowSender = PaneLine | { readonly kind: "bridge" } | { readonly kind: "unrecorded" }

const BRIDGE: PaneRowSender = { kind: "bridge" }
const UNRECORDED: PaneRowSender = { kind: "unrecorded" }

type InputReport =
  | { readonly source: "inbox"; readonly line: string }
  | { readonly source: "bridge" }
  | { readonly source: "unknown" }

type AppendEvent = Extract<ModEvent, { kind: "append" }>

// Any client of the bridge's inbox can put in a row of this shape, so only the bridge's report of
// the row's input says who did.
export function isPaneInput(event: ModEvent): event is AppendEvent {
  return (
    event.kind === "append" &&
    (event.door === "prompt" || (event.door === "command" && event.submitted === true)) &&
    event.origin.kind === "unclassified" &&
    event.message.type === "user" &&
    event.message.isMeta !== true
  )
}

function isId(value: unknown): value is string {
  return typeof value === "string" && value.trim() !== ""
}

function answerFor(line: string, id: string, named = id): Record<string, unknown> {
  const parsed: unknown = JSON.parse(line)
  if (parsed === null || typeof parsed !== "object" || !("id" in parsed) || parsed.id !== id) {
    throw new Error(`the Legion inbox did not answer ${named} with its id`)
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

export interface InboxNotifier extends ChannelNotifier {
  notification(notification: ChannelNotification): Promise<ChannelNotificationOutcome>
  reminder(text: string, carried?: string): Promise<ChannelNotificationOutcome>
  watchInputs(signal?: AbortSignal): () => void
  senderOf(uuid: string): PaneRowSender
  reported(event: ModEvent): Promise<void> | undefined
}

export function createInboxNotifier(socketPath: string): InboxNotifier {
  interface Connection {
    readonly socket: Socket
    readonly waiting: {
      readonly id: string
      readonly label: string
      readonly settle: PromiseWithResolvers<ChannelNotificationOutcome>
    }[]
  }
  let current: Connection | undefined
  const lines = new Map<string, { readonly line: PaneLine; row?: string }>()
  const reports = new Map<string, InputReport>()
  const awaiting = new Map<string, { readonly promise: Promise<void>; readonly done: () => void }>()
  let watch: "off" | "opening" | "open" | "refused" = "off"
  const releaseAwaiting = (): void => {
    for (const { done } of [...awaiting.values()]) done()
  }

  const connected = (): Connection => {
    if (current !== undefined && !current.socket.destroyed) return current
    const waiting: Connection["waiting"] = []
    const socket = connectInbox(
      socketPath,
      (line) => {
        const pending = waiting[0]
        if (pending === undefined) throw new Error("the Legion inbox sent an unsolicited answer")
        const answer = answerFor(line, pending.id, pending.label)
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
            new Error(`the Legion inbox refused delivery ${pending.label}: ${reason}`),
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

  const write = (
    notification: ChannelNotification,
    record: PaneLine,
  ): Promise<ChannelNotificationOutcome> => {
    // Any client of the bus can read an Envoy event or Dispatch message id and write a line under
    // it, so only an id this process alone holds makes a report of it a report of this line.
    const id = randomUUID()
    rememberBoundedEntry(lines, id, { line: record }, PANE_RECORDS_MAX)
    const settle = Promise.withResolvers<ChannelNotificationOutcome>()
    const connection = connected()
    connection.waiting.push({
      id,
      label: notification.eventId ?? notification.messageId ?? id,
      settle,
    })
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
  }

  const noteReport = (answer: Record<string, unknown>): void => {
    const { line, source, uuid } = answer
    if (!isId(uuid)) return
    const report: InputReport =
      source === "bridge"
        ? { source: "bridge" }
        : source === "inbox" && isId(line)
          ? { line, source: "inbox" }
          : { source: "unknown" }
    rememberBoundedEntry(reports, uuid, report, PANE_RECORDS_MAX)
    if (report.source === "inbox") {
      const written = lines.get(report.line)
      // Every watching client sees a line's id and can write a line under it: only the first row
      // reported with it is this plugin's.
      if (written !== undefined) written.row ??= uuid
    }
    awaiting.get(uuid)?.done()
  }

  return {
    notification: (notification) =>
      write(
        notification,
        notification.messageId !== undefined
          ? { dispatchMessageId: notification.messageId, kind: "send" }
          : {
              kind: "card",
              ...(notification.dispatchMessageId === undefined
                ? {}
                : { dispatchMessageId: notification.dispatchMessageId }),
            },
      ),
    reminder: (text, carried) =>
      write({ content: text, ...(carried === undefined ? {} : { carried }) }, { kind: "reminder" }),
    watchInputs(signal) {
      let socket: Socket | undefined
      let firstAnswer: ReturnType<typeof setTimeout> | undefined
      let reconnect: ReturnType<typeof setTimeout> | undefined
      const open = (): void => {
        const id = randomUUID()
        let accepted = false
        watch = "opening"
        const lost = (): void => {
          if (socket !== opened) return
          socket = undefined
          clearTimeout(firstAnswer)
          opened.destroy()
          watch = "opening"
          reconnect = setTimeout(open, WATCH_RECONNECT_MS)
        }
        const opened = connectInbox(
          socketPath,
          (line) => {
            const answer = answerFor(line, id)
            if (accepted) {
              noteReport(answer)
              return
            }
            clearTimeout(firstAnswer)
            if (answer["ok"] === true) {
              accepted = true
              watch = "open"
              return
            }
            if (answer["ok"] !== false) {
              throw new Error("the Legion inbox answered the inputs watch with no ok")
            }
            // An older bridge refuses the watch: no report will come.
            socket = undefined
            opened.destroy()
            watch = "refused"
            releaseAwaiting()
          },
          lost,
        )
        socket = opened
        firstAnswer = setTimeout(lost, WATCH_FIRST_ANSWER_MS)
        opened.write(`${JSON.stringify({ id, kind: "inputs" })}\n`)
      }
      const close = (): void => {
        signal?.removeEventListener("abort", close)
        clearTimeout(reconnect)
        clearTimeout(firstAnswer)
        const opened = socket
        socket = undefined
        opened?.destroy()
        if (watch !== "refused") watch = "off"
        releaseAwaiting()
      }
      if (signal?.aborted !== true) {
        signal?.addEventListener("abort", close)
        open()
      }
      return close
    },
    senderOf(uuid) {
      const report = reports.get(uuid)
      if (report?.source === "bridge") return BRIDGE
      if (report?.source !== "inbox") return UNRECORDED
      const written = lines.get(report.line)
      return written?.row === uuid ? written.line : UNRECORDED
    },
    reported(event) {
      if (!isPaneInput(event) || reports.has(event.uuid)) return undefined
      if (watch !== "opening" && watch !== "open") return undefined
      const { uuid } = event
      const known = awaiting.get(uuid)
      if (known !== undefined) return known.promise
      const { promise, resolve } = Promise.withResolvers<void>()
      const done = (): void => {
        clearTimeout(timer)
        awaiting.delete(uuid)
        resolve()
      }
      const timer = setTimeout(done, INPUT_REPORT_WAIT_MS)
      awaiting.set(uuid, { done, promise })
      return promise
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
  readonly text?: string
  readonly dispatchMessageId?: string
}

export interface PaneCardInbox extends ChannelNotifier {
  readonly card: NonNullable<ChannelNotifier["card"]>
  readonly take: (event: ModEvent) => PaneCard | undefined
  readonly senderOf: InboxNotifier["senderOf"]
  readonly reported: InboxNotifier["reported"]
}

const PANE_CARD_PREFIX = "envoy:\n"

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

function rowText(content: readonly ModContentBlock[]): string {
  return content
    .flatMap((block) =>
      block.type === "text" && typeof block["text"] === "string" ? [block["text"]] : [],
    )
    .join("\n")
}

export function trackPaneCards(inbox: InboxNotifier): PaneCardInbox {
  return {
    notification: (input) => inbox.notification(input),
    card(input) {
      const { content } = input
      const split = content.lastIndexOf("\n")
      if (
        !content.startsWith(PANE_CARD_PREFIX) ||
        split < PANE_CARD_PREFIX.length ||
        split === content.length - 1
      ) {
        return inbox.notification(input)
      }
      return inbox.notification({
        ...input,
        blocks: [
          { type: "text", text: content.slice(0, split) },
          { type: "text", text: content.slice(split + 1) },
        ],
      })
    },
    take(event) {
      if (event.kind !== "append") return undefined
      const sender = inbox.senderOf(event.uuid)
      if (sender.kind === "send") return { dispatchMessageId: sender.dispatchMessageId }
      if (sender.kind !== "card") return undefined
      const text = paneCardText(event.message.content) ?? rowText(event.message.content)
      return sender.dispatchMessageId === undefined
        ? { text }
        : { dispatchMessageId: sender.dispatchMessageId, text }
    },
    senderOf: (uuid) => inbox.senderOf(uuid),
    reported: (event) => inbox.reported(event),
  }
}
