import { createHash, randomUUID } from "node:crypto"
import { createConnection, type Socket } from "node:net"
import {
  type DeliveryCapability,
  DeliveryTakeReasonSchema,
  DeliveryTakeToolRecordSchema,
  RELAY_ATTEMPTS_BEFORE_FAILED,
  TAKEN_TOOL_NAME_MAX_BYTES,
  TAKEN_TOOL_NAMES_MAX,
} from "@legion/contracts"
import { messageFor } from "@legion/envoy-client/errors"
import { z } from "zod"
import type { ModContentBlock, ModEvent } from "../hooks/mod-protocol"
import { rememberBounded } from "./bounded-set"
import type {
  ChannelAnnouncement,
  ChannelHold,
  ChannelNotification,
  ChannelNotificationOutcome,
  ChannelNotifier,
} from "./envoy-channel-server"
import { inboxAttemptUUID, inboxUserUUID } from "./inbox-uuid"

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

/** A bridge answers a line marked `take_receipts` with a hold (`InboxHoldCode`), and writes its
 *  later `settled` and `refused` lines on a receipts connection, only when this variable names its
 *  own inbox socket: one inherited from an older bridge's parent advertises nothing. */
export const INBOX_RECEIPTS_VARIABLE = "LEGION_CLAUDE_INBOX_RECEIPTS"

/** A bridge reads a waiting line, the announcement of a frame that waits in the session's own queue
 *  (`ChannelNotifier.announce`): one this session hands Claude Code by another way than an inbox
 *  line, or one queued behind such a frame whose line is not written yet. It reads one only when
 *  this variable names its own inbox socket; one inherited from an older bridge's parent advertises
 *  nothing. */
export const INBOX_WAITING_VARIABLE = "LEGION_CLAUDE_INBOX_WAITING"

/**
 * The row ids the bridge's line of a person's Send, and of a card of that Send's attempt, carry.
 * On a bridge that guards them (`INBOX_ATTEMPT_ROWS_VARIABLE`), `attempt`: the attempt's own id
 * (`inboxAttemptUUID`), with the message's tag beside it as `legacy_uuid`. On any other bridge,
 * `message`: the line names the message's tag alone (`inboxUserUUID`), but a released bridge of
 * that kind ignores the tag and writes each line under a fresh uuid, so the tag guards nothing
 * against a second write of the Send. A row or answer under that tag can be any attempt's of the
 * message.
 */
export type InboxRows = "attempt" | "message"

