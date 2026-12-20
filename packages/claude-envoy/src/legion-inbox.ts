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

/**
 * The variable `legion claude-bridge` exports to Claude Code, and so to this server, naming its
 * inbox socket (`packages/daemon/internal/claudebridge/inbox.go`): in a Legion pane each Envoy
 * delivery goes there and the bridge sends it to Claude Code as a user turn, which is what makes
 * a person's own message a turn of the pane's own conversation.
 */
export const INBOX_VARIABLE = "LEGION_CLAUDE_INBOX"

/** A bridge reads stop and turns lines only when this variable names its own inbox socket. */
export const INBOX_STOP_VARIABLE = "LEGION_CLAUDE_INBOX_STOP"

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

/** The bridge bounds its interrupt to 3 s; allow another 0.5 s for the socket answer. */
const STOP_ANSWER_MS = 3_500
const WATCH_FIRST_ANSWER_MS = 3_500
const WATCH_RECONNECT_MS = 250
// The longest answer is a stop with 100 Dispatch message ids. Limit an unterminated or
// otherwise invalid line too, so a broken peer cannot hold memory while withholding its LF.
const MAX_ANSWER_CHARS = 64 * 1024

/**
 * How long a pane prompt that no report names yet waits for one before it is drawn without it
 * (`reported`). The bridge queues an input's report before it writes the input to Claude Code
 * (`InboxInputReport` in `packages/daemon/internal/claudebridge/inbox.go`), so the report trails
 * its row only where its own writer or this process's read of it was held up, while the row
 * crosses Claude Code and the mod's post first. The bound covers such a hold and a watch the
 * bridge closed and this process opens again (`WATCH_RECONNECT_MS` and one connect). It is also
 * what a row no report ever names, such as the pane's seeded `/rename`, holds the live view.
 */
export const INPUT_REPORT_WAIT_MS = 1_000

/** The most line records and input reports the pane's inbox keeps. A row arrives moments after its
 *  input; the bound keeps the record of a row Claude Code writes long after its line, such as a
 *  card the bridge queues behind a long turn, many times past the 64 lines the bridge holds for a
 *  client (`inboxPending`), and keeps the records from growing for the session's life. */
const PANE_RECORDS_MAX = 1_000

export type BridgeStopOutcome =
  | { readonly outcome: "stopped"; readonly withdrawn: readonly string[] }
  | { readonly outcome: "nothing" | "not_taken" }

export type BridgeTurn =
  | { readonly running: false }
  | { readonly running: true; readonly turn: string }

/** What this plugin wrote an inbox line as, kept under the line's own id: a person's Send, with the
 *  Dispatch message it is; an Envoy card or notice, with the Dispatch message it delivers where its
 *  delivery names one (`ChannelNotification`'s `dispatchMessageId`); or a phase reminder
 *  (`./legion-phase-hook`). */
export type PaneLine =
  | { readonly kind: "send"; readonly dispatchMessageId: string }
  | { readonly kind: "card"; readonly dispatchMessageId?: string }
  | { readonly kind: "reminder" }

/** Who put a pane row in, as this plugin's records name it: the line it wrote that the bridge
 *  reports the row's input came with, the bridge's own prompt (the daemon's task), or no record. */
export type PaneRowSender = PaneLine | { readonly kind: "bridge" } | { readonly kind: "unrecorded" }

const BRIDGE: PaneRowSender = { kind: "bridge" }
const UNRECORDED: PaneRowSender = { kind: "unrecorded" }

/** Who the bridge says put in the input a row's uuid names (`InboxInputReport`): an inbox line, by
 *  the id its client wrote it with, the bridge itself, or a source this build does not know. */
type InputReport =
  | { readonly source: "inbox"; readonly line: string }
  | { readonly source: "bridge" }
  | { readonly source: "unknown" }

type AppendEvent = Extract<ModEvent, { kind: "append" }>

/** Whether `event` is a row of the shape the bridge's inputs take in a pane: a user prompt Claude
 *  Code names no origin for, by the prompt door, or by the command door where it was submitted
 *  and opens with a command tag. Any client of the bridge's inbox can put such a row in, so only
 *  the bridge's report of the row's input says who did (`PaneRowSender`). */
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

/** The answer `line` is to the line written under `id`; an answer under any other id throws,
 *  naming the line as `named`. */
function answerFor(line: string, id: string, named = id): Record<string, unknown> {
  const parsed: unknown = JSON.parse(line)
  if (parsed === null || typeof parsed !== "object" || !("id" in parsed) || parsed.id !== id) {
    throw new Error(`the Legion inbox did not answer ${named} with its id`)
  }
  return parsed as Record<string, unknown>
}

/** Each socket owns its line buffer. Closing it ends those reads before a reconnect starts. */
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

/** The pane's inbox: the lines this plugin writes into the session and the record of each, and the
 *  bridge's report of each input it puts in, by which a row is named (`senderOf`). */
