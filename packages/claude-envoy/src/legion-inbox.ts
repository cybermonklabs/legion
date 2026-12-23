import { createHash, randomUUID } from "node:crypto"
import { createConnection, type Socket } from "node:net"
import { type DeliveryCapability, RELAY_ATTEMPTS_BEFORE_FAILED } from "@legion/contracts"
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
import { type InboxTakenReport, InboxTakenReportSchema } from "./inbox-taken-report"
import { inboxAttemptUUID, inboxUserUUID } from "./inbox-uuid"

export const INBOX_VARIABLE = "LEGION_CLAUDE_INBOX"

export const INBOX_STOP_VARIABLE = "LEGION_CLAUDE_INBOX_STOP"

export const INBOX_ATTEMPT_ROWS_VARIABLE = "LEGION_CLAUDE_INBOX_ATTEMPT_ROWS"

export const INBOX_RECEIPTS_VARIABLE = "LEGION_CLAUDE_INBOX_RECEIPTS"

export const INBOX_WAITING_VARIABLE = "LEGION_CLAUDE_INBOX_WAITING"

export type InboxRows = "attempt" | "message"

export class InboxLegacyConflictError extends Error {
  override readonly name = "InboxLegacyConflictError"

  constructor(
    id: string,
    readonly code: string,
    reason: string,
    readonly taken?: InboxTakenReport,
  ) {
    super(`the Legion inbox held delivery ${id} back (${code}): ${reason}`)
  }
}

export const INBOX_CAPABILITIES = [
  "aside",
  "steer",
] as const satisfies readonly DeliveryCapability[]

const STOP_ANSWER_MS = 4_500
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

export type InboxHoldCode = ChannelHold["code"]

export type InboxHold = readonly [id: string, uuid: string]

export interface InboxHeldLines {
  readonly since: number
  readonly lines: readonly InboxHold[]
}

export interface InboxReceiptsHost {
  readonly saved: readonly InboxHold[]
  readonly savedHeld?: InboxHeldLines | undefined
  save(holds: readonly InboxHold[], held: InboxHeldLines | undefined): Promise<void>
  saveTake(hold: InboxHold): Promise<void>
  saveRow(hold: InboxHold, row: string): Promise<void>
  settled(hold: InboxHold): Promise<void>
  refused(
    hold: InboxHold,
    reason: string,
    withdrawn: boolean,
    drop: InboxDrop | undefined,
  ): Promise<void>
  unread(hold: InboxHold, reason: string, taken: InboxTakenReport | undefined): Promise<void>
  taken(hold: InboxHold, taken: InboxTakenReport): Promise<void>
  handedOver(hold: InboxHold): Promise<"refused" | "wait" | undefined>
}

export interface InboxReceipts {
  bind(host: InboxReceiptsHost): void
  rowSeen(
    attempt: NonNullable<ChannelNotification["nativeAttempt"]>,
  ): Promise<ChannelNotificationOutcome>
  heldThrough(from: number, to: number): boolean
}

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

export class InboxUnrecordedSendError extends Error {
  override readonly name = "InboxUnrecordedSendError"

  constructor(id: string, reason: string) {
    super(`the Legion inbox refused delivery ${id}: ${reason}`)
  }
}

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

export class InboxUnansweredError extends Error {
  override readonly name = "InboxUnansweredError"

  constructor(id: string, cause: Error) {
    super(`the connection ended before the bridge answered delivery ${id}: ${cause.message}`, {
      cause,
    })
  }
}

export const RELEASED_NOT_TAKEN = "Claude Code ended the step without taking the delivery"

export class InboxNotTakenError extends Error {
  override readonly name = "InboxNotTakenError"

  constructor(id: string) {
    super(`the Legion inbox refused delivery ${id}: ${RELEASED_NOT_TAKEN}`)
  }
}

export type InboxDrop = "hook" | "prompt_check"