/** The bridge's answer that whether Claude Code has the Send cannot be told, and that the answer
 *  proves no write (`UserTurnState.legacyConflict`). A guarded bridge answers `legacy_unknown` for
 *  a line of an attempt's own id, and `superseded` for a line under the message's tag that came
 *  after one of an attempt's own id: it held the line back and wrote nothing, since an earlier
 *  release's line of its message, written with no row found or still waiting, may be the same
 *  Send; where the transcript holds that line's row, it takes the attempt's line on it instead. A bridge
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

  /** `taken` is the bridge's report of a take whose transcript record is missing, on a
   *  `transcript_unread` answer whose take evidence other than its row proves
   *  (`InboxTakenReport`). */
  constructor(
    id: string,
    readonly code: string,
    reason: string,
    readonly taken?: InboxTakenReport,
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

/**
 * How long a stop waits for the bridge's answer. The stop line states it (`wait_ms`), and the
 * bridge bounds the stop to it less 0.5 s for the socket answer.
 */
const STOP_ANSWER_MS = 4_500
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

/** The bridge's answer `line`, which names the line it answers by that line's own id. */
function answerOf(line: string): Record<string, unknown> & { readonly id: string } {
  const parsed: unknown = JSON.parse(line)
  if (
    parsed === null ||
    typeof parsed !== "object" ||
    !("id" in parsed) ||
    typeof parsed.id !== "string"
  ) {
    throw new Error("the Legion inbox answered with no id")
  }
  return parsed as Record<string, unknown> & { readonly id: string }
}

function answerFor(line: string, id: string): Record<string, unknown> {
  const answer = answerOf(line)
  if (answer.id !== id) throw new Error(`the Legion inbox did not answer with id ${id}`)
  return answer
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

/** A bridge's answer to a marked line that holds it, neither taken nor refused: `undecided`, where
 *  no evidence decides the take yet; `take_unrecorded`, where the take is shown but its record
 *  cannot be saved yet; and `frame_unrecorded`, where an agent's message could not be recorded
 *  before its hand-over and the bridge keeps it in its own queue. */
export type InboxHoldCode = ChannelHold["code"]

/** A held delivery as the session's turn state saves it: its inbox id and its line's row id. */
export type InboxHold = readonly [id: string, uuid: string]

/** The lines the bridge holds unanswered (`InboxHoldCode`), as the session's turn state saves them
 *  beside its holds, and since when, in milliseconds since the epoch on this host's clock, its
 *  record shows at least one such line held without a break (`InboxReceipts.heldThrough`). */
export interface InboxHeldLines {
  readonly since: number
  readonly lines: readonly InboxHold[]
}

const InboxTakenReportSchema = z.object({
  reason: DeliveryTakeReasonSchema,
  tools: z
    .array(
      z
        .string()
        .min(1)
        .refine((name) => Buffer.byteLength(name) <= TAKEN_TOOL_NAME_MAX_BYTES),
    )
    .max(TAKEN_TOOL_NAMES_MAX)
    .exactOptional(),
  tool_record: DeliveryTakeToolRecordSchema.exactOptional(),
  turn_ended: z.boolean().exactOptional(),
  history_lost: z.boolean().exactOptional(),
})

/** The bridge's report of a take whose transcript record is missing, on a `transcript_unread`
 *  answer or line, or on a `taken` line: Claude Code took the Send, proved by evidence other than
 *  its row. The session posts it to Dispatch as the attempt's taken receipt in place of, or over,
 *  the cannot-tell reply (`DeliveryTake` in `@legion/contracts`, whose fields, words and limits it
 *  carries). A report past those limits, which Dispatch would refuse, reads as none, and the
 *  session posts the cannot-tell reply, or nothing over it. */
export type InboxTakenReport = z.output<typeof InboxTakenReportSchema>

/** Where a receipt-capable notifier saves its holds (`InboxReceipts.bind`). Each method that
 *  answers a promise resolves once what it changes is saved, and rejects where it cannot be: the
 *  notifier acknowledges a receipts line only after what the line changes is saved, since the
 *  bridge sends an acknowledged line no more, so an effect saved after the ack would be lost to a
 *  crash between them. An effect that rejects leaves its line unacknowledged, and the receipts
 *  connection is opened again, where the bridge sends the line once more. */
export interface InboxReceiptsHost {
  /** The holds the session's saved turn state lists, which a restarted plugin waits on. */
  readonly saved: readonly InboxHold[]
  /** The lines among them the bridge held unanswered as last saved, with since when. */
  readonly savedHeld?: InboxHeldLines | undefined
  /** Saves `holds`, and `held`, the lines among them the bridge holds unanswered, or undefined
   *  where it holds none. */
  save(holds: readonly InboxHold[], held: InboxHeldLines | undefined): Promise<void>
  /** Saves the take and the write-receipt retry before the bridge can retire its settled line. */
  saveTake(hold: InboxHold): Promise<void>
  /** Saves that Claude Code takes, or took, the line of a person's Send `hold` names under the row
   *  id `row`, not the line's own: Claude Code dropped the line at a Stop's cancel, and skips a
   *  line whose id it has read, so the bridge hands it over again under an id of its own. The
   *  bridge announces that id on a `rehand` line before it writes the line under it, and names it
   *  again (`row_uuid`) on the line's taken answer or its `settled` line. It resolves before the
   *  `rehand` line is acknowledged, so the bridge writes no row this session cannot map, and
   *  before the take is taken (`saveTake`, or the answer `taken`), so the take finds the row as
   *  the line's. */
  saveRow(hold: InboxHold, row: string): Promise<void>
  /** Takes the bridge's durable take of a line no frame of this process holds, including a line
   *  whose hold was lost at a restart. It resolves once a write-receipt retry is saved, or the
   *  receipt is already confirmed, so a crash after the ack loses no receipt. */
  settled(hold: InboxHold): Promise<void>
  /** Takes the bridge's `refused` line of such a hold, with its reason: evidence decided Claude
   *  Code did not take that line. `withdrawn` is true where the line says a Stop withdrew it, and
   *  `reason` is then the Stop's words; `drop` is the lasting drop the line names, where it names
   *  one. It resolves once what the refusal changes is saved: a watched Send's reply posted and
   *  recorded. */
  refused(
    hold: InboxHold,
    reason: string,
    withdrawn: boolean,
    drop: InboxDrop | undefined,
  ): Promise<void>
  /** Takes the bridge's `transcript_unread` line of any hold, with its reason: the bridge's take
   *  of the line is durable, and no sync has covered the Send's row, so whether its record
   *  survives a machine crash cannot be told. It resolves once the cannot-tell reply is recorded,
   *  or, where the line carries the bridge's report of the take (`taken`), the taken receipt, and
   *  the Send watched for the `settled` line the bridge sends once a sync covers the row. */
  unread(hold: InboxHold, reason: string, taken: InboxTakenReport | undefined): Promise<void>
  /** Takes the bridge's `taken` line of a hold, with its report of the take (`taken`): evidence
   *  other than the Send's row, its echo or a result naming it alone, proved the take after the
   *  bridge's `transcript_unread` answer or line of the Send went out, which told nothing of it.
   *  It resolves once the taken receipt is posted, or nothing is left to post, since the bridge
   *  sends the line again on each receipts connection until its ack. The Send stays watched for
   *  the `settled` line a sync of its row sends, whose write receipt replaces the taken one. */
  taken(hold: InboxHold, taken: InboxTakenReport): Promise<void>
  /** Takes the bridge's `handoff` line of a person's Send `hold` names: the bridge hands the line
   *  to Claude Code once this session acknowledges it. It resolves once Dispatch holds the Send's
   *  handoff record, or the Send may go with none, and the notifier acknowledges the line only then.
   *  It resolves `wait` where Dispatch has not taken the record and the Send waits for it: the
   *  notifier asks again after `HANDOFF_RETRY_MS`, each wait doubling up to
   *  `RECEIPTS_BACKOFF_MAX_MS`, with the line's ack pending and the receipts connection open, so
   *  its other lines keep their acks. It resolves `refused` where Dispatch refused the record for
   *  good: the notifier then acknowledges the line `handoff_refused` (`handoffRefusedAck`), and the
   *  bridge retires it, never handing it to Claude Code. One that rejects leaves the line
   *  unacknowledged, and it comes again on the reopened connection. */
  handedOver(hold: InboxHold): Promise<"refused" | "wait" | undefined>
}

export interface InboxReceipts {
  /** Saves through `host` from now on, and waits on the holds it saved. */
  bind(host: InboxReceiptsHost): void
  /** Writes the line of the person's Send of `attempt` once more, under the same ids, marked
   *  `row_seen`: this session recorded Claude Code's own row of it, and no take of its line
   *  reached it. The bridge never hands such a line to Claude Code, and answers it as it answers
   *  any marked line: taken from its journal or a read of the transcript that finds the row, or
   *  held until a settled line takes it. The line carries no content, so a bridge that predates
   *  the mark refuses it as malformed and hands nothing over. */
  rowSeen(
    attempt: NonNullable<ChannelNotification["nativeAttempt"]>,
  ): Promise<ChannelNotificationOutcome>
  /** Whether this session's record shows the bridge holding at least one of its lines unanswered
   *  without a break from `from` to `to`, each in milliseconds since the epoch on this host's clock
   *  and `to` no later than now: in the span that still runs, which a restart keeps, or in the
   *  latest one that ended. A line the bridge answered taken or `transcript_unread`, which this
   *  session only watches, is held no more. */
  heldThrough(from: number, to: number): boolean
}

/** The bridge's third refusal of a held delivery: it drops the frame, and the session is told.
 *  `drop` is the lasting drop that refusal names (`InboxDrop`), where it names one. */
export class InboxGiveUpError extends Error {
  override readonly name = "InboxGiveUpError"

  constructor(
    id: string,
    reason: string,
    readonly drop?: InboxDrop,
  ) {
    super(`the Legion bridge gave up delivery ${id} at its third refusal: ${reason}`)
  }
}

/** The bridge's refusal of a marked person's Send that it could not record before its hand-over
 *  (`frame_unrecorded`): it handed nothing over and keeps no line of it, so the relay offers the
 *  frame again until the bridge records and takes it, or a Stop withdraws it. While its record
 *  cannot be saved the bridge refuses every offer so, which says nothing of the Send itself, so
 *  the refusal counts toward no give-up. */
export class InboxUnrecordedSendError extends Error {
  override readonly name = "InboxUnrecordedSendError"

  constructor(id: string, reason: string) {
    super(`the Legion inbox refused delivery ${id}: ${reason}`)
  }
}

/** The bridge took a person's Send's line under a row id of its own, and the host could not save
 *  that row (`InboxReceiptsHost.saveRow`): Claude Code has the Send, and the bridge's settled line
 *  of the take names that row again. */
export class InboxRowUnsavedError extends Error {
  override readonly name = "InboxRowUnsavedError"

  constructor(id: string, cause: unknown) {
    super(
      `the Legion bridge took delivery ${id}, whose row could not be saved: ${messageFor(cause)}`,
      {
        cause,
      },
    )
  }
}

/** A line written on a connection to the bridge that ended before the bridge answered it. The
 *  bridge reads each line as it comes and keeps it queued whatever becomes of the connection, so
 *  it may still hand the line to Claude Code: the relay offers the frame again, and the failure
 *  counts toward no give-up. A connection that never opened carried no line to the bridge, and its
 *  failure rejects as itself. */
export class InboxUnansweredError extends Error {
  override readonly name = "InboxUnansweredError"

  constructor(id: string, cause: Error) {
    super(`the connection ended before the bridge answered delivery ${id}: ${cause.message}`, {
      cause,
    })
  }
}

/** The words a released `legion claude-bridge` answers a line it wrote with, where Claude Code ended
 *  the step before echoing the line (v30 `bridge.go:76`, `errNotTaken`). That bridge sends no code
 *  with them, so only these exact words tell this answer, after which the line may have run, from
 *  a refusal that wrote nothing. */
export const RELEASED_NOT_TAKEN = "Claude Code ended the step without taking the delivery"

/** The bridge's refusal of a line in `RELEASED_NOT_TAKEN`'s exact words, with no code. Beside a
 *  released bridge the line may have run, as one the bridge left unanswered may; beside a bridge
 *  that journals its lines the same words follow a proved non-take, and read as any refusal does. */
export class InboxNotTakenError extends Error {
  override readonly name = "InboxNotTakenError"

  constructor(id: string) {
    super(`the Legion inbox refused delivery ${id}: ${RELEASED_NOT_TAKEN}`)
  }
}

/** The lasting drop a bridge names on its answer that Claude Code did not take a line, or on the
 *  `refused` line of a held one (`drop`): `hook`, where a `UserPromptSubmit` hook dropped the line
 *  from Claude Code's queue or blocked it at its turn's start, and `prompt_check`, where Claude Code
 *  refused it at its prompt check. Claude Code never runs such a line again. An older bridge names
 *  none, and a kind this plugin does not know reads as none. */
export type InboxDrop = "hook" | "prompt_check"

function lastingDrop(value: unknown): InboxDrop | undefined {
  return value === "hook" || value === "prompt_check" ? value : undefined
}

/** The bridge's refusal of a line Claude Code dropped for good (`InboxDrop`), which reads as any
 *  refusal does, and counts toward the give-up. */
export class InboxDropError extends Error {
  override readonly name = "InboxDropError"

  constructor(
    id: string,
    readonly drop: InboxDrop,
    reason: string,
  ) {
    super(`the Legion inbox refused delivery ${id}: ${reason}`)
  }
}

const RECEIPTS_RECONNECT_MS = 250
/** The longest wait before the receipts connection reopens while what its lines change cannot be
 *  saved: each failure in a row doubles the wait from `RECEIPTS_RECONNECT_MS`, up to this. It caps
 *  the wait between the tries of a handoff record too (`HANDOFF_RETRY_MS`). */
export const RECEIPTS_BACKOFF_MAX_MS = 30_000
/**
 * The first wait before a handoff record that Dispatch did not take is asked again; each wait after
 * it doubles, up to `RECEIPTS_BACKOFF_MAX_MS`. During a rolling deploy an early try soon reaches a
 * newer replica, a Dispatch that cannot take the record meanwhile gets at most two tries a minute
 * from a session, and a held Send goes within that cap of Dispatch taking records again.
 */
export const HANDOFF_RETRY_MS = 1_000
/** The refusal numbers remembered, so a refused line the bridge sends again after a lost
 *  acknowledgement counts once: each held delivery is refused at most
 *  `RELAY_ATTEMPTS_BEFORE_FAILED` times, the refusal at which the bridge drops it and the session
 *  gives it up, and a session holds far fewer than a thousand. */
const REFUSALS_REMEMBERED = 3_000

/** What the plugin reads on its receipts connection beyond `settled` and `refused`, which its
 *  opening line lists, so the bridge sends nothing else to a plugin that lists nothing. */
const RECEIPTS_READS = ["transcript_unread", "taken", "rehand", "handoff"] as const

export const ReceiptLineSchema = z.discriminatedUnion("kind", [
  z.object({
    kind: z.literal("settled"),
    id: z.string().min(1),
    uuid: z.string().min(1),
    row_uuid: z.string().min(1).optional(),
  }),
  z.object({
    kind: z.literal("refused"),
    id: z.string().min(1),
    uuid: z.string().min(1),
    count: z.number().int().positive(),
    error: z.string().optional(),
    withdrawn: z.boolean().optional(),
    drop: z.string().optional(),
  }),
  z.object({
    kind: z.literal("transcript_unread"),
    id: z.string().min(1),
    uuid: z.string().min(1),
    error: z.string().optional(),
    // A report Dispatch would refuse reads as none, rather than failing the line, which the bridge
    // would then send again on every receipts connection.
    taken: InboxTakenReportSchema.optional().catch(undefined),
  }),
  z.object({
    kind: z.literal("taken"),
    id: z.string().min(1),
    uuid: z.string().min(1),
    taken: InboxTakenReportSchema.optional().catch(undefined),
  }),
  z.object({
    kind: z.literal("handoff"),
    id: z.string().min(1),
    uuid: z.string().min(1),
  }),
  z.object({
    kind: z.literal("rehand"),
    id: z.string().min(1),
    uuid: z.string().min(1),
    row_uuid: z.string().min(1),
  }),
])
export type ReceiptLine = z.infer<typeof ReceiptLineSchema>

/** The acknowledgement this session writes of the bridge's receipts line `line`: by its delivery
 *  and attempt, its kind, and for a `refused` line its refusal number. */
export function receiptAck(line: ReceiptLine) {
  return {
    kind: "ack",
    id: line.id,
    uuid: line.uuid,
    of: line.kind,
    ...(line.kind === "refused" ? { count: line.count } : {}),
  }
}

/** The acknowledgement this session writes of the bridge's `handoff` line `line` in place of
 *  `receiptAck`'s where Dispatch refused the Send's handoff record for good: the bridge retires the
 *  line and answers it refused, and Claude Code never gets it. A bridge that reads no such ack holds
 *  the line, since it writes a line only on its `handoff` ack. */
export function handoffRefusedAck(line: Extract<ReceiptLine, { kind: "handoff" }>) {
  return { kind: "ack", id: line.id, uuid: line.uuid, of: "handoff_refused" }
}

/** The code of a bridge's answer that holds a line, or undefined. A person's Send (`person`) is
 *  never held unrecorded: the bridge keeps no line of it and refuses it
 *  (`InboxUnrecordedSendError`). */
function holdCode(code: unknown, person: boolean): InboxHoldCode | undefined {
  if (code === "undecided" || code === "take_unrecorded") return code
  if (code === "frame_unrecorded" && !person) return code
  return undefined
}

/** The row id `row_uuid` names beside a line's own `uuid`, where Claude Code took the line under
 *  another (`InboxReceiptsHost.saveRow`); undefined where the line was taken under its own. */
function rehandedRow(row: unknown, uuid: string): string | undefined {
  return typeof row === "string" && row !== "" && row !== uuid ? row : undefined
}

/** The error a refused line rejects with; `markedSend` is a line of a person's Send marked
 *  `take_receipts`. */
export function refusal(
  id: string,
  answer: Record<string, unknown>,
  line: string,
  markedSend = false,
): Error {
  const reason = typeof answer["error"] === "string" ? answer["error"] : `answered ${line}`
  const code = answer["code"]
  if (
    answer["ok"] === false &&
    (code === "legacy_unknown" || code === "superseded" || code === "transcript_unread")
  ) {
    const taken = InboxTakenReportSchema.safeParse(answer["taken"])
    return new InboxLegacyConflictError(id, code, reason, taken.success ? taken.data : undefined)
  }
  if (markedSend && answer["ok"] === false && code === "frame_unrecorded") {
    return new InboxUnrecordedSendError(id, reason)
  }
  const drop = lastingDrop(answer["drop"])
  if (answer["ok"] === false && drop !== undefined) return new InboxDropError(id, drop, reason)
  if (answer["ok"] === false && code === undefined && reason === RELEASED_NOT_TAKEN) {
    return new InboxNotTakenError(id)
  }
  return new Error(`the Legion inbox refused delivery ${id}: ${reason}`)
}

/** A session's writer of lines into the bridge's inbox (`createInboxNotifier`). */
export interface InboxNotifier {
  /** The row ids it writes a line under (`InboxRows`), which its answers are read by. */
  readonly rows: InboxRows
  /** Present only where the bridge takes receipts (`INBOX_RECEIPTS_VARIABLE`). */
  readonly receipts?: InboxReceipts | undefined
  /** The bridge keeps the lines in its own queue, in the order they are written, and holds and
   *  reports a line behind one Claude Code has not decided (`ChannelNotifier.queuesLines`). */
  readonly queuesLines?: true
  /** Present only where the bridge reads waiting lines (`INBOX_WAITING_VARIABLE`). */
  readonly announce?: (frame: ChannelAnnouncement) => () => void
  notification(notification: ChannelNotification): Promise<ChannelNotificationOutcome>
}

export interface InboxNotifierOptions {
  /** Ends the receipts connection and its reconnects. */
  readonly signal?: AbortSignal
  readonly log?: (text: string) => void
  /** Reopens the receipts connection after `ms`, and answers how to cancel that: `setTimeout`
   *  unless a test names another. */
  readonly reopenAfter?: (reopen: () => void, ms: number) => () => void
  /** Asks a handoff record the host answered `wait` again after `ms`, and answers how to cancel
   *  that (`InboxReceiptsHost.handedOver`): `setTimeout` unless a test names another. */
  readonly retryHandoffAfter?: (retry: () => void, ms: number) => () => void
  /** The value of `INBOX_WAITING_VARIABLE`: the notifier announces waiting frames only where it
   *  names the inbox socket itself. */
  readonly waiting?: string | undefined
  /** This host's clock, in milliseconds since the epoch, which times the bridge's hold of this
   *  session's lines (`InboxReceipts.heldThrough`): `Date.now` unless a test names another. */
  readonly now?: () => number
}

function reopenWithTimer(reopen: () => void, ms: number): () => void {
  const timer = setTimeout(reopen, ms)
  return () => clearTimeout(timer)
}

/**
 * Delivery answers come in input order on a persistent socket, which is reopened on next use
 * after a failure. An answer of `withdrawn` is final like `taken`, and carries the bridge's
 * reason; neither the relay ledger nor the inbox list should record that Claude Code saw the
 * message. A bridge's answer that whether Claude Code has the Send cannot be told
 * (`legacy_unknown`, `superseded`, `transcript_unread`) rejects with `InboxLegacyConflictError`.
 * Missing and refused answers still reject so the relay can send them again; a refusal that names
 * Claude Code's lasting drop of the line (`drop`) rejects with `InboxDropError`. `attemptRows` is
 * the value of `INBOX_ATTEMPT_ROWS_VARIABLE`: the bridge takes an attempt's own row ids (`rows`,
 * `InboxRows`) only where it names `socketPath` itself, since a value inherited from an older
 * bridge's parent advertises nothing. A person's Send's line gives the time of its frame's
 * envelope (`published_at`, `ChannelNotification.publishedAt`), and a card's line the time Envoy's
 * stream stored its frame (`stored_at`, `ChannelNotification.storedAt`).
 *
 * `receipts` is the value of `INBOX_RECEIPTS_VARIABLE`, and is read the same way. Where it names
 * `socketPath`, each line is marked `take_receipts`, and a hold (`InboxHoldCode`) resolves as a
 * `ChannelHold`: no refusal, so nothing counts toward the give-up, and the delivery stays owned and
 * not yet known until a `settled` line takes it or a `refused` line refuses it. While any is held a
 * receipts connection stays open, reopened whenever it closes, and each line on it is
 * applied once per delivery and refusal number, and acknowledged only once the host has saved what
 * it changes (`InboxReceiptsHost`): a take, a refusal's reply, a hold's end. The bridge keeps a
 * `frame_unrecorded` frame in its own queue and hands it over again after a refusal below the
 * third, so it stays held; after a refusal of any other hold the bridge holds nothing, so the hold
 * rejects as an inbox refusal does, and the relay sends the frame again. A third refusal rejects
 * with `InboxGiveUpError`. A new bridge may hold no `frame_unrecorded` frame at all, so each is
 * written again, byte for byte, whenever a receipts connection opens; a bridge that holds it
 * answers from what it holds and hands nothing over twice. While the bridge holds any line, the
 * notifier keeps since when one has been held without a break, and saves that time with the held
 * lines, so a restart that restores them keeps it; it also keeps the latest such span that ended
 * (`InboxReceipts.heldThrough`). A frame whose wait such a span covers says so on its late accept
 * (`waitedBehindBridge` in `@legion/pi-shared/accept-user-turn`). A person's Send answered
 * `frame_unrecorded` is held by neither side: it rejects with `InboxUnrecordedSendError`. A
 * person's Send answered `transcript_unread` rejects with `InboxLegacyConflictError` too, and is
 * watched: a hold with no `ChannelHold`, saved as any hold is, whose later `settled` or `refused`
 * line, sent once the bridge's later evidence decides its attempt, goes to the host's `settled` or
 * `refused`. A bridge that sends no such line leaves the watch, and its receipts connection, open.
 * Before its settled line, the bridge sends a `taken` line of such a watch, or of a hold whose
 * `transcript_unread` line went out, where its echo or a result naming it alone proves the take
 * only after that answer or line: its report goes to the host's `taken`, after what that line
 * changes is saved, and the watch stays for the settled line.
 * A line that hands a person's Send over and is answered taken is watched the same way, for the
 * `settled` line the bridge sends of that take, which goes to the host's `settled` too: only that
 * line proves the Send's write where Claude Code reports no row of it. A line `receipts.rowSeen`
 * writes is answered as a person's Send's line is. A line that hands a
 * person's Send over is also marked `rehand_uuid` there: the bridge may hand it over again under a
 * row id of its own, which it announces on a `rehand` line, and writes the line under only once
 * the host saved it (`InboxReceiptsHost.saveRow`) and the line is acknowledged; it names it again
 * as `row_uuid` on the taken answer of the Send's line, a `row_seen` line's among them, or on its
 * `settled` line, which the host saves before the take. Since the bridge can announce only on a
 * receipts connection, one also stays open while such a line waits for its answer. The bridge may
 * hand a line without the mark over again under a row id of its own once Claude Code dropped it
 * for good, and announces no such row id.
 */
export function createInboxNotifier(
  socketPath: string,
  attemptRows: string | undefined,
  receiptsVariable?: string,
  options: InboxNotifierOptions = {},
): InboxNotifier {
  const {
    signal,
    log,
    reopenAfter = reopenWithTimer,
    retryHandoffAfter = reopenWithTimer,
  } = options
  const rows: InboxRows = attemptRows === socketPath ? "attempt" : "message"
  const takesReceipts = receiptsVariable === socketPath
  const announces = options.waiting === socketPath
  interface Waiting {
    readonly id: string
    answered(answer: Record<string, unknown>, line: string): void
    failed(error: Error): void
  }
  /** A connection that carries delivery lines, and the lines on it that wait for their answers,
   *  oldest first. */
  interface Connection {
    readonly socket: Socket
    readonly waiting: Waiting[]
  }
  interface Hold {
    readonly id: string
    readonly uuid: string
    /** Undefined for a hold no frame here holds: one restored from the saved turn state, or a
     *  watch of a person's Send answered taken or `transcript_unread`. */
    code: InboxHoldCode | undefined
    /** The exact line of a `frame_unrecorded` frame, which `resubmit` writes again. */
    line: string | undefined
    readonly decisions: PromiseWithResolvers<"taken">[]
    /** The save of the bridge's `transcript_unread` line of this hold, which its `settled` line
     *  waits for (`unread`). */
    unread: Promise<void> | undefined
    /** The bridge holds this line unanswered (`InboxHoldCode`), or held it as the turn state last
     *  saved it: the held span counts such a hold, and never a watch. */
    held: boolean
  }
  let current: Connection | undefined
  const holds = new Map<string, Hold>()
  /** Each refusal applied, as `holdKey` and its number. */
  const refusals = new Set<string>()
  /** The refusals being applied, by the same key, so a copy of one read meanwhile is acknowledged
   *  only once that refusal is saved. */
  const applyingRefusals = new Map<string, Promise<void>>()
  /** How many lines read wait for what they change to be saved before their ack. */
  let applying = 0
  let host: InboxReceiptsHost | undefined
  let receipts: Socket | undefined
  /** Cancels the pending reopening of the receipts connection, if one is pending. */
  let reconnect: (() => void) | undefined
  /** The tries of the handoff record of each bridge's handoff line that have not ended, by
   *  `holdKey`: the bridge sends the line again on each receipts connection it opens, and that
   *  line waits for the same tries (`handoffRecorded`). */
  const handoffs = new Map<string, Promise<"refused" | undefined>>()
  /** Cancels each pending wait before a handoff record is asked again. */
  const handoffRetries = new Set<() => void>()
  /** How many effects in a row failed to save since the last ack after one (`acknowledgeAfter`):
   *  the receipts connection reopens after a wait that doubles with each, and the failing state
   *  is logged once as it starts and once as it ends. */
  let failures = 0
  /** The lines marked `rehand_uuid` that wait for their answer, by `holdKey`, each with what
   *  settles once that answer is applied. The bridge may announce any of them handed over again
   *  (`rehand`), and a receipts line of one that comes before the answer, on the other connection,
   *  waits for it (`receiptLine`). */
  const unanswered = new Map<string, Promise<void>[]>()
  const receiptsNeeded = (): boolean => holds.size > 0 || unanswered.size > 0
  const holdKey = (id: string, uuid: string): string => `${id}\n${uuid}`
  const now = options.now ?? Date.now
  /** How many holds are `held`, since when at least one has been without a break, and the latest
   *  such span that ended. */
  let heldLines = 0
  let heldSince: number | undefined
  // Only the latest ended span is kept: a frame whose wait an earlier one covered, as where another
  // span began and ended before its accept, states no hold, and keeps the outcome a plugin without
  // this record gives.
  let heldEnded: { readonly since: number; readonly until: number } | undefined

  /** Marks whether the bridge holds `hold`'s line unanswered, keeping the held span, and answers
   *  whether that changed. */
  const markHeld = (hold: Hold, held: boolean): boolean => {
    if (hold.held === held) return false
    hold.held = held
    heldLines += held ? 1 : -1
    if (heldLines > 0) heldSince ??= now()
    else if (heldSince !== undefined) {
      heldEnded = { since: heldSince, until: now() }
      heldSince = undefined
    }
    return true
  }

  const save = (): Promise<void> => {
    if (host === undefined) return Promise.resolve()
    const all = [...holds.values()]
    const lines = all.filter((hold) => hold.held).map(({ id, uuid }): InboxHold => [id, uuid])
    return host.save(
      all.map(({ id, uuid }): InboxHold => [id, uuid]),
      heldSince === undefined ? undefined : { since: heldSince, lines },
    )
  }

  /** Saves a hold that begins, which no line waits on: the next save holds the hold again. */
  const saveUnawaited = (): void => {
    void save().catch((error: unknown) => {
      log?.(`could not save the Legion inbox's held deliveries: ${messageFor(error)}`)
    })
  }

  /** Once nothing is held, no marked line waits for its answer and no line read waits for its
   *  ack, ends the receipts connection, after the lines already read are acknowledged. */
  const closeIfIdle = (): void => {
    queueMicrotask(() => {
      if (receiptsNeeded() || applying > 0) return
      reconnect?.()
      reconnect = undefined
      const open = receipts
      receipts = undefined
      open?.end()
    })
  }

  /** Ends `hold`: taken, or rejected with `error`, and resolves once the holds without it are
   *  saved. */
  const end = (hold: Hold, error?: Error): Promise<void> => {
    markHeld(hold, false)
    holds.delete(holdKey(hold.id, hold.uuid))
    for (const decision of hold.decisions) {
      if (error === undefined) decision.resolve("taken")
      else decision.reject(error)
    }
    closeIfIdle()
    return save()
  }

  const connected = (): Connection => {
    if (current !== undefined && !current.socket.destroyed) return current
    const waiting: Waiting[] = []
    let opened = false
    const socket = connectInbox(
      socketPath,
      (line) => {
        // The bridge answers each line by its own id (`InboxAnswer`), so an answer is paired with
        // the oldest line of that id still waiting here, whatever was written after that line:
        // the queue writes each line before the one ahead of it is answered.
        const answer = answerOf(line)
        const at = waiting.findIndex((pending) => pending.id === answer.id)
        if (at < 0) {
          throw new Error(`the Legion inbox answered ${answer.id}, which no line here waits on`)
        }
        const [pending] = waiting.splice(at, 1)
        pending?.answered(answer, line)
      },
      (error) => {
        if (current?.socket === socket) current = undefined
        for (const pending of waiting.splice(0)) {
          pending.failed(opened ? new InboxUnansweredError(pending.id, error) : error)
        }
      },
    )
    socket.once("connect", () => {
      opened = true
    })
    current = { socket, waiting }
    return current
  }

  /** Writes a held frame's line again, as the delivery line it is; its answer settles the hold
   *  where the bridge took it, keeps it where the bridge holds it still, and rejects it where the
   *  bridge refused it. */
  const resubmit = (hold: Hold, line: string): void => {
    const connection = connected()
    connection.waiting.push({
      id: hold.id,
      answered: (answer, text) => {
        if (holds.get(holdKey(hold.id, hold.uuid)) !== hold) return
        if (answer["ok"] === true) {
          end(hold)
          return
        }
        const code = answer["ok"] === false ? holdCode(answer["code"], false) : undefined
        if (code === undefined) end(hold, refusal(hold.id, answer, text))
        else hold.code = code
      },
      failed: () => undefined,
    })
    connection.socket.write(line)
  }

  const acknowledge = (socket: Socket, line: ReceiptLine): void => {
    socket.write(`${JSON.stringify(receiptAck(line))}\n`)
  }

  /** Acknowledges `line` on `socket` once `effect`, what the line changes, is saved (see
   *  `InboxReceiptsHost`), with the ack `ack` makes of what the effect answers, `receiptAck`'s by
   *  default. An effect that rejects closes the connection unacknowledged, so the next one gets the
   *  line again; one that closed meanwhile cannot carry the ack either. Each connection so closed
   *  in a row counts one failure (`failures`); the first is logged, and so is the ack that ends
   *  them. */
  const acknowledgeAfter = <T>(
    socket: Socket,
    line: ReceiptLine,
    effect: Promise<T>,
    ack: (answer: T) => object = () => receiptAck(line),
  ): void => {
    applying += 1
    void effect
      .then(
        (answer) => {
          if (socket.destroyed) return
          socket.write(`${JSON.stringify(ack(answer))}\n`)
          if (failures === 0) return
          log?.(
            `the Legion inbox saves what the bridge's receipts lines change again, after ${failures} failed attempts`,
          )
          failures = 0
        },
        (error: unknown) => {
          if (socket.destroyed) return
          failures += 1
          if (failures === 1) {
            log?.(
              `could not save what the Legion bridge's ${line.kind} line of delivery ${line.id} changes, so it is not acknowledged and comes again on a receipts connection reopened after a wait that grows to ${RECEIPTS_BACKOFF_MAX_MS / 1000} s while saves fail: ${messageFor(error)}`,
            )
          }
          socket.destroy()
        },
      )
      .finally(() => {
        applying -= 1
        closeIfIdle()
      })
  }

  /** Saves what the bridge's `settled` line of `hold` changes: the row the line was taken under
   *  where it names another than the line's own (`row`), the take, then the hold's end. A
   *  `transcript_unread` line of the hold read before is saved first. */
  const settle = async (hold: Hold, row: string | undefined): Promise<void> => {
    await hold.unread
    const id: InboxHold = [hold.id, hold.uuid]
    if (row !== undefined) await host?.saveRow(id, row)
    await host?.saveTake(id)
    if (holds.get(holdKey(hold.id, hold.uuid)) !== hold) return
    await end(hold)
    if (hold.code === undefined) await host?.settled(id)
  }

  const settleUnheld = async (line: Extract<ReceiptLine, { kind: "settled" }>): Promise<void> => {
    if (host === undefined)
      throw new Error("the settled line has no host to save its receipt retry")
    const id: InboxHold = [line.id, line.uuid]
    const row = rehandedRow(line.row_uuid, line.uuid)
    if (row !== undefined) await host.saveRow(id, row)
    await host.saveTake(id)
    await host.settled(id)
  }

  /** Saves what the bridge's `transcript_unread` line of `hold` changes. A frame's hold first
   *  rejects its frame, as that answer of its line would have, which counts toward no give-up and
   *  hands the frame over no more, and so ends the frame's step before the host's cannot-tell
   *  reply or taken receipt (`InboxReceiptsHost.unread`), which waits for that step. The hold then
   *  stays as the host's watch of the Send, for the `settled` line a sync of the row sends later. */
  const unread = async (
    hold: Hold,
    line: Extract<ReceiptLine, { kind: "transcript_unread" }>,
  ): Promise<void> => {
    const reason = line.error ?? "the bridge gave no reason"
    const error = new InboxLegacyConflictError(hold.id, "transcript_unread", reason, line.taken)
    for (const decision of hold.decisions.splice(0)) decision.reject(error)
    hold.code = undefined
    hold.line = undefined
    if (markHeld(hold, false)) saveUnawaited()
    await host?.unread([hold.id, hold.uuid], reason, line.taken)
  }

  /** Hands the host the report of the bridge's `taken` line of `hold` (`InboxReceiptsHost.taken`)
   *  once what a `transcript_unread` line of the hold read before it changes is saved: the taken
   *  receipt goes over the cannot-tell reply that line posts. */
  const takenLate = async (hold: Hold, taken: InboxTakenReport): Promise<void> => {
    await hold.unread
    await host?.taken([hold.id, hold.uuid], taken)
  }

  /** Saves what the bridge's `refused` line of `hold` changes. A hold no frame holds ends once its
   *  host saved the refusal (`InboxReceiptsHost.refused`); a frame's hold ends at once and rejects
   *  its frame, but not a `frame_unrecorded` one below the third refusal, which the bridge keeps.
   *  A line that names a lasting drop (`InboxDrop`) rejects the frame with it. */
  const refuse = async (hold: Hold, line: Extract<ReceiptLine, { kind: "refused" }>) => {
    const reason = line.error ?? "the bridge gave no reason"
    const drop = lastingDrop(line.drop)
    const refusal =
      drop === undefined
        ? new Error(`the Legion inbox refused delivery ${hold.id}: ${reason}`)
        : new InboxDropError(hold.id, drop, reason)
    if (hold.code === undefined) {
      await host?.refused([hold.id, hold.uuid], reason, line.withdrawn === true, drop)
      if (holds.get(holdKey(hold.id, hold.uuid)) === hold) await end(hold, refusal)
    } else if (line.count >= RELAY_ATTEMPTS_BEFORE_FAILED) {
      await end(hold, new InboxGiveUpError(hold.id, reason, drop))
    } else if (hold.code !== "frame_unrecorded") {
      await end(hold, refusal)
    }
  }

  /** Asks `recorder` for the handoff record of the bridge's handoff line `hold`, and resolves with
   *  its answer (`InboxReceiptsHost.handedOver`): while it answers `wait`, it is asked again after
   *  `HANDOFF_RETRY_MS`, each wait doubling up to `RECEIPTS_BACKOFF_MAX_MS`. */
  const handoffRecorded = (
    recorder: InboxReceiptsHost,
    hold: InboxHold,
  ): Promise<"refused" | undefined> => {
    const key = holdKey(hold[0], hold[1])
    const asking = handoffs.get(key)
    if (asking !== undefined) return asking
    const recording = (async (): Promise<"refused" | undefined> => {
      for (let wait = HANDOFF_RETRY_MS; ; wait = Math.min(wait * 2, RECEIPTS_BACKOFF_MAX_MS)) {
        const handoff = await recorder.handedOver(hold)
        if (handoff !== "wait") return handoff
        const waited = Promise.withResolvers<void>()
        const cancel = retryHandoffAfter(waited.resolve, wait)
        handoffRetries.add(cancel)
        await waited.promise
        handoffRetries.delete(cancel)
      }
    })().finally(() => handoffs.delete(key))
    handoffs.set(key, recording)
    return recording
  }

  const receiptLine = (socket: Socket, text: string): void => {
    const line = ReceiptLineSchema.parse(JSON.parse(text))
    const key = holdKey(line.id, line.uuid)
    // A line handed over again can still wait for its answer, with no hold of it here, so the
    // announcement is saved whatever this side holds.
    // The bridge waits for this ack before it hands the line over, whatever this side holds.
    if (line.kind === "handoff") {
      acknowledgeAfter(
        socket,
        line,
        host === undefined
          ? Promise.resolve(undefined)
          : handoffRecorded(host, [line.id, line.uuid]),
        (handoff) => (handoff === "refused" ? handoffRefusedAck(line) : receiptAck(line)),
      )
      return
    }
    if (line.kind === "rehand") {
      const row = rehandedRow(line.row_uuid, line.uuid)
      acknowledgeAfter(
        socket,
        line,
        row === undefined || host === undefined
          ? Promise.resolve()
          : host.saveRow([line.id, line.uuid], row),
      )
      return
    }
    const hold = holds.get(key)
    const answering = unanswered.get(key)
    if (hold === undefined && answering !== undefined) {
      // The bridge answers a line before it sends any other receipts line of it, but on another
      // connection, so this one waits for that answer, which may hold the line.
      applying += 1
      void Promise.all(answering).then(() => {
        applying -= 1
        if (!socket.destroyed) receiptLine(socket, text)
        closeIfIdle()
      })
      return
    }
    if (line.kind === "settled") {
      acknowledgeAfter(
        socket,
        line,
        hold === undefined
          ? settleUnheld(line)
          : settle(hold, rehandedRow(line.row_uuid, line.uuid)),
      )
      return
    }
    if (line.kind === "transcript_unread") {
      if (hold === undefined) {
        acknowledge(socket, line)
        return
      }
      if (hold.unread === undefined) {
        hold.unread = unread(hold, line).catch((error: unknown) => {
          hold.unread = undefined
          throw error
        })
      }
      acknowledgeAfter(socket, line, hold.unread)
      return
    }
    if (line.kind === "taken") {
      if (hold === undefined || line.taken === undefined) acknowledge(socket, line)
      else acknowledgeAfter(socket, line, takenLate(hold, line.taken))
      return
    }
    const counted = `${key}\n${line.count}`
    const applied = applyingRefusals.get(counted)
    if (applied !== undefined) {
      acknowledgeAfter(socket, line, applied)
      return
    }
    if (refusals.has(counted) || hold === undefined) {
      acknowledge(socket, line)
      return
    }
    const refusing = refuse(hold, line)
      .then(() => {
        rememberBounded(refusals, counted, REFUSALS_REMEMBERED)
      })
      .finally(() => applyingRefusals.delete(counted))
    applyingRefusals.set(counted, refusing)
    acknowledgeAfter(socket, line, refusing)
  }

  const openReceipts = (): void => {
    if (receipts !== undefined || reconnect !== undefined || !receiptsNeeded()) return
    if (signal?.aborted === true) return
    let opened = false
    const socket = connectInbox(
      socketPath,
      (text) => receiptLine(socket, text),
      (error) => {
        if (receipts !== socket) return
        receipts = undefined
        if (opened && failures === 0) {
          log?.(`the Legion inbox's receipts connection ended: ${error.message}`)
        }
        if (!receiptsNeeded() || signal?.aborted === true) return
        const wait =
          failures === 0
            ? RECEIPTS_RECONNECT_MS
            : Math.min(RECEIPTS_RECONNECT_MS * 2 ** failures, RECEIPTS_BACKOFF_MAX_MS)
        reconnect = reopenAfter(() => {
          reconnect = undefined
          openReceipts()
        }, wait)
      },
    )
    receipts = socket
    socket.once("connect", () => {
      opened = true
      for (const hold of holds.values()) {
        if (hold.code === "frame_unrecorded" && hold.line !== undefined) resubmit(hold, hold.line)
      }
    })
    socket.write(
      `${JSON.stringify({ kind: "receipts", id: randomUUID(), reads: RECEIPTS_READS })}\n`,
    )
  }

  signal?.addEventListener("abort", () => {
    reconnect?.()
    reconnect = undefined
    for (const cancel of handoffRetries) cancel()
    handoffRetries.clear()
    receipts?.destroy()
    receipts = undefined
  })

  /** Holds `id`'s line `text` for `code`, and answers the delivery with the hold. */
  const hold = (id: string, uuid: string, code: InboxHoldCode, text: string): ChannelHold => {
    const key = holdKey(id, uuid)
    let held = holds.get(key)
    if (held === undefined) {
      held = { id, uuid, code, line: undefined, decisions: [], unread: undefined, held: false }
      holds.set(key, held)
    }
    if (markHeld(held, true)) saveUnawaited()
    held.code = code
    held.line = code === "frame_unrecorded" ? text : undefined
    const decision = Promise.withResolvers<"taken">()
    held.decisions.push(decision)
    openReceipts()
    return { outcome: "held", code, decided: decision.promise }
  }

  /** Watches `id`'s line, a person's Send the bridge answered taken or `transcript_unread`, for
   *  the `settled` line of its take, or the `settled` or `refused` line its later evidence sends. */
  const watch = (id: string, uuid: string): void => {
    const key = holdKey(id, uuid)
    if (holds.has(key)) return
    holds.set(key, {
      id,
      uuid,
      code: undefined,
      line: undefined,
      decisions: [],
      unread: undefined,
      held: false,
    })
    saveUnawaited()
    openReceipts()
  }

  /** Writes `text`, the line of delivery `id` under the row id `uuid`, and answers the bridge's
   *  answer to it; `person` is whether it is a person's Send, and `marked` whether the line is
   *  marked `rehand_uuid`, which keeps a receipts connection open until its answer comes. A
   *  person's Send answered taken under another row id (`row_uuid`) is answered taken once the
   *  host saved that row. A marked line answered taken is watched for the `settled` line the
   *  bridge sends of its take, which proves the Send's write where Claude Code reports no row of
   *  it. */
  const deliver = (
    id: string,
    uuid: string,
    text: string,
    person: boolean,
    marked: boolean,
  ): Promise<ChannelNotificationOutcome> => {
    const settle = Promise.withResolvers<ChannelNotificationOutcome>()
    const connection = connected()
    const key = holdKey(id, uuid)
    const applied = Promise.withResolvers<void>()
    if (marked) {
      unanswered.set(key, [...(unanswered.get(key) ?? []), applied.promise])
      openReceipts()
    }
    const ended = (): void => {
      if (!marked) return
      const waiting = unanswered.get(key)?.filter((each) => each !== applied.promise) ?? []
      if (waiting.length === 0) unanswered.delete(key)
      else unanswered.set(key, waiting)
      applied.resolve()
      closeIfIdle()
    }
    const answered = (answer: Record<string, unknown>, line: string): void => {
      if (answer["ok"] === true) {
        if (marked) watch(id, uuid)
        const row = person ? rehandedRow(answer["row_uuid"], uuid) : undefined
        if (row === undefined || host === undefined) settle.resolve("taken")
        else {
          host.saveRow([id, uuid], row).then(
            () => settle.resolve("taken"),
            (error: unknown) => settle.reject(new InboxRowUnsavedError(id, error)),
          )
        }
        return
      }
      if (answer["ok"] === false && answer["code"] === "withdrawn") {
        const reason = answer["error"]
        settle.resolve({
          outcome: "withdrawn",
          reason:
            typeof reason === "string" && reason.trim() !== ""
              ? reason
              : "the bridge gave no reason",
        })
        return
      }
      const code =
        takesReceipts && answer["ok"] === false ? holdCode(answer["code"], person) : undefined
      if (code === undefined) {
        if (takesReceipts && person && answer["code"] === "transcript_unread") watch(id, uuid)
        settle.reject(refusal(id, answer, line, takesReceipts && person))
      } else settle.resolve(hold(id, uuid, code, text))
    }
    connection.waiting.push({
      id,
      answered: (answer, line) => {
        try {
          answered(answer, line)
        } finally {
          ended()
        }
      },
      failed: (error) => {
        ended()
        settle.reject(error)
      },
    })
    connection.socket.write(text)
    return settle.promise
  }

  return {
    rows,
    queuesLines: true,
    // A waiting line owes no answer, and its own connection carries nothing else: closing that
    // connection, as the frame starts or leaves the queue, or as an undecided frame is decided,
    // ends the announcement. An older bridge's refusal of the line is read and dropped, and an
    // older bridge that reads waiting lines reads one with a reason as one with none.
    ...(announces
      ? {
          announce: (frame: ChannelAnnouncement) => {
            const id = frame.id ?? randomUUID()
            const { uuid, legacy } = inboxLineRows({ nativeAttempt: frame.nativeAttempt }, id, rows)
            const socket = connectInbox(
              socketPath,
              () => undefined,
              () => undefined,
            )
            socket.write(
              `${JSON.stringify({
                kind: "waiting",
                id,
                uuid,
                ...(legacy === undefined ? {} : { legacy_uuid: legacy }),
                message: frame.nativeAttempt.messageId,
                wait_start: frame.waitStart,
                ...(frame.reason === undefined ? {} : { reason: frame.reason }),
              })}\n`,
            )
            return () => {
              socket.end()
            }
          },
        }
      : {}),
    receipts: takesReceipts
      ? {
          bind(next) {
            host = next
            const { savedHeld } = next
            const savedLines = new Set(savedHeld?.lines.map(([id, uuid]) => holdKey(id, uuid)))
            for (const [id, uuid] of next.saved) {
              const key = holdKey(id, uuid)
              if (holds.has(key)) continue
              const restored: Hold = {
                id,
                uuid,
                code: undefined,
                line: undefined,
                decisions: [],
                unread: undefined,
                held: false,
              }
              holds.set(key, restored)
              if (savedLines.has(key)) markHeld(restored, true)
            }
            // The saved lines stayed held through the restart that restored them, so the span
            // runs from the time the record gives.
            if (savedHeld !== undefined && heldSince !== undefined) {
              const resumed = [...savedLines].some((key) => holds.get(key)?.held === true)
              if (resumed) heldSince = Math.min(heldSince, savedHeld.since)
            }
            if (holds.size !== next.saved.length) saveUnawaited()
            openReceipts()
          },
          rowSeen(attempt) {
            const id = attempt.messageId
            const { uuid, legacy } = inboxLineRows({ nativeAttempt: attempt }, id, rows)
            const text = `${JSON.stringify({
              id,
              uuid,
              ...(legacy === undefined ? {} : { legacy_uuid: legacy }),
              message: attempt.messageId,
              take_receipts: true,
              row_seen: true,
            })}\n`
            return deliver(id, uuid, text, true, false)
          },
          heldThrough: (from, to) =>
            (heldSince !== undefined && heldSince <= from) ||
            (heldEnded !== undefined && heldEnded.since <= from && to <= heldEnded.until),
        }
      : undefined,
    notification(notification) {
      const id = notification.eventId ?? randomUUID()
      let row: ReturnType<typeof inboxLineRows>
      try {
        row = inboxLineRows(notification, id, rows)
      } catch (error) {
        return Promise.reject(error)
      }
      const { uuid, legacy } = row
      const person = notification.messageId !== undefined
      const marked = takesReceipts && person
      // The text stays on every line. Older bridges ignore the optional blocks, message id,
      // legacy tag, receipts mark, re-handover mark, handoff mark, the Send's time and the frame's.
      const text = `${JSON.stringify({
        id,
        uuid,
        ...(legacy === undefined ? {} : { legacy_uuid: legacy }),
        content: notification.content,
        blocks: notification.blocks,
        message: notification.messageId,
        published_at: notification.publishedAt,
        wait_start: notification.waitStart,
        stored_at: notification.storedAt,
        ...(takesReceipts ? { take_receipts: true } : {}),
        ...(marked ? { rehand_uuid: true } : {}),
        // A Send this session accepted as its user's turn is handed to Claude Code only once its
        // handoff is recorded in Dispatch, or it may go with none, and never where Dispatch refused
        // the record for good (`InboxReceiptsHost.handedOver`).
        ...(marked && notification.nativeAttempt !== undefined ? { handoff_record: true } : {}),
      })}\n`
      return deliver(id, uuid, text, person, marked)
    },
  }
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
  socket.write(`${JSON.stringify({ id, kind: "stop", turn, wait_ms: STOP_ANSWER_MS })}\n`)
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

/** A row the pane's inbox claimed as a card it wrote (`trackPaneCards`): the card's text, read
 *  back from the row itself, and the Dispatch message the card delivers, where its delivery is a
 *  person's own Send or Aside (`ChannelNotification`'s `dispatchMessageId`). */
export interface PaneCard {
  readonly text: string
  readonly dispatchMessageId?: string
}

export interface PaneCardInbox extends ChannelNotifier {
  readonly card: NonNullable<ChannelNotifier["card"]>
  /** Consume the expectation once, returning the rendered card from the observed row itself. */
  readonly take: (event: ModEvent) => PaneCard | undefined
  readonly move: (sessionId: string | undefined) => void
}

const PANE_CARD_PREFIX = "envoy:\n"
// The delivery queue writes each card once the line before it is written, so the cards the bridge
// has not answered yet accumulate here beside the acknowledged ones whose mod event has not
// arrived. The bridge reads 64 lines of a connection ahead of its answers (`inboxPending`). Never
// keep their text, or keep waiting after a handover.
const PANE_CARD_LIMIT = 64
const PANE_CARD_ECHO_MS = 30_000

/** The text of a row of the shape the card writer gives a pane card (`trackPaneCards`, `card`):
 *  two text blocks, the first opening as a card does and the second one line, joined back at the
 *  newline the writer split the card at. Undefined for a row of any other shape. A person can
 *  send a row of this shape too, so the shape is no claim: `take` claims a row by the digest of
 *  a card it wrote, and a read of the transcript by the claim kept with the row's identity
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

/** The bridge sends cards and people's input as SDK prompts. On 2.1.310 both can reach the mod as
 *  unclassified. Only the card writer splits the rendered text at its last newline; the bridge
 *  already rejoins blocks with newlines when matching its ACK. A person's one text block does
 *  not match even when it carries the exact same words. A card resolves with the inbox's
 *  outcome, so a withdrawal reaches the delivery queue as it does for any other line; a
 *  notifier that cannot withdraw a line resolves with nothing. */
export function trackPaneCards(inbox: ChannelNotifier, sessionId: string): PaneCardInbox {
  /** A card written and not yet seen back: its digest, and the Dispatch message its delivery
   *  names, which is kept here beside the digest rather than read off the row's words. */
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
    ...(inbox.queuesLines === true ? { queuesLines: true } : {}),
    ...(inbox.announce === undefined ? {} : { announce: inbox.announce }),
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
      // Claude already echoed the input. Its mod event may have come first, or may still be
      // queued behind an earlier event. The bridge itself can queue a delivery for much longer.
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
