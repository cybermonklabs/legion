import { createHash, randomUUID } from "node:crypto"
import { createConnection, type Socket } from "node:net"
import type { DeliveryCapability } from "@legion/contracts"
import type { ChannelNotification, ChannelNotificationOutcome } from "./envoy-channel-server"

/**
 * The variable `legion claude-bridge` exports to Claude Code, and so to this server, naming its
 * inbox socket (`packages/daemon/internal/claudebridge/inbox.go`): in a Legion pane each Envoy
 * delivery goes there and the bridge sends it to Claude Code as a user turn, which is what makes
 * a person's own message a turn of the pane's own conversation.
 */
export const INBOX_VARIABLE = "LEGION_CLAUDE_INBOX"

/** A bridge reads stop and turns lines only when this variable names its own inbox socket. */
export const INBOX_STOP_VARIABLE = "LEGION_CLAUDE_INBOX_STOP"

/** A bridge guards a line that carries an attempt's own row id beside its message's tag
 *  (`legacy_uuid`) only when this variable names its own inbox socket: it writes no such line
 *  while a row or line of that tag, which an earlier release wrote, may be the same Send. */
export const INBOX_ATTEMPT_ROWS_VARIABLE = "LEGION_CLAUDE_INBOX_ATTEMPT_ROWS"

/**
 * The row ids the bridge's line of a person's Send, and of a card of that Send's attempt, carry.
 * On a bridge that guards them (`INBOX_ATTEMPT_ROWS_VARIABLE`), `attempt`: the attempt's own id
 * (`inboxAttemptUUID`), with the message's tag beside it as `legacy_uuid`. On any other bridge,
 * `message`: the message's tag alone (`inboxUserUUID`), as an earlier release wrote it, which that
 * bridge matches against an earlier release's row or queued line of the message and so writes
 * once. A row or answer under that tag can be any attempt's of the message.
 */
export type InboxRows = "attempt" | "message"

/** The bridge's answer that whether Claude Code has the Send cannot be told, and that the answer
 *  proves no write (`UserTurnState.legacyConflict`). A guarded bridge answers `legacy_unknown` for
 *  a line of an attempt's own id, and `superseded` for a line under the message's tag that came
 *  after one of an attempt's own id: it held the line back and wrote nothing, since an earlier
 *  release's row or line of its message, written or still waiting, may be the same Send. A bridge
 *  answers `transcript_unread` for a Send it wrote whose step ended without the Send's echo once
 *  no read of Claude Code's transcript has decided the Send within 30 s of that step's end,
 *  whether the reads failed or one never ended. It gives each later Send of that row id the same
 *  answer, and refuses a card of that row id plainly, without writing either, until a read that
 *  started after that step's end succeeds: it wrote the original line, and no such read confirmed
 *  it. It also answers `transcript_unread` for a Send queued before its first read of the
 *  transcript that succeeds, once no read has succeeded within 30 s of the Send's arrival: it
 *  never wrote that Send, and never writes it or a later Send of that row id. A line naming no
 *  Dispatch message, such as an agent's message or a card, gets a plain refusal at that bound
 *  instead. The bridge keeps it, writing it once where the first read that succeeds finds no row
 *  of it: one that started after its step's end, or, for a queued line, the read under way too. */
export class InboxLegacyConflictError extends Error {
  override readonly name = "InboxLegacyConflictError"

  constructor(
    id: string,
    readonly code: string,
    reason: string,
  ) {
    super(`the Legion inbox held delivery ${id} back (${code}): ${reason}`)
  }
}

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

/** A session's writer of lines into the bridge's inbox (`createInboxNotifier`). */
export interface InboxNotifier {
  /** The row ids it writes a line under (`InboxRows`), which its answers are read by. */
  readonly rows: InboxRows
  notification(notification: ChannelNotification): Promise<ChannelNotificationOutcome>
}

/**
 * Delivery answers come in input order on a persistent socket, which is reopened on next use
 * after a failure. An answer of `withdrawn` is final like `taken`, and carries the bridge's
 * reason; neither the relay ledger nor the inbox list should record that Claude Code saw the
 * message. A bridge's answer that whether Claude Code has the Send cannot be told
 * (`legacy_unknown`, `superseded`, `transcript_unread`) rejects with `InboxLegacyConflictError`.
 * Missing and refused answers still reject so the relay can send them again. `attemptRows` is
 * the value of `INBOX_ATTEMPT_ROWS_VARIABLE`: the bridge takes an attempt's own row ids (`rows`,
 * `InboxRows`) only where it names `socketPath` itself, since a value inherited from an older
 * bridge's parent advertises nothing.
 */