function lastingDrop(value: unknown): InboxDrop | undefined {
  return value === "hook" || value === "prompt_check" ? value : undefined
}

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
export const RECEIPTS_BACKOFF_MAX_MS = 30_000
export const HANDOFF_RETRY_MS = 1_000
const REFUSALS_REMEMBERED = 3_000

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

export function receiptAck(line: ReceiptLine) {
  return {
    kind: "ack",
    id: line.id,
    uuid: line.uuid,
    of: line.kind,
    ...(line.kind === "refused" ? { count: line.count } : {}),
  }
}

export function handoffRefusedAck(line: Extract<ReceiptLine, { kind: "handoff" }>) {
  return { kind: "ack", id: line.id, uuid: line.uuid, of: "handoff_refused" }
}

function holdCode(code: unknown, person: boolean): InboxHoldCode | undefined {
  if (code === "undecided" || code === "take_unrecorded") return code
  if (code === "frame_unrecorded" && !person) return code
  return undefined
}

function rehandedRow(row: unknown, uuid: string): string | undefined {
  return typeof row === "string" && row !== "" && row !== uuid ? row : undefined
}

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

export interface InboxNotifier {
  readonly rows: InboxRows
  readonly receipts?: InboxReceipts | undefined
  readonly queuesLines?: true
  readonly announce?: (frame: ChannelAnnouncement) => () => void
  notification(notification: ChannelNotification): Promise<ChannelNotificationOutcome>
}

export interface InboxNotifierOptions {
  readonly signal?: AbortSignal
  readonly log?: (text: string) => void
  readonly reopenAfter?: (reopen: () => void, ms: number) => () => void
  readonly retryHandoffAfter?: (retry: () => void, ms: number) => () => void
  readonly waiting?: string | undefined
  readonly now?: () => number
}

function reopenWithTimer(reopen: () => void, ms: number): () => void {
  const timer = setTimeout(reopen, ms)
  return () => clearTimeout(timer)
}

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
  interface Connection {
    readonly socket: Socket
    readonly waiting: Waiting[]
  }
  interface Hold {
    readonly id: string
    readonly uuid: string
    code: InboxHoldCode | undefined
    line: string | undefined
    readonly decisions: PromiseWithResolvers<"taken">[]
    unread: Promise<void> | undefined
    held: boolean
  }
  let current: Connection | undefined
  const holds = new Map<string, Hold>()
  const refusals = new Set<string>()
  const applyingRefusals = new Map<string, Promise<void>>()
  let applying = 0
  let host: InboxReceiptsHost | undefined
  let receipts: Socket | undefined
  let reconnect: (() => void) | undefined
  const handoffs = new Map<string, Promise<"refused" | undefined>>()
  const handoffRetries = new Set<() => void>()
  let failures = 0
  const unanswered = new Map<string, Promise<void>[]>()
  const receiptsNeeded = (): boolean => holds.size > 0 || unanswered.size > 0
  const holdKey = (id: string, uuid: string): string => `${id}\n${uuid}`
  const now = options.now ?? Date.now
  let heldLines = 0
  let heldSince: number | undefined
  let heldEnded: { readonly since: number; readonly until: number } | undefined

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

  const saveUnawaited = (): void => {
    void save().catch((error: unknown) => {
      log?.(`could not save the Legion inbox's held deliveries: ${messageFor(error)}`)
    })
  }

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

  const takenLate = async (hold: Hold, taken: InboxTakenReport): Promise<void> => {
    await hold.unread
    await host?.taken([hold.id, hold.uuid], taken)
  }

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
        ...(marked && notification.nativeAttempt !== undefined ? { handoff_record: true } : {}),
      })}\n`
      return deliver(id, uuid, text, person, marked)
    },
  }
}

export function inboxLineUUID(
  attempt: NonNullable<ChannelNotification["nativeAttempt"]>,
  rows: InboxRows,
): string {
  return rows === "attempt" ? inboxAttemptUUID(attempt) : inboxUserUUID(attempt.messageId)
}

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