export interface InboxNotifier extends ChannelNotifier {
  /** Writes an Envoy line: a person's Send where the line names one (`messageId`), and otherwise
   *  a card or a notice. */
  notification(notification: ChannelNotification): Promise<ChannelNotificationOutcome>
  /** Writes a phase reminder (`./legion-phase-hook`), recorded as one. */
  reminder(text: string): Promise<ChannelNotificationOutcome>
  /** Opens the bridge's inputs watch until the disposer runs or `signal` aborts. */
  watchInputs(signal?: AbortSignal): () => void
  /** Who put in the row `uuid` names, by the bridge's report of its input and this plugin's record
   *  of the line that report names. A line this plugin did not write, whatever it says, a row
   *  after the first a line's id was reported with, an input no report names and a source this
   *  build does not know are all `unrecorded`. */
  senderOf(uuid: string): PaneRowSender
  /** Settles once the pane input `event` can be named: its report came, the watch was refused
   *  or closed, or `INPUT_REPORT_WAIT_MS` passed. Undefined where nothing is to wait for: a row of
   *  another shape (`isPaneInput`), one already reported, or no watch open. */
  reported(event: ModEvent): Promise<void> | undefined
}

/**
 * Delivery answers come in input order on a persistent socket, which is reopened on next use
 * after a failure. An answer of `withdrawn` is final like `taken`, and carries the bridge's
 * reason; neither the relay ledger nor the inbox list should record that Claude Code saw the
 * message. Missing and refused answers still reject so the relay can send them again.
 *
 * Each line goes under a fresh random id that only this process holds, never an Envoy event id or
 * a Dispatch message id, which any client of the bus can read and write to the inbox itself: so a
 * report naming the line is a report of this plugin's own line. The bridge reports each line's id
 * to every client that watches the inputs, which can write a line of its own under that id, so a
 * line's record names the first row a report gives that id, and no later one.
 */
export function createInboxNotifier(socketPath: string): InboxNotifier {
  interface Connection {
    readonly socket: Socket
    readonly waiting: {
      readonly id: string
      /** What an error names the line by: its Envoy event or Dispatch message where it has one. */
      readonly label: string
      readonly settle: PromiseWithResolvers<ChannelNotificationOutcome>
    }[]
  }
  let current: Connection | undefined
  /** What each line this plugin wrote was, and the uuid of the first row the bridge reported it
   *  came with. */
  const lines = new Map<string, { readonly line: PaneLine; row?: string }>()
  const reports = new Map<string, InputReport>()
  /** The pane inputs waiting for their report (`reported`), by the row's uuid. */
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
    const id = randomUUID()
    rememberBoundedEntry(lines, id, { line: record }, PANE_RECORDS_MAX)
    const settle = Promise.withResolvers<ChannelNotificationOutcome>()
    const connection = connected()
    connection.waiting.push({
      id,
      label: notification.eventId ?? notification.messageId ?? id,
      settle,
    })
    // The text stays on every line. Older bridges ignore the optional blocks and message id.
    connection.socket.write(
      `${JSON.stringify({
        id,
        content: notification.content,
        blocks: notification.blocks,
        message: notification.messageId,
      })}\n`,
    )
    return settle.promise
  }

  /** One line of the inputs watch after its acceptance: the report of one input. A line naming no
   *  uuid names no row, and is passed over. */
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
    reminder: (text) => write({ content: text }, { kind: "reminder" }),
    /**
     * The bridge answers the watch's line with ok, then reports each input it writes, the last
     * ones it wrote first (`InboxInputReport`). A lost socket is opened again at a fixed pace, and
     * the bridge sends the backlog again, which repeats reports harmlessly. An older bridge refuses
     * the line: no report will come, so nothing waits for one from then on.
     */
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

/** Never share a stop's socket with an earlier delivery that is still waiting to be taken. */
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

/**
 * Watch on its own socket. Only the initial snapshot is timed: no later update is due while
 * a turn's state is unchanged. A lost socket clears its last state and retries at a fixed pace.
 * The returned disposer closes the socket and cancels both the retry and initial-answer timers.
 */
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

/** What the pane's records name a row as where they name a line this plugin wrote as an Envoy
 *  card or a person's Send (`trackPaneCards`, `take`): a card's text, read back from the row
 *  itself, with the Dispatch message the card delivers where its delivery names one; or a Send,
 *  with the Dispatch message it is and no card text. */
export interface PaneCard {
  readonly text?: string
  readonly dispatchMessageId?: string
}

export interface PaneCardInbox extends ChannelNotifier {
  readonly card: NonNullable<ChannelNotifier["card"]>
  /** The card or Send the row `event` is, by the records (`InboxNotifier`'s `senderOf`). */
  readonly take: (event: ModEvent) => PaneCard | undefined
  readonly senderOf: InboxNotifier["senderOf"]
  readonly reported: InboxNotifier["reported"]
}

const PANE_CARD_PREFIX = "envoy:\n"

/** The text of a row of the shape the card writer gives a pane card (`trackPaneCards`, `card`):
 *  two text blocks, the first opening as a card does and the second one line, joined back at the
 *  newline the writer split the card at. Undefined for a row of any other shape. A person can
 *  send a row of this shape too, so the shape is no claim: `take` names a row by the bridge's
 *  report of its input, and a read of the transcript by the claim kept with the row's identity
 *  (`./claude-transcript`). Read with `startsWith` and one `includes`, forward only. */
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

/** The text blocks of a row joined, which a card row of any other shape than the card writer's is
 *  drawn as. */
function rowText(content: readonly ModContentBlock[]): string {
  return content
    .flatMap((block) =>
      block.type === "text" && typeof block["text"] === "string" ? [block["text"]] : [],
    )
    .join("\n")
}

/** The card writer of a pane, and its records. A card goes in as two text blocks split at its last
 *  newline, the shape a read of the transcript knows a card by (`paneCardText`). A card resolves
 *  with the inbox's outcome, so a withdrawal reaches the delivery queue as it does for any other
 *  line. */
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