export function createInboxNotifier(
  socketPath: string,
  attemptRows: string | undefined,
): InboxNotifier {
  const rows: InboxRows = attemptRows === socketPath ? "attempt" : "message"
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
          if (
            answer["ok"] === false &&
            (answer["code"] === "legacy_unknown" ||
              answer["code"] === "superseded" ||
              answer["code"] === "transcript_unread")
          ) {
            pending.settle.reject(new InboxLegacyConflictError(pending.id, answer["code"], reason))
          } else {
            pending.settle.reject(
              new Error(`the Legion inbox refused delivery ${pending.id}: ${reason}`),
            )
          }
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
    rows,
    notification(notification) {
      const id = notification.eventId ?? randomUUID()
      let row: ReturnType<typeof inboxLineRows>
      try {
        row = inboxLineRows(notification, id, rows)
      } catch (error) {
        return Promise.reject(error)
      }
      const { uuid, legacy } = row
      const settle = Promise.withResolvers<ChannelNotificationOutcome>()
      const connection = connected()
      connection.waiting.push({ id, settle })
      // The text stays on every line. Older bridges ignore the optional blocks, message id and
      // legacy tag.
      connection.socket.write(
        `${JSON.stringify({
          id,
          uuid,
          ...(legacy === undefined ? {} : { legacy_uuid: legacy }),
          content: notification.content,
          blocks: notification.blocks,
          message: notification.messageId,
        })}\n`,
      )
      return settle.promise
    },
  }
}

/** A Dispatch message UUID stays its native UUID. Other event ids get one stable UUID. A row an
 *  earlier release wrote for a person's Send, or for a card of one, carries its message's UUID
 *  alone, which names no attempt. */
export function inboxUserUUID(id: string): string {
  if (/^[0-9a-f]{8}-[0-9a-f]{4}-[1-5][0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$/i.test(id)) {
    return id.toLowerCase()
  }
  const bytes = createHash("sha256").update(id).digest().subarray(0, 16)
  bytes[6] = ((bytes[6] ?? 0) & 0x0f) | 0x50
  bytes[8] = ((bytes[8] ?? 0) & 0x3f) | 0x80
  const hex = bytes.toString("hex")
  return `${hex.slice(0, 8)}-${hex.slice(8, 12)}-${hex.slice(12, 16)}-${hex.slice(16, 20)}-${hex.slice(20)}`
}

/** The most attempts of one message Dispatch stores (`message_deliveries.attempt`, a Postgres
 *  `int`), which is the most the low 31 bits of a row id hold. */
export const ATTEMPT_MAX = 0x7fff_ffff

/**
 * The native user row id of a person's Send of one Dispatch attempt, and of a card of that same
 * attempt (`ChannelNotification.nativeAttempt`), on a bridge that guards it (`InboxRows`): its
 * message's tag (`inboxUserUUID`) with the low 31 bits XORed with the attempt, every other bit,
 * the version and variant bits among them, as the tag has them. A row of one attempt is then
 * evidence of no other, and is never the tag itself. Every row id of one message is equal outside
 * the low 31 bits, which is how a guarded bridge finds an earlier release's row or line of the
 * message, also after a restart: a match of 91 random bits of a UUIDv4 message id, so another
 * message's row id matches by chance only. An attempt Dispatch could not store is refused, never
 * cut down to 31 bits.
 */
export function inboxAttemptUUID(
  attempt: NonNullable<ChannelNotification["nativeAttempt"]>,
): string {
  if (!Number.isInteger(attempt.attempt) || attempt.attempt < 1 || attempt.attempt > ATTEMPT_MAX) {
    throw new RangeError(
      `attempt ${attempt.attempt} of message ${attempt.messageId} is outside 1..${ATTEMPT_MAX}`,
    )
  }
  const tag = inboxUserUUID(attempt.messageId)
  const low = (Number.parseInt(tag.slice(-8), 16) ^ attempt.attempt) >>> 0
  return `${tag.slice(0, -8)}${low.toString(16).padStart(8, "0")}`
}

/** The row id the bridge writes the line of a person's Send of `attempt`, or of a card of that
 *  attempt, under on a bridge that takes `rows`: the attempt's own row id (`inboxAttemptUUID`) on
 *  a guarded bridge, and its message's tag (`inboxUserUUID`) on any other. The inbox notifier
 *  writes the line under it (`inboxLineRows`), and the router takes a row of that id alone as the
 *  Send's write (`./user-turn-router`). */
export function inboxLineUUID(
  attempt: NonNullable<ChannelNotification["nativeAttempt"]>,
  rows: InboxRows,
): string {
  return rows === "attempt" ? inboxAttemptUUID(attempt) : inboxUserUUID(attempt.messageId)
}

/** The row ids the bridge's line of `notification` carries on a bridge that takes `rows`, `id`
 *  being the id the bridge answers the line by: `uuid`, the row the bridge writes the line under
 *  (`inboxLineUUID` for a line of an attempt), and, beside an attempt's own row id, `legacy`, its
 *  message's tag (`inboxUserUUID`). */
export function inboxLineRows(
  notification: Pick<ChannelNotification, "nativeAttempt">,
  id: string,
  rows: InboxRows,
): { readonly uuid: string; readonly legacy?: string } {
  const attempt = notification.nativeAttempt
  if (attempt === undefined) return { uuid: inboxUserUUID(id) }
  const uuid = inboxLineUUID(attempt, rows)
  return rows === "attempt" ? { uuid, legacy: inboxUserUUID(attempt.messageId) } : { uuid }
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
