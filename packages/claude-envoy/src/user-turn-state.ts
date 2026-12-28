import { lstat, readdir, rm } from "node:fs/promises"
import { join } from "node:path"
import { sessionDirectory } from "@legion/envoy-client/dispatch-session-directory"
import { hasErrnoCode, messageFor } from "@legion/envoy-client/errors"
import type { LateAcceptReason, StopAnswerDue } from "@legion/pi-shared/accept-user-turn"
import { type AcceptedUserTurn, handledAttemptKey, parseAttemptKey } from "@legion/pi-shared/dispatch-user-turn"
import { z } from "zod"
import type { ModRecordState } from "../hooks/mod-protocol"
import {
  ATTEMPT_STATES,
  type AttemptRecord,
  CANNOT_TELL_CAUSES,
  type CannotTellCause,
  type DecideInput,
  owedUnknownMark,
  ownRowDecides,
  type ReceiptFacts,
  ROW_NAMINGS,
  type RowNaming,
  supersedesCannotTell,
  type Withdrawal,
  WRITE_HISTORIES,
} from "./attempt-record"
import { rememberBounded, rememberBoundedEntry } from "./bounded-set"
import type { NativeRowSync, RowSyncFailure, RowSyncFailures } from "./claude-transcript"
import { type InboxTakenReport, InboxTakenReportSchema } from "./inbox-taken-report"
import { ATTEMPT_MAX, attemptOfInboxRow, inboxAttemptUUID, inboxUserUUID } from "./inbox-uuid"
import type { InboxDrop, InboxHeldLines, InboxHold } from "./legion-inbox"
import { replayStateFile } from "./replay-state"
import { roleStateFile } from "./session-identity"
import {
  STATE_FILE_MAX_AGE_MS,
  sessionTitleFile,
  writeDurableStateFile,
  writeDurableStateFileSync,
  writtenLongAgo,
} from "./session-state"
import { readStateFile } from "./state-file"
import { QUEUED_SUFFIX, TAKEN_SUFFIX } from "./taken-messages"

const TURNS_DIRECTORY = "turns"
const TURNS_FILE_SUFFIX = ".json"
const SESSION_ENTRY_SUFFIXES = [TURNS_FILE_SUFFIX, TAKEN_SUFFIX, QUEUED_SUFFIX] as const

export const HANDLED_ATTEMPTS_MAX = 1_000

const DELIVERED_ROWS_MAX = 1_000

export const UNKNOWN_SEND_BOUND_MS = 30_000

const DeliveredRowSchema = z.object({
  row: z.string(),
  message_id: z.string(),
  exact: z.boolean().optional(),
  attempt: z.string().optional(),
})
const SavedWithdrawalSchema = z.object({
  reason: z.string(),
  recorded_at: z.number().optional(),
  unnamed: z.literal(true).optional(),
  after_write: z.literal(true).optional(),
})
const RECORD_RV = 1
const AttemptRecordSchema = z.object({
  key: z.string(),
  state: z.enum(ATTEMPT_STATES),
  row: z.string().optional(),
  named: z.enum(ROW_NAMINGS).catch("words").optional(),
  links: z.array(z.string()).optional(),
  posted: z.boolean().optional(),
  cause: z.enum(CANNOT_TELL_CAUSES).catch("missing").optional(),
  withdrawal: SavedWithdrawalSchema.optional(),
  receipt: z.enum(["written", "confirmed"]).optional(),
  drop: z.enum(["hook", "prompt_check"]).optional(),
  since: z.number().optional(),
  wrote: z.enum(WRITE_HISTORIES).catch("failed").optional(),
  mod_record: z.enum(["saved", "unsaved"]).catch("unsaved").optional(),
  taken: z.object({ report: InboxTakenReportSchema, posted: z.boolean() }).optional(),
  words_digest: z.string().optional(),
  event_id: z.string().optional(),
  withdrawn_late: z.string().optional(),
  rv: z.number().optional(),
})
const CommandReceiptSchema = z.enum(["queued", "started", "answered"])
type CommandReceipt = z.infer<typeof CommandReceiptSchema> | "interrupted"
const ReceiptLifecycleSchema = z.enum(["reserved", "written", "confirmed"])
type ReceiptLifecycle = z.infer<typeof ReceiptLifecycleSchema>

const WaitingPostSchema = z.object({
  attempt: z.string(),
  message_id: z.string(),
  body: z.string(),
  mode: z.enum(["aside", "steer"]),
})

export const UserTurnStateSchema = z.object({
  handled: z.array(z.string()).default([]),
  handled_before_receipts: z.array(z.string()).optional(),
  commands: z.array(z.tuple([z.string(), CommandReceiptSchema])).default([]),
  rows: z.array(DeliveredRowSchema).default([]),
  receipt_states: z.array(z.tuple([z.string(), ReceiptLifecycleSchema])).optional(),
  host_queued: z.array(z.string()).optional(),
  withdrawn: z.array(z.tuple([z.string(), z.string()])).optional(),
  withdrawn_recorded_at: z.array(z.tuple([z.string(), z.number()])).optional(),
  unknown_writes: z.array(z.string()).optional(),
  unknown_since: z.array(z.tuple([z.string(), z.number()])).optional(),
  stop_covered: z.array(z.tuple([z.string(), z.number()])).optional(),
  stop_covered_words: z.array(z.tuple([z.string(), z.string()])).optional(),
  withdrawn_after_write: z.array(z.string()).optional(),
  inbox_holds: z.array(z.tuple([z.string(), z.string()])).optional(),
  inbox_held: z
    .object({ since: z.number(), lines: z.array(z.tuple([z.string(), z.string()])) })
    .optional(),
  handed_since: z.array(z.tuple([z.string(), z.number()])).optional(),
  late_accepts: z.array(z.tuple([z.string(), z.string()])).optional(),
  handoff_pending: z.array(z.string()).optional(),
  handoff_clears: z.array(z.string()).optional(),
  take_pending: z.array(z.string()).optional(),
  take_confirmed: z.array(z.string()).optional(),
  cannot_tell_own_row: z.array(z.string()).optional(),
  late_writes: z
    .array(
      z.object({
        key: z.string(),
        uuid: z.string(),
        actor: z.string().exactOptional(),
        row: z.boolean(),
        take: z.boolean(),
      }),
    )
    .optional(),
  handoff_refused: z.array(z.string()).optional(),
  row_uuids: z.array(z.tuple([z.string(), z.string()])).optional(),
  given_up: z.array(z.tuple([z.string(), z.string()])).optional(),
  card_replies: z.array(z.tuple([z.string(), z.string()])).optional(),
  sync_failed: z.array(z.string()).optional(),
  row_sync_failures: z
    .array(z.object({ file: z.string(), size: z.number(), directory: z.boolean() }))
    .optional(),
  held_links: z.array(z.tuple([z.string(), z.string()])).optional(),
  attempts: z.array(AttemptRecordSchema).optional(),
  waiting: z.array(WaitingPostSchema).optional(),
})

export type UserTurnStateFile = z.infer<typeof UserTurnStateSchema>

export type RowLink = "identity" | "words"

export type AttemptFacts = Pick<DecideInput, "record" | "conflict" | "ownRowRead" | "withdrawal">

export interface LateWrite {
  readonly key: string
  readonly uuid: string
  readonly actor?: string
  readonly row: boolean
  readonly take: boolean
}

export class NativeRowUnsyncedError extends Error {
  override readonly name = "NativeRowUnsyncedError"

  constructor(key: string) {
    super(
      `a failed fsync may have dropped the transcript row of attempt ${key}, so its write receipt is held`,
    )
  }
}

export function userTurnStateFile(stateDirectory: string, sessionId: string): string {
  return join(
    stateDirectory,
    TURNS_DIRECTORY,
    `${encodeURIComponent(sessionId)}${TURNS_FILE_SUFFIX}`,
  )
}

export async function readUserTurnState(file: string): Promise<UserTurnStateFile> {
  return await readStateFile(
    file,
    UserTurnStateSchema,
    { handled: [], commands: [], rows: [] },
    "holds no record of this session's turns",
  )
}

export interface TurnState {
  handled(key: string): boolean
  handledBeforeReceipts(key: string): boolean
  recordBeforeReceipts(key: string): Promise<void>
  handle(key: string, late?: LateAcceptReason): Promise<void>
  handleWithoutReservation(key: string): Promise<void>
  lateAccept(key: string): LateAcceptReason | undefined
  oweHandoff(key: string): Promise<void>
  handoffOwed(key: string): boolean
  command(key: string): CommandReceipt | undefined
  commandReplyPending(key: string): boolean
  queueCommand(key: string): Promise<void>
  startCommand(key: string, mayStart: () => boolean, handoff: () => void): Promise<void>
  settleCommand(key: string, reply: () => Promise<boolean>): Promise<boolean>
  confirmCommand(key: string): Promise<void>
  canRecover(key: string): boolean
  retireReservation(key: string): Promise<void>
  hostQueued(key: string): boolean
  queuedAtHost(key: string): Promise<void>
  receiptAttempts(): readonly string[]
  confirmReceipt(key: string): Promise<void>
  confirmRefusal(key: string): Promise<void>
  receiptConfirmed(key: string): boolean
  nativeWritten(key: string): boolean
  nativeUnknown(key: string): boolean
  transcriptUnread(key: string): boolean
  writeUnknown(key: string): boolean
  rowUnsynced(key: string): boolean
  rowDropped(key: string): Promise<boolean>
  stopLeftUnknown(key: string): Promise<void>
  leftUnknownByStop(key: string): boolean
  stopCovered(
    unknown: readonly {
      readonly key: string
      readonly row?: string
      readonly since?: number
      readonly words?: string
    }[],
    covered: readonly { readonly key: string; readonly since: number; readonly words?: string }[],
  ): Promise<void>
  coveredByStop(key: string): boolean
  uncover(key: string): void
  coverUnanswered(key: string, row?: string): Promise<void>
  legacyConflict(key: string): void
  nativeRow(uuid: string): void
  readNativeWrites(): Promise<void> | undefined
  newWrittenEvidence(): readonly string[]
  recordNativeWrite(key: string): Promise<void>
  settleNativeWrite(
    key: string,
    receipt: () => Promise<void>,
    recorded?: Promise<void>,
  ): Promise<void>
  unansweredCommands(): readonly (readonly [string, CommandReceipt])[]
  messageOf(row: string): string | undefined
  delivered(row: string, messageId: string, link: RowLink, key?: string): Promise<void>
  unkeyedRowOf(messageId: string): string | undefined
  deliveredRowLink(messageId: string): RowLink | undefined
  linkRow(row: string, key: string): Promise<void>
  unlinkRow(row: string, key: string): Promise<void>
  endRowLinks(row: string): Promise<void>
  idle(): Promise<void>
  withdrawal(key: string): string | undefined
  withdrawalRestored(key: string): boolean
  withdrawnAttempts(): readonly string[]
  stopAnswerDue(key: string): StopAnswerDue | undefined
  now(): number
  withdraw(key: string, reason: string): Promise<void>
  withdrawalUnnamed(key: string): void
  oweGivenUpReply(key: string, drop: InboxDrop): Promise<void>
  givenUpReply(key: string): InboxDrop | undefined
  oweCardReply(key: string, reply: CardReply): Promise<void>
  owedCardReplies(): readonly string[]
  cardReply(key: string): CardReply | undefined
  forgoCardReply(key: string): Promise<void>
  rowUuid(key: string): string | undefined
  rowUuidAttempt(row: string): string | undefined
  saveRowUuid(key: string, row: string): Promise<void>
}

export type PostedAnswer =
  | { readonly state: "cannot-tell"; readonly cause: CannotTellCause }
  | { readonly state: "refused" }
  | { readonly state: "given-up"; readonly drop: InboxDrop }

export interface RecordTurnState extends TurnState {
  readonly kind: "record"
  waiting(key: string): AcceptedUserTurn | undefined
  wait(key: string, turn: AcceptedUserTurn): Promise<void>
  endWait(key: string): Promise<void>
  waitingAttempt(messageId: string): string | undefined
  record(key: string): AttemptRecord | undefined
  attemptFacts(key: string): AttemptFacts
  rowSyncing(key: string): boolean
  handing(key: string): boolean
  restoredWordWaits(): readonly {
    readonly key: string
    readonly words: string
    readonly since: number
  }[]
  cannotTellRow(row: string): string | undefined
  supersedable(): readonly string[]
  rowLanded(key: string): Promise<boolean>
  readTakesPending(): Promise<void>
  takeAnswered(key: string): void
  handOver(key: string, since?: number, words?: string, eventId?: string): Promise<void>
  unhand(key: string): Promise<void>
  writeFailed(key: string): Promise<void>
  writeUnanswered(key: string): Promise<void>
  writeRefused(key: string, drop?: InboxDrop): Promise<void>
  modRecorded(key: string, modRecord: ModRecordState): void
  takenByHost(key: string, report: InboxTakenReport): Promise<void>
  takenStatusPosted(key: string): Promise<void>
  oweHandoffClear(key: string): void
  owedHandoffClears(): readonly string[]
  handoffCleared(key: string): Promise<void>
  promptTaken(key: string): Promise<void>
  coverPastBound(key: string): Promise<void>
  oweCannotTell(key: string, cause: CannotTellCause): Promise<void>
  oweRefusal(key: string): Promise<void>
  oweWithdrawnLate(key: string, reason: string): Promise<void>
  attemptsOf(messageId: string): readonly string[]
  answerPosted(key: string, posted: PostedAnswer): Promise<void>
}

export interface ReceiptTurnState extends TurnState {
  readonly kind: "receipt"
  receiptFacts(key: string): ReceiptFacts
  lateWrites(): readonly LateWrite[]
  lateRowRead(uuid: string): boolean
  saveLateWrites(watches: readonly LateWrite[]): Promise<void>
  refuseHandoff(key: string): Promise<void>
  handoffRefused(key: string): boolean
  legacyUnknown(key: string): boolean
  handleAwaitingTake(key: string, late?: LateAcceptReason): Promise<void>
  leaveRowSyncToBridge(): void
  rowUnsyncedAtBridge(key: string): Promise<void>
  takePending(key: string): boolean
  confirmTake(key: string): Promise<void>
  confirmCannotTell(key: string): Promise<void>
  cannotTellRow(row: string): string | undefined
  supersedable(): readonly string[]
  rowLanded(key: string): Promise<boolean>
  acceptLegacyRow(key: string): boolean
  legacyAnswer(key: string): void
  unrecordNativeWrite(key: string): void
  identityRowOf(key: string): string | undefined
  restoredRowLinks(): readonly (readonly [key: string, row: string])[]
  rowHeldFor(key: string): boolean
  bridgeMayHold(key: string): boolean
  lineUnanswered(key: string, since: number): void
  handOver(key: string, since: number): Promise<void>
  handedSince(key: string): number | undefined
  unknownSince(key: string): number | undefined
  inboxHolds(): readonly InboxHold[]
  inboxHeld(): InboxHeldLines | undefined
  saveInboxHolds(holds: readonly InboxHold[], held: InboxHeldLines | undefined): Promise<void>
}

export type UserTurnState = RecordTurnState | ReceiptTurnState

export function restoredNativeCandidates(
  restored: UserTurnStateFile,
): readonly { readonly key: string; readonly messageId: string; readonly attempt: number }[] {
  const commands = new Set(restored.commands.map(([key]) => key))
  const withdrawn = new Set(restored.withdrawn?.map(([key]) => key))
  const candidates: { key: string; messageId: string; attempt: number }[] = []
  for (const [key, status] of restored.receipt_states ?? []) {
    if (status !== "reserved" || commands.has(key) || withdrawn.has(key)) continue
    const parsed = parseAttemptKey(key)
    if (parsed !== undefined && parsed.attempt <= ATTEMPT_MAX) candidates.push({ key, ...parsed })
  }
  return candidates
}

function recordedNativeCandidates(
  records: ReadonlyMap<string, AttemptRecord>,
  commands: ReadonlyMap<string, unknown>,
): readonly { readonly key: string; readonly messageId: string; readonly attempt: number }[] {
  return [...records].flatMap(([key, record]) => {
    if (savedLifecycle(record) !== "reserved" || record.withdrawal !== undefined) return []
    if (record.state === "withdrawn" || commands.has(key)) return []
    const parsed = parseAttemptKey(key)
    return parsed !== undefined && parsed.attempt <= ATTEMPT_MAX ? [{ key, ...parsed }] : []
  })
}

export function lateRowsUnread(restored: UserTurnStateFile): boolean {
  return restored.late_writes?.some(({ row }) => !row) === true
}

function answered(record: AttemptRecord): boolean {
  switch (record.state) {
    case "confirmed":
      return true
    case "withdrawn":
      return record.receipt === "confirmed"
    case "cannot-tell":
      return record.posted === true
    case "refused":
    case "given-up":
      return record.posted === true
    default:
      return false
  }
}

function savedLifecycle(record: AttemptRecord): ReceiptLifecycle {
  if (record.state === "withdrawn") return record.receipt ?? "reserved"
  if (record.state === "written") return "written"
  return answered(record) ? "confirmed" : "reserved"
}

function unknownBesideReceipts(record: AttemptRecord): boolean {
  switch (record.state) {
    case "handed":
    case "prompt-taken":
    case "row-by-words":
    case "row-by-identity":
      return true
    case "cannot-tell":
      return record.posted !== true && record.cause !== "unsynced"
    default:
      return false
  }
}

function withoutLinks(record: AttemptRecord): AttemptRecord {
  const { links: _, ...rest } = record
  return rest
}

function withoutRefusedDrop(record: AttemptRecord): AttemptRecord {
  if (record.state === "given-up") return record
  const { drop: _, ...rest } = record
  return rest
}

function rowOf(record: {
  readonly row?: string | undefined
  readonly named?: RowNaming | undefined
}): Pick<AttemptRecord, "row" | "named"> {
  return {
    ...(record.row === undefined ? {} : { row: record.row }),
    ...(record.named === undefined ? {} : { named: record.named }),
  }
}

function withdrawnRecord(
  record: AttemptRecord,
  withdrawal: Withdrawal,
  receipt: "written" | "confirmed" | undefined = receiptOf(record),
): AttemptRecord {
  return {
    state: "withdrawn",
    ...rowOf(record),
    withdrawal,
    ...(receipt === undefined ? {} : { receipt }),
    posted: withdrawal.afterWrite !== true && receipt !== undefined,
  }
}

function receiptOf(record: AttemptRecord): "written" | "confirmed" | undefined {
  if (record.state === "withdrawn") return record.receipt
  const lifecycle = savedLifecycle(record)
  return lifecycle === "reserved" ? undefined : lifecycle
}

function settledRecord(standing: AttemptRecord | undefined): AttemptRecord {
  if (standing === undefined) return { state: "confirmed" }
  if (standing.state === "withdrawn" && standing.withdrawal !== undefined) {
    return withdrawnRecord(standing, standing.withdrawal, "confirmed")
  }
  return { state: "confirmed", ...rowOf(standing) }
}

function postedRecord(standing: AttemptRecord, posted: PostedAnswer): AttemptRecord | undefined {
  if (standing.state === "written" || standing.state === "confirmed") return undefined
  if (standing.state === posted.state) return { ...withoutLinks(standing), posted: true }
  return { ...posted, ...rowOf(standing), posted: true }
}

function ownIdOf(key: string): { readonly ownId?: string } {
  const attempt = parseAttemptKey(key)
  return attempt === undefined || attempt.attempt > ATTEMPT_MAX
    ? {}
    : { ownId: inboxAttemptUUID(attempt) }
}

function writable(record: AttemptRecord): boolean {
  if (record.state === "cannot-tell") {
    return record.row !== undefined && supersedesCannotTell(record, record.row)
  }
  return !answered(record) && record.state !== "refused"
}

function savedRecord(key: string, record: AttemptRecord): z.infer<typeof AttemptRecordSchema> {
  const { withdrawal } = record
  return {
    key,
    state: record.state,
    ...rowOf(record),
    ...(record.links === undefined || record.links.length === 0
      ? {}
      : { links: [...record.links] }),
    ...(record.posted === undefined ? {} : { posted: record.posted }),
    ...(record.cause === undefined ? {} : { cause: record.cause }),
    ...(withdrawal === undefined
      ? {}
      : {
          withdrawal: {
            reason: withdrawal.reason,
            ...(withdrawal.recordedAt === undefined ? {} : { recorded_at: withdrawal.recordedAt }),
            ...(withdrawal.unnamed === true ? { unnamed: true as const } : {}),
            ...(withdrawal.afterWrite === true ? { after_write: true as const } : {}),
          },
        }),
    ...(record.receipt === undefined ? {} : { receipt: record.receipt }),
    ...(record.drop === undefined ? {} : { drop: record.drop }),
    ...(record.since === undefined ? {} : { since: record.since }),
    ...(record.wrote === undefined ? {} : { wrote: record.wrote }),
    ...(record.modRecord === undefined ? {} : { mod_record: record.modRecord }),
    ...(record.taken === undefined ? {} : { taken: record.taken }),
    ...(record.wordsDigest === undefined ? {} : { words_digest: record.wordsDigest }),
    ...(record.eventId === undefined ? {} : { event_id: record.eventId }),
    ...(record.withdrawnLate === undefined ? {} : { withdrawn_late: record.withdrawnLate }),
    ...(record.earlierRelease === true ? {} : { rv: RECORD_RV }),
  }
}

function recordOf(saved: z.infer<typeof AttemptRecordSchema>): AttemptRecord {
  const { withdrawal } = saved
  const fields = {
    ...rowOf(saved),
    ...(saved.links === undefined || saved.links.length === 0 ? {} : { links: saved.links }),
    ...(saved.posted === undefined ? {} : { posted: saved.posted }),
    ...(withdrawal === undefined
      ? {}
      : {
          withdrawal: {
            reason: withdrawal.reason,
            ...(withdrawal.recorded_at === undefined ? {} : { recordedAt: withdrawal.recorded_at }),
            ...(withdrawal.unnamed === true ? { unnamed: true as const } : {}),
            restored: true as const,
            ...(withdrawal.after_write === true ? { afterWrite: true as const } : {}),
          },
        }),
    ...(saved.receipt === undefined ? {} : { receipt: saved.receipt }),
    ...(saved.since === undefined ? {} : { since: saved.since }),
    ...(saved.wrote === undefined
      ? {}
      : { wrote: saved.wrote === "open" ? ("unknown" as const) : saved.wrote }),
    ...(saved.mod_record === undefined ? {} : { modRecord: saved.mod_record }),
    ...(saved.taken === undefined ? {} : { taken: saved.taken }),
    ...(saved.words_digest === undefined ? {} : { wordsDigest: saved.words_digest }),
    ...(saved.event_id === undefined ? {} : { eventId: saved.event_id }),
    ...(saved.withdrawn_late === undefined ? {} : { withdrawnLate: saved.withdrawn_late }),
    ...((saved.rv ?? 0) >= RECORD_RV ? {} : { earlierRelease: true as const }),
  }
  if (saved.state === "given-up" && saved.drop !== undefined) {
    return { ...fields, state: "given-up", drop: saved.drop }
  }
  if (saved.state === "cannot-tell" || saved.state === "given-up") {
    return { ...fields, state: "cannot-tell", cause: saved.cause ?? "missing" }
  }
  return {
    ...fields,
    ...(saved.state === "handed" && saved.wrote === "refused" && saved.drop !== undefined
      ? { drop: saved.drop }
      : {}),
    state:
      saved.state === "row-by-identity" && saved.named !== "attempt" ? "row-by-words" : saved.state,
  }
}

const awaitsAnswer = (record: AttemptRecord): boolean =>
  record.state === "reserved" ||
  record.state === "handed" ||
  record.state === "prompt-taken" ||
  record.state === "row-by-words" ||
  record.state === "row-by-identity"

export function restoredRecords(restored: UserTurnStateFile): readonly [string, AttemptRecord][] {
  if (restored.attempts !== undefined) {
    return restored.attempts.map((saved): [string, AttemptRecord] => [saved.key, recordOf(saved)])
  }
  const awaitedTakes = new Set(restored.take_pending ?? [])
  const takenRows = takenWatchRows(restored)
  return (restored.receipt_states ?? []).map(([key, status]): [string, AttemptRecord] => {
    const taken = takenRows.get(key)
    if (taken !== undefined)
      return [key, { state: "row-by-identity", row: taken, named: "attempt" }]
    if (status === "reserved")
      return [key, { state: "cannot-tell", posted: false, cause: "missing" }]
    if (status !== "written" || !awaitedTakes.has(key)) return [key, { state: status }]
    const { ownId } = ownIdOf(key)
    return [
      key,
      ownId === undefined
        ? { state: "cannot-tell", posted: false, cause: "missing" }
        : { state: "row-by-identity", row: ownId, named: "attempt" },
    ]
  })
}

function keepsWithdrawal(restored: UserTurnStateFile): (key: string) => boolean {
  const withdrawn = new Set(restored.withdrawn?.map(([key]) => key))
  const owedApart = new Set(restored.withdrawn_after_write ?? [])
  return (key) => withdrawn.has(key) && !owedApart.has(key)
}

function takenWatchRows(restored: UserTurnStateFile): ReadonlyMap<string, string> {
  const rehanded = new Map(restored.row_uuids ?? [])
  const keeps = keepsWithdrawal(restored)
  const takenRows = new Map<string, string>()
  for (const { key, uuid, take } of restored.late_writes ?? []) {
    if (!take || keeps(key)) continue
    const again = rehanded.get(key)
    if (uuid === ownIdOf(key).ownId || uuid === again) takenRows.set(key, again ?? uuid)
  }
  return takenRows
}

function writtenAwaitingTake(restored: UserTurnStateFile): readonly string[] {
  const awaited = new Set(restored.take_pending ?? [])
  const keeps = keepsWithdrawal(restored)
  return (restored.receipt_states ?? []).flatMap(([key, status]) =>
    status === "written" && awaited.has(key) && ownIdOf(key).ownId !== undefined && !keeps(key)
      ? [key]
      : [],
  )
}

export function restoredTakesPending(restored: UserTurnStateFile): boolean {
  return restored.attempts === undefined && writtenAwaitingTake(restored).length > 0
}

export type CardReply = InboxDrop | "transcript_unread"

const LASTING_DROPS: readonly InboxDrop[] = ["hook", "prompt_check"]
const CARD_REPLIES: readonly CardReply[] = [...LASTING_DROPS, "transcript_unread"]
const LATE_ACCEPT_REASONS: readonly LateAcceptReason[] = ["before_receipts", "behind_bridge_hold"]

function savedPairs<T extends string>(
  saved: readonly (readonly [string, string])[] | undefined,
  known: readonly T[],
): [string, T][] {
  return (saved ?? []).flatMap(([key, value]): [string, T][] => {
    const kind = known.find((each) => each === value)
    return kind === undefined ? [] : [[key, kind]]
  })
}

export interface UnreadNativeRows {
  readonly read: () => Promise<ReadonlySet<string>>
}

export const STOP_SAVE_RETRY_MS = 250

function stopRecordsSave(
  afterWrites: (persist: () => Promise<void>) => Promise<void>,
  save: () => Promise<void>,
  warn: (text: string) => void,
): () => Promise<void> {
  let running: Promise<void> | undefined
  let unsaved = false
  const run = async (): Promise<void> => {
    let warned = false
    while (unsaved) {
      try {
        await afterWrites(() => {
          unsaved = false
          return save()
        })
      } catch (error) {
        unsaved = true
        if (!warned) {
          warn(
            `could not save a Stop's records — ${messageFor(error)}; saving them again until a save lands`,
          )
          warned = true
        }
        const waited = Promise.withResolvers<void>()
        setTimeout(waited.resolve, STOP_SAVE_RETRY_MS).unref()
        await waited.promise
      }
    }
    running = undefined
  }
  return () => {
    unsaved = true
    running ??= run()
    return running
  }
}

export function userTurnState(
  file: string,
  restored: UserTurnStateFile,
  now?: () => number,
  nativeRows?: ReadonlySet<string> | UnreadNativeRows,
  syncRow?: NativeRowSync,
  options?: { readonly receiptBridge?: false; readonly warn?: (text: string) => void },
): RecordTurnState
export function userTurnState(
  file: string,
  restored: UserTurnStateFile,
  now: (() => number) | undefined,
  nativeRows: ReadonlySet<string> | UnreadNativeRows | undefined,
  syncRow: NativeRowSync | undefined,
  options: { readonly receiptBridge: true; readonly warn?: (text: string) => void },
): ReceiptTurnState
export function userTurnState(
  file: string,
  restored: UserTurnStateFile,
  now?: () => number,
  nativeRows?: ReadonlySet<string> | UnreadNativeRows,
  syncRow?: NativeRowSync,
  options?: { readonly receiptBridge?: boolean; readonly warn?: (text: string) => void },
): UserTurnState
export function userTurnState(
  file: string,
  restored: UserTurnStateFile,
  now: () => number = () => Date.now(),
  nativeRows?: ReadonlySet<string> | UnreadNativeRows,
  syncRow?: NativeRowSync,
  {
    receiptBridge = false,
    warn = () => undefined,
  }: { readonly receiptBridge?: boolean; readonly warn?: (text: string) => void } = {},
): UserTurnState {
  return receiptBridge
    ? receiptTurnState(file, restored, now, warn, nativeRows, syncRow)
    : recordTurnState(file, restored, now, warn, nativeRows, syncRow)
}

function recordTurnState(
  file: string,
  restored: UserTurnStateFile,
  now: () => number,
  warn: (text: string) => void,
  nativeRows?: ReadonlySet<string> | UnreadNativeRows,
  syncRow?: NativeRowSync,
): RecordTurnState {
  const handled = new Set(restored.handled)
  const beforeReceipts = new Set(restored.handled_before_receipts ?? restored.handled)
  const commands = new Map<string, CommandReceipt>(
    restored.commands.map(([key, receipt]) => [
      key,
      receipt === "started" ? "interrupted" : receipt,
    ]),
  )
  const recoveryKeys = new Set(restored.commands.map(([key]) => key))
  const records = new Map<string, AttemptRecord>(restoredRecords(restored))
  const recordOfRow = new Map<string, string>()
  for (const [key, record] of records) {
    if (record.row !== undefined) recordOfRow.set(record.row, key)
  }
  const withdrawals = new Map<string, Withdrawal>()
  const withdrawalAge = new Set<string>()
  const recordedTimes = new Map(restored.withdrawn_recorded_at ?? [])
  const owedApart = new Set(restored.withdrawn_after_write ?? [])
  for (const [key, reason] of restored.withdrawn ?? []) {
    withdrawalAge.add(key)
    const record = records.get(key)
    if (
      record?.state === "withdrawn" ||
      (restored.attempts !== undefined && record !== undefined)
    ) {
      continue
    }
    const recordedAt = recordedTimes.get(key)
    const withdrawal: Withdrawal = {
      reason,
      ...(recordedAt === undefined ? {} : { recordedAt }),
      restored: true,
      ...(owedApart.has(key) ? { afterWrite: true as const } : {}),
    }
    if (record !== undefined) records.set(key, withdrawnRecord(record, withdrawal))
    else withdrawals.set(key, withdrawal)
  }
  for (const [key, record] of records) {
    if (record.state === "withdrawn") withdrawalAge.add(key)
  }
  const withdrawalOf = (key: string): Withdrawal | undefined =>
    records.get(key)?.withdrawal ?? withdrawals.get(key)
  const unsynced = new Set<string>()
  const handing = new Set<string>()
  const confirmedWrites = new Set<string>(
    restored.attempts === undefined
      ? []
      : (restored.take_confirmed ?? []).filter((key) => {
          const record = records.get(key)
          return record !== undefined && savedLifecycle(record) === "confirmed"
        }),
  )
  const setRecord = (key: string, given: AttemptRecord): void => {
    const pending = given.state !== "withdrawn" ? withdrawals.get(key) : undefined
    const moved = pending === undefined ? given : withdrawnRecord(given, pending)
    const keepsBound =
      moved.state === "cannot-tell"
        ? moved.posted !== true
        : awaitsAnswer(moved) && moved.state !== "row-by-identity"
    const keepsWrites = keepsBound || moved.state === "cannot-tell"
    const { since: _since, wrote, modRecord: _modRecord, ...unbound } = moved
    const timed: AttemptRecord =
      keepsBound ||
      (moved.since === undefined &&
        moved.modRecord === undefined &&
        (keepsWrites || wrote === undefined))
        ? moved
        : keepsWrites && wrote !== undefined
          ? { ...unbound, wrote }
          : unbound
    const { wordsDigest: _words, ...withoutWords } = timed
    const worded: AttemptRecord =
      owedUnknownMark(timed) || timed.state === "handed" || timed.wordsDigest === undefined
        ? timed
        : withoutWords
    const { eventId: _event, ...withoutEvent } = worded
    const evented: AttemptRecord =
      worded.state === "handed" || worded.eventId === undefined ? worded : withoutEvent
    const { taken: _taken, ...untaken } = evented
    const record: AttemptRecord =
      evented.taken === undefined ||
      evented.state === "prompt-taken" ||
      evented.state === "row-by-words" ||
      evented.state === "cannot-tell"
        ? evented
        : untaken
    const previous = records.get(key)?.row
    if (previous !== undefined && previous !== record.row && recordOfRow.get(previous) === key) {
      recordOfRow.delete(previous)
    }
    records.set(key, record)
    if (record.row !== undefined) recordOfRow.set(record.row, key)
    if (record.state === "withdrawn") withdrawals.delete(key)
  }
  const dropRecord = (key: string): void => {
    const record = records.get(key)
    records.delete(key)
    confirmedWrites.delete(key)
    if (record?.row !== undefined && recordOfRow.get(record.row) === key) {
      recordOfRow.delete(record.row)
    }
    if (record?.withdrawal !== undefined) withdrawals.set(key, record.withdrawal)
  }
  const putWithdrawal = (key: string, withdrawal: Withdrawal): void => {
    const record = records.get(key)
    if (record !== undefined) setRecord(key, withdrawnRecord(record, withdrawal))
    else withdrawals.set(key, withdrawal)
  }
  const lifecycleOf = (key: string): ReceiptLifecycle | undefined => {
    const record = records.get(key)
    if (record === undefined) return undefined
    const saved = savedLifecycle(record)
    return saved === "reserved" && unsynced.has(key) ? "written" : saved
  }
  const recoverNative = new Set<string>()
  const restoredRows = new Map<string, string>()
  const restoredByRow = new Map<string, string>()
  const candidates =
    restored.attempts === undefined
      ? restoredNativeCandidates(restored)
      : recordedNativeCandidates(records, commands)
  for (const { key, messageId, attempt } of candidates) {
    const own = inboxAttemptUUID({ messageId, attempt })
    restoredRows.set(key, own)
    restoredByRow.set(own, key)
  }
  const takesAwaited = new Set(restored.attempts === undefined ? writtenAwaitingTake(restored) : [])
  const takeUnrecorded = (key: string): boolean =>
    restoredRows.has(key) || legacyConflicts.has(key) || takesAwaited.has(key)
  const newlyWritten = new Set<string>()
  const takesKept = new Set<string>()
  const takeProved = (key: string): void => {
    if (takesKept.has(key)) return
    rememberBounded(takesKept, key, HANDLED_ATTEMPTS_MAX)
    newlyWritten.add(key)
  }
  const countWritten = (key: string): void => {
    if (recoverNative.has(key)) return
    recoverNative.add(key)
    if (lifecycleOf(key) !== "reserved") return
    if (takeUnrecorded(key)) takeProved(key)
  }
  const stopUnknown = new Set<string>()
  const covered = new Map<string, number>(restored.stop_covered ?? [])
  const coveredWords = new Map<string, string>(restored.stop_covered_words ?? [])
  const leaveUnknown = (key: string, row?: string, since?: number, words?: string): void => {
    if (!mayMarkUnknown(key)) return
    stopUnknown.add(key)
    const record = records.get(key)
    if (record === undefined || !awaitsAnswer(record)) return
    setRecord(key, {
      ...record,
      state: "cannot-tell",
      posted: false,
      cause: "unknown",
      ...(row === undefined || record.row !== undefined ? {} : { row, named: "attempt" as const }),
      ...(since === undefined || record.since !== undefined ? {} : { since }),
      ...(words === undefined || record.wordsDigest !== undefined ? {} : { wordsDigest: words }),
    })
  }
  const legacyConflicts = new Set<string>()
  const rowUuids = new Map<string, string>()
  const rowUuidAttempts = new Map<string, string>()
  for (const [key, row] of restored.row_uuids ?? []) {
    const parsed = parseAttemptKey(key)
    if (parsed === undefined || parsed.attempt > ATTEMPT_MAX) continue
    rowUuids.set(key, row)
    rowUuidAttempts.set(row, key)
  }
  const restOnOwnRow = (key: string): void => {
    stopUnknown.delete(key)
    const record = records.get(key)
    const own = restoredRows.get(key)
    if (own === undefined || record?.state !== "cannot-tell") return
    if (ownRowDecides(record)) {
      setRecord(key, {
        ...(record.links === undefined ? {} : { links: record.links }),
        state: "row-by-identity",
        row: own,
        named: "attempt",
      })
    } else if (
      record.posted === true &&
      (record.cause === "missing" || record.cause === "unknown") &&
      record.row === undefined
    ) {
      setRecord(key, { ...record, row: own, named: "attempt" })
    }
  }
  const ownRowFound = (key: string): void => {
    countWritten(key)
    nativeUnknown.delete(key)
    restOnOwnRow(key)
    legacyConflicts.delete(key)
  }
  const takeRows = (found: ReadonlySet<string>, keys: Iterable<string>): void => {
    for (const key of keys) {
      const own = restoredRows.get(key)
      if (own === undefined) continue
      const rehanded = rowUuids.get(key)
      if (found.has(own) || (rehanded !== undefined && found.has(rehanded))) ownRowFound(key)
    }
  }
  const nativeUnknown = new Set<string>()
  let readNative: (() => Promise<ReadonlySet<string>>) | undefined
  let readingNative: Promise<void> | undefined
  if (nativeRows !== undefined && "read" in nativeRows) {
    readNative = nativeRows.read
    for (const key of restoredRows.keys()) nativeUnknown.add(key)
  } else if (nativeRows !== undefined) {
    takeRows(nativeRows, restoredRows.keys())
  }
  const syncRows = (key: string): ReadonlySet<string> => {
    const record = records.get(key)
    const candidates = new Set<string>()
    const row = record?.row
    if (
      record !== undefined &&
      row !== undefined &&
      (record.state === "row-by-identity" ||
        record.state === "row-by-words" ||
        record.state === "written" ||
        supersedesCannotTell(record, row))
    ) {
      candidates.add(row)
    }
    const own = ownIdOf(key).ownId
    if (own !== undefined) candidates.add(own)
    const rehanded = rowUuids.get(key)
    if (rehanded !== undefined) candidates.add(rehanded)
    return candidates
  }
  const takesUnread = new Set<string>()
  if (restored.attempts === undefined) {
    for (const key of takenWatchRows(restored).keys()) countWritten(key)
    const read = nativeRows !== undefined && !("read" in nativeRows) ? nativeRows : undefined
    for (const key of takesAwaited) {
      if (read !== undefined && [...syncRows(key)].some((row) => read.has(row))) countWritten(key)
      else takesUnread.add(key)
    }
  }
  const hostQueued = new Set(restored.host_queued ?? [])
  const confirmingNative = new Map<string, Promise<void>>()
  const commandReplies = new Set<string>()
  const rows = new Map<string, { messageId: string; exact: boolean; attempt?: string }>(
    restored.rows.map(({ row, message_id, exact, attempt }) => [
      row,
      {
        messageId: message_id,
        exact: exact === true,
        ...(exact === true && attempt !== undefined ? { attempt } : {}),
      },
    ]),
  )
  const rowAttempt = (
    row: string,
    messageId: string,
  ): { readonly key: string; readonly byId: boolean } | undefined => {
    const own = attemptOfInboxRow(messageId, row)
    if (own !== undefined) return { key: handledAttemptKey(messageId, own.attempt), byId: true }
    const rehanded = rowUuidAttempts.get(row)
    if (rehanded !== undefined && parseAttemptKey(rehanded)?.messageId === messageId) {
      return { key: rehanded, byId: true }
    }
    const key = recordOfRow.get(row)
    if (key === undefined || records.get(key)?.named !== "attempt") return undefined
    return parseAttemptKey(key)?.messageId === messageId ? { key, byId: false } : undefined
  }
  const rowNamesMessage = (row: string, messageId: string): boolean =>
    rowAttempt(row, messageId)?.byId === true
  const unlinkFrom = (key: string, row: string): boolean => {
    const record = records.get(key)
    if (record?.links?.includes(row) !== true) return false
    const links = record.links.filter((linked) => linked !== row)
    setRecord(key, links.length === 0 ? withoutLinks(record) : { ...record, links })
    return true
  }
  const unlinkEverywhere = (row: string): boolean => {
    let unlinked = false
    for (const key of [...records.keys()]) unlinked = unlinkFrom(key, row) || unlinked
    return unlinked
  }
  const takeRow = (key: string, row: string, link: RowLink): boolean => {
    const record = records.get(key)
    const attempt = parseAttemptKey(key)
    if (record === undefined || attempt === undefined) return false
    const ownRow = rowAttempt(row, attempt.messageId)
    if (ownRow !== undefined && ownRow.key !== key) return false
    const named: RowNaming = link === "words" ? "words" : "attempt"
    if (record.row === row && record.named === named) return false
    const before =
      record.state === "reserved" ||
      record.state === "handed" ||
      record.state === "prompt-taken" ||
      owedUnknownMark(record)
    const upgrade = record.state === "row-by-words" && link === "identity"
    if (before || upgrade) {
      if (owedUnknownMark(record)) stopUnknown.delete(key)
      const { posted: _posted, cause: _cause, ...kept } = withoutLinks(record)
      setRecord(key, {
        ...kept,
        state: link === "words" ? "row-by-words" : "row-by-identity",
        row,
        named,
      })
      return true
    }
    if (record.row !== undefined) return false
    setRecord(key, { ...record, row, named })
    return true
  }
  const unkeyedRowOf = (messageId: string): string | undefined => {
    for (const [row, recorded] of rows) {
      if (recorded.messageId !== messageId || !recorded.exact) continue
      if (recorded.attempt === undefined && !recordOfRow.has(row)) return row
    }
    return undefined
  }
  const cardReplies = new Map<string, CardReply>(savedPairs(restored.card_replies, CARD_REPLIES))
  const owesGivenUp = (key: string): boolean => {
    const record = records.get(key)
    return record?.state === "given-up" && record.posted !== true && !recoverNative.has(key)
  }
  const standing = (key: string): boolean => records.has(key) && lifecycleOf(key) !== "confirmed"
  const lateAccepts = new Map<string, LateAcceptReason>(
    savedPairs(restored.late_accepts, LATE_ACCEPT_REASONS),
  )
  const handoffsOwed = new Set(restored.handoff_pending ?? [])
  const handoffClears = new Set(restored.handoff_clears ?? [])
  const waiting = new Map(
    (restored.waiting ?? []).map(({ attempt, message_id: messageId, body, mode }) => [
      attempt,
      { messageId, body, mode },
    ]),
  )
  let lastWrite: Promise<void> = Promise.resolve()
  let settled = lastWrite
  const removeWithdrawal = (key: string): void => {
    withdrawalAge.delete(key)
    const current = records.get(key)
    if (current?.state !== "withdrawn") {
      withdrawals.delete(key)
      return
    }
    if (current.receipt !== undefined) {
      setRecord(key, { state: current.receipt, ...rowOf(current) })
    } else setRecord(key, { state: "reserved" })
  }
  let unnamedWrite: Promise<void> | undefined

  const pruneSettled = <Status>(
    records: Map<string, Status>,
    settled: Status,
    onDrop?: (key: string) => void,
  ): void => {
    for (const [key, status] of records) {
      if (records.size <= HANDLED_ATTEMPTS_MAX) break
      if (status !== settled) continue
      records.delete(key)
      onDrop?.(key)
    }
  }
  const rememberCommand = (key: string, status: CommandReceipt): void => {
    commands.set(key, status)
    pruneSettled(commands, "answered")
  }
  const pruneWithdrawals = (): void => {
    for (const key of withdrawalAge) {
      if (withdrawalAge.size <= HANDLED_ATTEMPTS_MAX) break
      const withdrawal = withdrawalOf(key)
      if (withdrawal === undefined) {
        withdrawalAge.delete(key)
        continue
      }
      if (withdrawal.afterWrite === true) continue
      const reservation = lifecycleOf(key)
      if (reservation === "confirmed" || (reservation === undefined && handled.has(key))) {
        removeWithdrawal(key)
      }
    }
  }
  const retireSettledWithdrawal = (key: string): void => {
    if (withdrawals.get(key)?.afterWrite === true) return
    withdrawals.delete(key)
    withdrawalAge.delete(key)
  }
  const forgetReservation = (key: string): void => {
    lateAccepts.delete(key)
    handoffsOwed.delete(key)
  }
  const pruneReceipts = (): void => {
    for (const [key, record] of records) {
      if (records.size <= HANDLED_ATTEMPTS_MAX) break
      if (!answered(record)) continue
      dropRecord(key)
      retireSettledWithdrawal(key)
      forgetReservation(key)
    }
  }
  const retireDroppedHandled = (dropped: string): void => {
    beforeReceipts.delete(dropped)
    if (!records.has(dropped)) retireSettledWithdrawal(dropped)
  }
  const rememberHandled = (key: string): void =>
    rememberBounded(handled, key, HANDLED_ATTEMPTS_MAX, retireDroppedHandled)

  const savedReserved = (key: string): boolean => {
    const record = records.get(key)
    return record !== undefined && savedLifecycle(record) === "reserved"
  }
  const owedCannotTell = (cause: CannotTellCause): string[] =>
    [...records]
      .filter(([, record]) => record.state === "cannot-tell" && record.cause === cause)
      .map(([key]) => key)
      .filter(savedReserved)
  const snapshot = (): string => {
    const allWithdrawals = [...withdrawalAge].flatMap((key): [string, Withdrawal][] => {
      const withdrawal = withdrawalOf(key)
      return withdrawal === undefined ? [] : [[key, withdrawal]]
    })
    const recordedAt = allWithdrawals.flatMap(([key, withdrawal]): [string, number][] =>
      withdrawal.recordedAt === undefined || withdrawal.unnamed === true
        ? []
        : [[key, withdrawal.recordedAt]],
    )
    const unknownWrites = [
      ...new Set([
        ...[...stopUnknown].filter(savedReserved),
        ...[...records]
          .filter(([key, record]) => unknownBesideReceipts(record) && savedReserved(key))
          .map(([key]) => key),
      ]),
    ]
    const unknownSince = unknownWrites.flatMap((key): [string, number][] => {
      const record = records.get(key)
      return owedUnknownMark(record) && record?.since !== undefined ? [[key, record.since]] : []
    })
    const givenUpOwed = [
      ...[...records].flatMap(([key, { state, drop }]): [string, InboxDrop][] =>
        state === "given-up" && drop !== undefined && owesGivenUp(key) ? [[key, drop]] : [],
      ),
      ...[...records].flatMap(([key, { state, posted }]): [string, InboxDrop][] =>
        state === "refused" && posted !== true ? [[key, "prompt_check"]] : [],
      ),
    ]
    const syncFailedKeys = [
      ...new Set([...[...syncFailed].filter(savedReserved), ...owedCannotTell("unsynced")]),
    ]
    const lateAccepted = [...lateAccepts].filter(([key]) => standing(key))
    const owedHandoffs = [...handoffsOwed].filter(standing)
    const heldRows = [...records].flatMap(([key, record]) =>
      standing(key) ? (record.links ?? []).map((row): [string, string] => [key, row]) : [],
    )
    const afterWrite = allWithdrawals
      .filter(([, withdrawal]) => withdrawal.afterWrite === true)
      .map(([key]) => key)
    const receiptStates = [...records].map(([key, record]): [string, ReceiptLifecycle] => [
      key,
      savedLifecycle(record),
    ])
    const takesConfirmed = [...records].flatMap(([key, record]) =>
      savedLifecycle(record) === "written" ||
      (savedLifecycle(record) === "confirmed" && confirmedWrites.has(key))
        ? [key]
        : [],
    )
    const state: UserTurnStateFile = {
      handled: [...handled].slice(-HANDLED_ATTEMPTS_MAX),
      ...(handled.size === 0 ? {} : { handled_before_receipts: [...beforeReceipts] }),
      ...(records.size === 0 ? {} : { receipt_states: receiptStates }),
      ...(records.size === 0
        ? {}
        : {
            attempts: [...records].map(([key, record]) =>
              savedRecord(key, standing(key) ? record : withoutLinks(record)),
            ),
          }),
      ...(hostQueued.size === 0 ? {} : { host_queued: [...hostQueued] }),
      ...(unknownWrites.length === 0 ? {} : { unknown_writes: unknownWrites }),
      ...(unknownSince.length === 0 ? {} : { unknown_since: unknownSince }),
      ...(covered.size === 0 ? {} : { stop_covered: [...covered] }),
      ...(coveredWords.size === 0
        ? {}
        : { stop_covered_words: [...coveredWords].filter(([key]) => covered.has(key)) }),
      ...(allWithdrawals.length === 0
        ? {}
        : {
            withdrawn: allWithdrawals.map(([key, { reason }]): [string, string] => [key, reason]),
            withdrawn_recorded_at: recordedAt,
          }),
      ...(afterWrite.length === 0 ? {} : { withdrawn_after_write: afterWrite }),
      ...(lateAccepted.length === 0 ? {} : { late_accepts: lateAccepted }),
      ...(handoffClears.size === 0 ? {} : { handoff_clears: [...handoffClears] }),
      ...(owedHandoffs.length === 0 ? {} : { handoff_pending: owedHandoffs }),
      ...(takesConfirmed.length === 0 ? {} : { take_confirmed: takesConfirmed }),
      ...(rowUuids.size === 0 ? {} : { row_uuids: [...rowUuids] }),
      ...(givenUpOwed.length === 0 ? {} : { given_up: givenUpOwed }),
      ...(cardReplies.size === 0 ? {} : { card_replies: [...cardReplies] }),
      ...(syncFailedKeys.length === 0 ? {} : { sync_failed: syncFailedKeys }),
      ...(rowSyncFailures.size === 0 ? {} : { row_sync_failures: [...rowSyncFailures.values()] }),
      ...(heldRows.length === 0 ? {} : { held_links: heldRows }),
      commands: [...commands].map(([key, receipt]) => [
        key,
        receipt === "interrupted" ? "started" : receipt,
      ]),
      rows: [...rows].slice(-DELIVERED_ROWS_MAX).map(([row, { messageId, exact, attempt }]) => ({
        row,
        message_id: messageId,
        ...(exact ? { exact } : {}),
        ...(attempt === undefined ? {} : { attempt }),
      })),
      ...(waiting.size > 0 && {
        waiting: [...waiting].map(([attempt, { messageId, body, mode }]) => ({
          attempt,
          message_id: messageId,
          body,
          mode,
        })),
      }),
    }
    return `${JSON.stringify(state)}\n`
  }

  const afterWrites = (persist: () => void | Promise<void>): Promise<void> => {
    const run = settled.then(persist)
    lastWrite = run
    settled = run.catch(() => undefined)
    return run
  }
  const waitingAttempt = (messageId: string): string | undefined => {
    let match: string | undefined
    for (const [key, turn] of waiting) {
      if (turn.messageId !== messageId) continue
      if (match !== undefined) return undefined
      match = key
    }
    return match
  }
  const write = (): Promise<void> => afterWrites(() => writeDurableStateFile(file, snapshot()))
  const saveStopRecords = stopRecordsSave(
    afterWrites,
    () => writeDurableStateFile(file, snapshot()),
    warn,
  )
  const confirm = async (key: string): Promise<void> => {
    const previous = records.get(key)
    const command = commands.get(key)
    const owedCardReply = cardReplies.get(key)
    const proved = nativeWritten(key) && !confirmedWrites.has(key)
    if (withdrawalOf(key) !== undefined && command === "queued") rememberCommand(key, "answered")
    setRecord(key, settledRecord(previous))
    if (proved) confirmedWrites.add(key)
    cardReplies.delete(key)
    if (previous === undefined) pruneReceipts()
    try {
      await write()
    } catch (error) {
      if (previous === undefined) dropRecord(key)
      else setRecord(key, previous)
      if (proved) confirmedWrites.delete(key)
      if (command !== undefined) commands.set(key, command)
      if (owedCardReply !== undefined) cardReplies.set(key, owedCardReply)
      throw error
    }
  }
  const confirmReceipt = (key: string): Promise<void> => (records.has(key) ? confirm(key) : settled)
  const confirmRefusal = async (key: string): Promise<void> => {
    const withdrawal = withdrawalOf(key)
    if (withdrawal?.afterWrite !== true) return confirm(key)
    const { afterWrite: _, ...answered } = withdrawal
    putWithdrawal(key, answered)
    try {
      await (records.has(key) ? write() : confirm(key))
    } catch (error) {
      const current = withdrawalOf(key)
      if (current !== undefined) putWithdrawal(key, { ...current, afterWrite: true })
      throw error
    }
  }
  const recordWritten = (key: string): (() => void) => {
    const withdrawal = withdrawalOf(key)
    if (lifecycleOf(key) !== "reserved" || withdrawal === undefined) return () => undefined
    if (withdrawal.afterWrite === true) return () => undefined
    putWithdrawal(key, { ...withdrawal, afterWrite: true })
    return () => {
      const current = withdrawalOf(key)
      if (current?.afterWrite !== true) return
      const { afterWrite: _, ...before } = current
      putWithdrawal(key, before)
    }
  }
  const markWritten = (key: string): void => {
    const record = records.get(key)
    if (record === undefined || record.state === "written" || rowHeld(key)) return
    if (record.state === "withdrawn") {
      if (record.receipt === undefined && record.withdrawal !== undefined) {
        setRecord(key, withdrawnRecord(record, record.withdrawal, "written"))
      }
      return
    }
    if (record.state === "cannot-tell") {
      if (record.row === undefined || !supersedesCannotTell(record, record.row)) return
    } else if (answered(record) || record.state === "refused") {
      return
    }
    setRecord(key, { state: "written", ...rowOf(record) })
  }

  const rowSyncs = new Map<string, Promise<void>>()
  const syncFailed = new Set(restored.sync_failed ?? [])
  const rowSyncFailures = new Map<string, RowSyncFailure>(
    (restored.row_sync_failures ?? []).map((failure) => [failure.file, failure]),
  )
  const failures: RowSyncFailures = {
    of: (file) => rowSyncFailures.get(file),
    record(failure) {
      const before = rowSyncFailures.get(failure.file)
      rowSyncFailures.set(
        failure.file,
        before === undefined
          ? failure
          : {
              file: failure.file,
              size: Math.max(before.size, failure.size),
              directory: before.directory || failure.directory,
            },
      )
      return write()
    },
  }
  const holdUnsynced = (key: string): void => {
    syncFailed.add(key)
    const record = records.get(key)
    if (record !== undefined && awaitsAnswer(record)) {
      setRecord(key, { ...record, state: "cannot-tell", posted: false, cause: "unsynced" })
    }
  }
  const markingWritten = new Map<string, Promise<void>>()
  const saveMarkedWritten = (key: string): Promise<void> => {
    unsynced.delete(key)
    const marking = markingWritten.get(key)
    if (marking !== undefined) return marking
    const before = records.get(key)
    markWritten(key)
    const marked = records.get(key)
    const saving = write()
    if (before === undefined || marked === before) return saving
    markingWritten.set(key, saving)
    void saving.then(
      () => {
        markingWritten.delete(key)
        if (takeOwed(key) && (before.state === "cannot-tell" || takeUnrecorded(key))) {
          takeProved(key)
        }
      },
      () => {
        markingWritten.delete(key)
        if (records.get(key) === marked) setRecord(key, before)
      },
    )
    return saving
  }
  const saveWritten = (key: string, rejected: () => void = () => undefined): Promise<void> => {
    if (syncRow === undefined || records.get(key)?.state === "written") {
      return saveMarkedWritten(key)
    }
    let synced = rowSyncs.get(key)
    if (synced === undefined) {
      unsynced.add(key)
      synced = syncRow
        .sync(() => syncRows(key), failures)
        .then(
          async (outcome) => {
            if (outcome === "synced") return
            unsynced.delete(key)
            holdUnsynced(key)
            await write().catch(() => undefined)
            throw new NativeRowUnsyncedError(key)
          },
          (error: unknown) => {
            unsynced.delete(key)
            rowSyncs.delete(key)
            rejected()
            throw error
          },
        )
      void synced.catch(() => undefined)
      rememberBoundedEntry(rowSyncs, key, synced, HANDLED_ATTEMPTS_MAX)
    }
    return synced.then(() => saveMarkedWritten(key))
  }

  const confirmCommand = async (key: string): Promise<void> => {
    const status = commands.get(key)
    rememberCommand(key, "answered")
    const previous = withdrawalOf(key) !== undefined ? undefined : records.get(key)
    if (previous !== undefined) setRecord(key, settledRecord(previous))
    try {
      await write()
    } catch (error) {
      if (commands.has(key)) commands.set(key, status ?? "queued")
      if (previous !== undefined) setRecord(key, previous)
      throw error
    }
  }
  const rowHeld = (key: string): boolean => {
    const record = records.get(key)
    return syncFailed.has(key) || (record?.state === "cannot-tell" && record.cause === "unsynced")
  }
  const nativeWritten = (key: string): boolean =>
    !rowHeld(key) &&
    (lifecycleOf(key) === "written" ||
      (lifecycleOf(key) === "reserved" && recoverNative.has(key)) ||
      (records.get(key)?.state === "confirmed" && confirmedWrites.has(key)))
  const takeOwed = (key: string): boolean => nativeWritten(key) || confirmedWrites.has(key)
  const unknownMarked = (key: string): boolean =>
    stopUnknown.has(key) || owedUnknownMark(records.get(key))
  const writeUnknown = (key: string): boolean =>
    (legacyConflicts.has(key) || rowHeld(key) || unknownMarked(key)) &&
    lifecycleOf(key) === "reserved"
  const transcriptUnread = (key: string): boolean =>
    nativeUnknown.has(key) && lifecycleOf(key) === "reserved"
  const mayMarkUnknown = (key: string): boolean =>
    lifecycleOf(key) === "reserved" && withdrawalOf(key) === undefined && !recoverNative.has(key)
  const handle = (key: string, late?: LateAcceptReason): Promise<void> => {
    rememberHandled(key)
    if (!records.has(key)) setRecord(key, { state: "reserved" })
    if (late !== undefined) lateAccepts.set(key, late)
    pruneReceipts()
    return write()
  }
  const stopAnswerDueOf = (key: string): StopAnswerDue | undefined => {
    const withdrawal = withdrawalOf(key)
    if (withdrawal === undefined) return undefined
    if (withdrawal.afterWrite !== true) {
      const receipt = lifecycleOf(key)
      if (receipt === undefined ? handled.has(key) : receipt !== "reserved") return undefined
    }
    return withdrawal.recordedAt === undefined || withdrawal.unnamed === true
      ? { owed: "at-once" }
      : { owed: "after-window", recordedAt: withdrawal.recordedAt }
  }
  const transition = (
    key: string,
    next: (record: AttemptRecord) => AttemptRecord | undefined,
  ): Promise<void> => {
    const record = records.get(key)
    if (record === undefined || record.state === "withdrawn") return settled
    const moved = next(record)
    if (moved === undefined) return settled
    setRecord(key, moved)
    const stored = records.get(key)
    return write().catch((error: unknown) => {
      if (records.get(key) === stored) setRecord(key, record)
      throw error
    })
  }
  const attemptFacts = (key: string): AttemptFacts => {
    const record = records.get(key)
    const withdrawal = record !== undefined ? undefined : withdrawals.get(key)
    return {
      ...(record === undefined ? {} : { record }),
      conflict: legacyConflicts.has(key),
      ownRowRead: recoverNative.has(key) && ownIdOf(key).ownId !== undefined,
      ...(withdrawal === undefined
        ? {}
        : { withdrawal: { posted: stopAnswerDueOf(key) === undefined } }),
    }
  }
  for (const key of records.keys()) if (takeOwed(key)) takeProved(key)
  for (const [key, since] of covered) {
    const record = records.get(key)
    if (record?.state !== "handed" || (record.links?.length ?? 0) > 0) continue
    if (record.wrote !== "refused") {
      leaveUnknown(key, undefined, since, coveredWords.get(key))
      continue
    }
    const { drop } = record
    setRecord(
      key,
      drop === undefined
        ? { ...withoutRefusedDrop(record), state: "refused", posted: false }
        : { state: "given-up", ...rowOf(record), posted: false, drop },
    )
  }
  for (const [key, record] of records) {
    if (record.state === "handed" && record.wrote === "refused" && record.links === undefined) {
      setRecord(key, { ...withoutRefusedDrop(record), state: "reserved" })
    }
  }
  covered.clear()
  coveredWords.clear()
  const wordsUnknown = [...records.values()].some(
    (record) =>
      record.state === "handed" ||
      record.state === "prompt-taken" ||
      (owedUnknownMark(record) && record.wordsDigest === undefined),
  )
  const linkedWords = new Set(
    [...records.values()].flatMap((record) =>
      owedUnknownMark(record) && record.wordsDigest !== undefined && (record.links?.length ?? 0) > 0
        ? [record.wordsDigest]
        : [],
    ),
  )
  const wordWaits = wordsUnknown
    ? []
    : [...records].flatMap(([key, record]) =>
        owedUnknownMark(record) &&
        record.wordsDigest !== undefined &&
        record.since !== undefined &&
        !linkedWords.has(record.wordsDigest)
          ? [{ key, words: record.wordsDigest, since: record.since }]
          : [],
      )
  return {
    kind: "record",
    waiting: (key) => waiting.get(key),
    wait(key, turn) {
      rememberBoundedEntry(waiting, key, turn, HANDLED_ATTEMPTS_MAX)
      return write()
    },
    endWait: (key) => (waiting.delete(key) ? write() : settled),
    waitingAttempt,
    handled: (key) => handled.has(key),
    handledBeforeReceipts: (key) => beforeReceipts.has(key),
    recordBeforeReceipts(key) {
      const recorded = beforeReceipts.has(key)
      rememberHandled(key)
      beforeReceipts.add(key)
      return write().catch((error: unknown) => {
        if (!recorded) beforeReceipts.delete(key)
        throw error
      })
    },
    handle,
    handleWithoutReservation(key) {
      rememberHandled(key)
      return write()
    },
    lateAccept: (key) => (standing(key) ? lateAccepts.get(key) : undefined),
    oweHandoff(key) {
      if (!standing(key) || handoffsOwed.has(key)) return settled
      handoffsOwed.add(key)
      return write().catch((error: unknown) => {
        handoffsOwed.delete(key)
        throw error
      })
    },
    handoffOwed: (key) => standing(key) && handoffsOwed.has(key),
    oweHandoffClear(key) {
      rememberBounded(handoffClears, key, HANDLED_ATTEMPTS_MAX)
    },
    owedHandoffClears: () => [...handoffClears],
    handoffCleared(key) {
      if (!handoffClears.delete(key)) return settled
      return write()
    },
    canRecover: standing,
    async retireReservation(key) {
      const previous = records.get(key)
      if (previous === undefined) return settled
      if (!handled.has(key) && withdrawalOf(key) !== undefined) rememberHandled(key)
      dropRecord(key)
      try {
        await write()
        forgetReservation(key)
      } catch (error) {
        setRecord(key, previous)
        throw error
      }
    },
    hostQueued: (key) => hostQueued.has(key),
    queuedAtHost(key) {
      rememberBounded(hostQueued, key, HANDLED_ATTEMPTS_MAX)
      return write()
    },
    withdrawal: (key) => withdrawalOf(key)?.reason,
    withdrawalRestored: (key) => withdrawalOf(key)?.restored === true,
    withdrawnAttempts: () => [...withdrawalAge].filter((key) => withdrawalOf(key) !== undefined),
    stopAnswerDue: stopAnswerDueOf,
    now,
    withdraw(key, reason) {
      waiting.delete(key)
      if (withdrawalOf(key) === undefined) {
        const receipt = lifecycleOf(key)
        putWithdrawal(key, {
          reason,
          recordedAt: now(),
          ...(receipt === "written" || receipt === "confirmed"
            ? { afterWrite: true as const }
            : {}),
        })
        withdrawalAge.add(key)
        pruneWithdrawals()
      }
      return saveStopRecords()
    },
    withdrawalUnnamed(key) {
      const withdrawal = withdrawalOf(key)
      if (withdrawal === undefined || withdrawal.unnamed === true) return
      putWithdrawal(key, { ...withdrawal, unnamed: true })
      if (withdrawal.recordedAt === undefined || unnamedWrite !== undefined) return
      unnamedWrite = afterWrites(() => {
        unnamedWrite = undefined
        return writeDurableStateFile(file, snapshot())
      })
      void unnamedWrite.catch(() => undefined)
    },
    receiptAttempts: () => [...records.keys()].filter((key) => lifecycleOf(key) !== "confirmed"),
    confirmReceipt,
    confirmRefusal,
    receiptConfirmed: (key) => lifecycleOf(key) === "confirmed",
    nativeWritten,
    nativeUnknown: (key) => transcriptUnread(key) || writeUnknown(key),
    transcriptUnread,
    writeUnknown,
    rowUnsynced: (key) => rowHeld(key) && lifecycleOf(key) === "reserved",
    async rowDropped(key) {
      if (syncFailed.has(key)) return true
      if (syncRow === undefined || rowSyncFailures.size === 0) return false
      if (!(await syncRow.held(syncRows(key), failures))) return false
      syncFailed.add(key)
      return true
    },
    stopLeftUnknown(key) {
      if (!mayMarkUnknown(key) || (records.get(key)?.links?.length ?? 0) > 0) {
        return Promise.resolve()
      }
      leaveUnknown(key)
      return saveStopRecords()
    },
    leftUnknownByStop: (key) => unknownMarked(key) && lifecycleOf(key) === "reserved",
    stopCovered(unknown, coveredNow) {
      for (const { key, row, since, words } of unknown) leaveUnknown(key, row, since, words)
      for (const { key, since, words } of coveredNow) {
        rememberBoundedEntry(covered, key, since, HANDLED_ATTEMPTS_MAX)
        if (words !== undefined)
          rememberBoundedEntry(coveredWords, key, words, HANDLED_ATTEMPTS_MAX)
      }
      return unknown.length === 0 && coveredNow.length === 0 ? settled : saveStopRecords()
    },
    coveredByStop: (key) => covered.has(key),
    uncover(key) {
      covered.delete(key)
      coveredWords.delete(key)
    },
    coverPastBound(key) {
      const since = covered.get(key)
      if (since === undefined) return settled
      leaveUnknown(key, undefined, since, coveredWords.get(key))
      return write()
    },
    coverUnanswered(key, row) {
      const since = covered.get(key)
      if (since === undefined) return settled
      const words = coveredWords.get(key)
      covered.delete(key)
      coveredWords.delete(key)
      const record = records.get(key)
      if (record?.state === "handed" || record?.state === "cannot-tell") {
        setRecord(key, { ...record, wrote: "unknown" })
      }
      leaveUnknown(key, row, since, words)
      return write()
    },
    legacyConflict(key) {
      if (!mayMarkUnknown(key) || legacyConflicts.has(key)) return
      legacyConflicts.add(key)
    },
    nativeRow(uuid) {
      const own = restoredByRow.get(uuid)
      if (own !== undefined) ownRowFound(own)
    },
    readNativeWrites() {
      const read = readNative
      if (read === undefined || nativeUnknown.size === 0) return undefined
      readingNative ??= Promise.resolve()
        .then(read)
        .then((rows) => {
          takeRows(rows, nativeUnknown)
          nativeUnknown.clear()
          readNative = undefined
        })
        .finally(() => {
          readingNative = undefined
        })
      return readingNative
    },
    newWrittenEvidence() {
      const keys: string[] = []
      for (const key of newlyWritten) {
        if (takeOwed(key)) keys.push(key)
        else takesKept.delete(key)
      }
      newlyWritten.clear()
      return keys
    },
    recordNativeWrite(key) {
      const record = records.get(key)
      if (record === undefined) return settled
      if (rowHeld(key)) return Promise.reject(new NativeRowUnsyncedError(key))
      if (!writable(record)) return settled
      return saveWritten(key, recordWritten(key))
    },
    settleNativeWrite(key, receipt, recorded) {
      const pending = confirmingNative.get(key)
      if (pending !== undefined) return pending
      const record = records.get(key)
      if (record === undefined) return settled
      if (rowHeld(key)) return Promise.reject(new NativeRowUnsyncedError(key))
      if (!writable(record)) return settled
      const save = (): Promise<void> => {
        const rejected = recordWritten(key)
        return recorded ?? saveWritten(key, rejected)
      }
      const confirmation = (async () => {
        await save()
        const current = records.get(key)
        if (current === undefined || !writable(current)) return
        await receipt()
        await confirmReceipt(key)
      })().finally(() => confirmingNative.delete(key))
      confirmingNative.set(key, confirmation)
      return confirmation
    },
    command: (key) => commands.get(key),
    commandReplyPending: (key) => commandReplies.has(key),
    queueCommand(key) {
      rememberCommand(key, "queued")
      return write()
    },
    startCommand(key, mayStart, handoff) {
      return afterWrites(() => {
        if (
          !mayStart() ||
          withdrawalOf(key) !== undefined ||
          lifecycleOf(key) === "written" ||
          lifecycleOf(key) === "confirmed" ||
          commands.get(key) !== "queued"
        )
          return
        rememberCommand(key, "started")
        try {
          writeDurableStateFileSync(file, snapshot())
        } catch (error) {
          commands.set(key, "queued")
          throw error
        }
        handoff()
      })
    },
    async settleCommand(key, reply) {
      const status = commands.get(key)
      if (status === "started" || status === "answered") return true
      commandReplies.add(key)
      try {
        rememberCommand(key, status === "interrupted" ? status : "queued")
        await write()
        const withdrawnCommand = withdrawalOf(key) !== undefined
        if (!withdrawnCommand && !(await reply())) return false
        await confirmCommand(key)
        return true
      } finally {
        commandReplies.delete(key)
      }
    },
    confirmCommand,
    messageOf: (row) => {
      const recorded = rows.get(row)
      if (recorded !== undefined) return recorded.messageId
      const key = rowUuidAttempts.get(row) ?? restoredByRow.get(row)
      return key === undefined ? undefined : parseAttemptKey(key)?.messageId
    },
    deliveredRowLink(messageId) {
      let link: RowLink | undefined
      for (const [row, recorded] of rows) {
        if (recorded.messageId !== messageId) continue
        if (recorded.exact || rowNamesMessage(row, messageId)) return "identity"
        link = "words"
      }
      if (link !== undefined) return link
      for (const [key, record] of records) {
        if ((record.links?.length ?? 0) === 0 || !standing(key)) continue
        if (parseAttemptKey(key)?.messageId === messageId) return "words"
      }
      return undefined
    },
    linkRow(row, key) {
      const record = records.get(key)
      if (record === undefined || record.links?.includes(row) === true) return settled
      setRecord(key, { ...record, links: [...(record.links ?? []), row] })
      return write()
    },
    unlinkRow(row, key) {
      return unlinkFrom(key, row) ? write() : settled
    },
    endRowLinks: (row) => (unlinkEverywhere(row) ? write() : settled),
    unansweredCommands: () =>
      [...commands].filter(
        ([key, status]) =>
          recoveryKeys.has(key) && (status === "queued" || status === "interrupted"),
      ),
    delivered(row, messageId, link, key) {
      const exact = link === "identity" && !rowNamesMessage(row, messageId)
      const attempt = exact ? key : undefined
      const recorded = rows.get(row)
      const unlinked = unlinkEverywhere(row)
      const owner = rowAttempt(row, messageId)
      const target = key ?? owner?.key
      const taken = target !== undefined && takeRow(target, row, link)
      const endedWait = target !== undefined && waiting.delete(target)
      if (
        !endedWait &&
        !unlinked &&
        !taken &&
        recorded?.messageId === messageId &&
        (recorded.exact || !exact) &&
        (attempt === undefined || recorded.attempt === attempt)
      ) {
        return lastWrite
      }
      rememberBoundedEntry(
        rows,
        row,
        { messageId, exact, ...(attempt === undefined ? {} : { attempt }) },
        DELIVERED_ROWS_MAX,
      )
      return write()
    },
    record: (key) => records.get(key),
    attemptFacts,
    rowSyncing: (key) => unsynced.has(key),
    handing: (key) => handing.has(key),
    restoredWordWaits: () => wordWaits,
    cannotTellRow(row) {
      const key = recordOfRow.get(row)
      const record = key === undefined ? undefined : records.get(key)
      return record !== undefined && supersedesCannotTell(record, row) ? key : undefined
    },
    supersedable: () =>
      [...records].flatMap(([key, record]) =>
        record.state === "cannot-tell" &&
        record.posted === true &&
        record.row !== undefined &&
        supersedesCannotTell(record, record.row) &&
        !rowHeld(key)
          ? [key]
          : [],
      ),
    rowLanded: (key) =>
      syncRow === undefined ? Promise.resolve(false) : syncRow.holds(() => syncRows(key)),
    async readTakesPending() {
      if (syncRow === undefined) return
      for (const key of [...takesUnread]) {
        const record = records.get(key)
        const restsOnRow =
          record?.state === "row-by-identity" ||
          (record?.state === "withdrawn" && record.withdrawal?.afterWrite === true)
        if (recoverNative.has(key) || !restsOnRow || lifecycleOf(key) !== "reserved") {
          takesUnread.delete(key)
        } else if (await syncRow.holds(() => syncRows(key))) {
          takesUnread.delete(key)
          countWritten(key)
        }
      }
    },
    takeAnswered(key) {
      rememberBounded(takesKept, key, HANDLED_ATTEMPTS_MAX)
    },
    handOver(key, since, words, eventId) {
      let moved = false
      const saving = transition(key, (record) => {
        if (record.state !== "reserved") return undefined
        moved = true
        return {
          ...record,
          state: "handed",
          wrote: record.wrote === "unknown" || record.wrote === "failed" ? record.wrote : "open",
          ...(since === undefined || record.since !== undefined ? {} : { since }),
          ...(words === undefined ? {} : { wordsDigest: words }),
          ...(eventId === undefined ? {} : { eventId }),
        }
      })
      if (!moved) return saving
      handing.add(key)
      return saving.finally(() => handing.delete(key))
    },
    unhand: (key) =>
      transition(key, (record) =>
        record.state === "handed"
          ? {
              ...withoutRefusedDrop(withoutLinks(record)),
              state: "reserved",
              ...(record.wrote === "open" ? { wrote: "refused" as const } : {}),
            }
          : undefined,
      ),
    writeFailed(key) {
      const record = records.get(key)
      if (record?.state !== "handed") return settled
      setRecord(key, { ...record, wrote: "failed" })
      return write()
    },
    writeUnanswered(key) {
      const record = records.get(key)
      if (record?.state !== "handed" || record.wrote === "failed") return settled
      setRecord(key, { ...record, wrote: "unknown" })
      return write()
    },
    writeRefused(key, drop) {
      const record = records.get(key)
      if (record?.state !== "handed") return settled
      setRecord(key, { ...record, wrote: "refused", ...(drop === undefined ? {} : { drop }) })
      return write()
    },
    modRecorded(key, modRecord) {
      const record = records.get(key)
      if (record?.state !== "handed") return
      setRecord(key, { ...record, modRecord })
    },
    takenByHost(key, report) {
      const record = records.get(key)
      if (record === undefined) return settled
      if (record.state === "handed") {
        setRecord(key, { ...record, state: "prompt-taken", taken: { report, posted: false } })
      } else if (
        (record.state === "prompt-taken" ||
          (record.state === "cannot-tell" && record.posted === true)) &&
        record.taken === undefined
      ) {
        setRecord(key, { ...record, taken: { report, posted: false } })
      } else return settled
      return write()
    },
    takenStatusPosted(key) {
      const record = records.get(key)
      if (record?.taken === undefined || record.taken.posted) return settled
      setRecord(key, { ...record, taken: { ...record.taken, posted: true } })
      return write()
    },
    promptTaken(key) {
      const record = records.get(key)
      if (record === undefined) return settled
      if (record.state === "handed") setRecord(key, { ...record, state: "prompt-taken" })
      else if (record.state !== "prompt-taken") return settled
      return write()
    },
    oweCannotTell: (key, cause) => {
      if (cause === "missing") recoverNative.delete(key)
      return transition(key, (record) =>
        awaitsAnswer(record) ||
        record.state === "written" ||
        (record.state === "cannot-tell" && record.posted !== true)
          ? { ...record, state: "cannot-tell", posted: false, cause }
          : undefined,
      )
    },
    oweRefusal: (key) =>
      transition(key, (record) =>
        awaitsAnswer(record) ||
        record.state === "written" ||
        (record.state === "refused" && record.posted !== true) ||
        (record.state === "cannot-tell" && covered.has(key))
          ? { ...withoutLinks(record), state: "refused", posted: false }
          : undefined,
      ),
    oweWithdrawnLate: (key, reason) =>
      transition(key, (record) =>
        record.state === "cannot-tell" && record.cause === "unknown" && record.posted === true
          ? { ...withoutLinks(record), state: "refused", posted: false, withdrawnLate: reason }
          : undefined,
      ),
    attemptsOf: (messageId) =>
      [...records.keys()].filter((key) => parseAttemptKey(key)?.messageId === messageId),
    answerPosted: (key, posted) => transition(key, (record) => postedRecord(record, posted)),
    unkeyedRowOf,
    oweGivenUpReply: (key, drop) =>
      transition(key, (record) =>
        awaitsAnswer(record) ||
        (record.state === "given-up" && record.posted !== true) ||
        (record.state === "cannot-tell" && covered.has(key))
          ? { state: "given-up", ...rowOf(record), posted: false, drop }
          : undefined,
      ),
    givenUpReply: (key) => (owesGivenUp(key) ? records.get(key)?.drop : undefined),
    oweCardReply(key, reply) {
      cardReplies.set(key, reply)
      return write()
    },
    owedCardReplies: () => [...cardReplies.keys()],
    cardReply: (key) => cardReplies.get(key),
    forgoCardReply(key) {
      return cardReplies.delete(key) ? write() : settled
    },
    rowUuid: (key) => rowUuids.get(key),
    rowUuidAttempt: (row) => rowUuidAttempts.get(row),
    saveRowUuid(key, row) {
      const previous = rowUuids.get(key)
      if (previous !== undefined) rowUuidAttempts.delete(previous)
      rowUuids.set(key, row)
      rowUuidAttempts.set(row, key)
      for (const [held, heldRow] of rowUuids) {
        if (rowUuids.size <= DELIVERED_ROWS_MAX) break
        const receipt = lifecycleOf(held)
        if (receipt === "reserved" || receipt === "written") continue
        rowUuids.delete(held)
        rowUuidAttempts.delete(heldRow)
      }
      return write()
    },
    idle: () => settled,
  }
}

function receiptTurnState(
  file: string,
  restored: UserTurnStateFile,
  now: () => number,
  warn: (text: string) => void,
  nativeRows?: ReadonlySet<string> | UnreadNativeRows,
  syncRow?: NativeRowSync,
): ReceiptTurnState {
  const handled = new Set(restored.handled)
  const beforeReceipts = new Set(restored.handled_before_receipts ?? restored.handled)
  const commands = new Map<string, CommandReceipt>(
    restored.commands.map(([key, receipt]) => [
      key,
      receipt === "started" ? "interrupted" : receipt,
    ]),
  )
  const recoveryKeys = new Set(restored.commands.map(([key]) => key))
  const receipts = new Map<string, ReceiptLifecycle>(restored.receipt_states ?? [])
  const ownRowAnswers = new Set(
    (restored.cannot_tell_own_row ?? []).filter((key) => receipts.get(key) === "confirmed"),
  )
  const reopened = new Set<string>()
  const recoverNative = new Set<string>()
  const restoredRows = new Map<string, { readonly own: string; readonly legacy: string }>()
  const restoredByRow = new Map<string, string>()
  const restoredByLegacyRow = new Map<string, string[]>()
  for (const { key, messageId, attempt } of restoredNativeCandidates(restored)) {
    const own = inboxAttemptUUID({ messageId, attempt })
    const legacy = inboxUserUUID(messageId)
    restoredRows.set(key, { own, legacy })
    restoredByRow.set(own, key)
    const keys = restoredByLegacyRow.get(legacy)
    if (keys === undefined) restoredByLegacyRow.set(legacy, [key])
    else keys.push(key)
  }
  const unanswered = new Map<string, number>()
  const handedWaitStarts = new Map<string, number>(restored.handed_since ?? [])
  const newlyWritten = new Set<string>()
  const countWritten = (key: string): void => {
    if (recoverNative.has(key)) return
    recoverNative.add(key)
    if (receipts.get(key) !== "reserved") return
    if (restoredRows.has(key) || legacyConflicts.has(key)) newlyWritten.add(key)
  }
  const legacyUnknown = new Set<string>()
  const stopUnknown = new Set<string>()
  for (const key of restored.unknown_writes ?? []) {
    if (!restoredRows.has(key)) continue
    stopUnknown.add(key)
    legacyUnknown.add(key)
  }
  const unknownSince = new Map<string, number>(
    (restored.unknown_since ?? []).filter(([key]) => stopUnknown.has(key)),
  )
  const covered = new Map<string, number>(restored.stop_covered ?? [])
  const leaveUnknown = (key: string, since?: number): void => {
    if (!mayMarkUnknown(key)) return
    legacyUnknown.add(key)
    stopUnknown.add(key)
    if (since !== undefined && !unknownSince.has(key)) unknownSince.set(key, since)
  }
  const seenTags = new Set<string>()
  const messageTag = (key: string): string | undefined => {
    const parsed = parseAttemptKey(key)
    return parsed === undefined ? undefined : inboxUserUUID(parsed.messageId)
  }
  const legacyConflicts = new Map<string, string | undefined>()
  const rowUuids = new Map<string, string>()
  const rowUuidAttempts = new Map<string, string>()
  for (const [key, row] of restored.row_uuids ?? []) {
    const parsed = parseAttemptKey(key)
    if (parsed === undefined || parsed.attempt > ATTEMPT_MAX) continue
    rowUuids.set(key, row)
    rowUuidAttempts.set(row, key)
  }
  const writeProvedByOwnEvidence = (key: string): void => {
    countWritten(key)
    nativeUnknown.delete(key)
    legacyUnknown.delete(key)
    stopUnknown.delete(key)
    legacyConflicts.delete(key)
  }
  const takeRows = (found: ReadonlySet<string>, keys: Iterable<string>): void => {
    for (const key of keys) {
      const rows = restoredRows.get(key)
      if (rows === undefined) continue
      const rehanded = rowUuids.get(key)
      if (found.has(rows.own) || (rehanded !== undefined && found.has(rehanded))) {
        writeProvedByOwnEvidence(key)
      } else if (found.has(rows.legacy)) {
        seenTags.add(rows.legacy)
        if (!withdrawals.has(key)) legacyUnknown.add(key)
      }
    }
  }
  const lateRowsRead = new Set<string>()
  const takeLateRows = (found: ReadonlySet<string>): void => {
    for (const { key, uuid, row } of restored.late_writes ?? []) {
      const rehanded = rowUuids.get(key)
      if (!row && (found.has(uuid) || (rehanded !== undefined && found.has(rehanded)))) {
        lateRowsRead.add(uuid)
      }
    }
  }
  const recordedTimes = new Map(restored.withdrawn_recorded_at ?? [])
  const owedApart = new Set(restored.withdrawn_after_write ?? [])
  const withdrawals = new Map<string, Withdrawal>(
    (restored.withdrawn ?? []).map(([key, reason]): [string, Withdrawal] => {
      const afterWrite = owedApart.has(key) ? { afterWrite: true as const } : {}
      const recordedAt = recordedTimes.get(key)
      return [
        key,
        recordedAt === undefined
          ? { reason, restored: true, ...afterWrite }
          : { reason, recordedAt, restored: true, ...afterWrite },
      ]
    }),
  )
  const nativeUnknown = new Set<string>()
  let lateRowsUnknown = false
  let readNative: (() => Promise<ReadonlySet<string>>) | undefined
  let readingNative: Promise<void> | undefined
  if (nativeRows !== undefined && "read" in nativeRows) {
    readNative = nativeRows.read
    for (const key of restoredRows.keys()) nativeUnknown.add(key)
    lateRowsUnknown = lateRowsUnread(restored)
  } else if (nativeRows !== undefined) {
    takeRows(nativeRows, restoredRows.keys())
    takeLateRows(nativeRows)
  }
  const hostQueued = new Set(restored.host_queued ?? [])
  const confirmingNative = new Map<string, Promise<void>>()
  const commandReplies = new Set<string>()
  const rows = new Map<string, { messageId: string; exact: boolean; attempt?: string }>(
    restored.rows.map(({ row, message_id, exact, attempt }) => [
      row,
      {
        messageId: message_id,
        exact: exact === true,
        ...(exact === true && attempt !== undefined ? { attempt } : {}),
      },
    ]),
  )
  const heldLinks = new Map<string, Set<string>>()
  const restoredLinks = restored.held_links ?? []
  for (const [key, row] of restoredLinks) {
    const keys = heldLinks.get(row)
    if (keys === undefined) heldLinks.set(row, new Set([key]))
    else keys.add(key)
  }
  const rowNamesMessage = (row: string, messageId: string): boolean => {
    if (row === inboxUserUUID(messageId) || attemptOfInboxRow(messageId, row) !== undefined) {
      return true
    }
    const rehandedFor = rowUuidAttempts.get(row)
    return rehandedFor !== undefined && parseAttemptKey(rehandedFor)?.messageId === messageId
  }
  let inboxHolds: readonly InboxHold[] = restored.inbox_holds ?? []
  let inboxHeld: InboxHeldLines | undefined = restored.inbox_held
  let lateWrites: readonly LateWrite[] = restored.late_writes ?? []
  const handoffsRefused = new Set(restored.handoff_refused ?? [])
  const givenUp = new Map<string, InboxDrop>(savedPairs(restored.given_up, LASTING_DROPS))
  const cardReplies = new Map<string, CardReply>(savedPairs(restored.card_replies, CARD_REPLIES))
  const owesGivenUp = (key: string): boolean =>
    givenUp.has(key) && receipts.get(key) === "reserved" && !recoverNative.has(key)
  const takePending = new Set(restored.take_pending ?? [])
  const confirmedTakes = new Set(restored.take_confirmed ?? [])
  const awaitsTake = (key: string): boolean => {
    const receipt = receipts.get(key)
    return (
      takePending.has(key) &&
      (receipt === "reserved" || receipt === "written" || ownRowAnswers.has(key))
    )
  }
  const standing = (key: string): boolean => receipts.has(key) && receipts.get(key) !== "confirmed"
  const lateAccepts = new Map<string, LateAcceptReason>(
    savedPairs(restored.late_accepts, LATE_ACCEPT_REASONS),
  )
  const handoffsOwed = new Set(restored.handoff_pending ?? [])
  let lastWrite: Promise<void> = Promise.resolve()
  let settled = lastWrite
  let unnamedWrite: Promise<void> | undefined

  const pruneSettled = <Status>(
    records: Map<string, Status>,
    settled: Status,
    onDrop?: (key: string) => void,
  ): void => {
    for (const [key, status] of records) {
      if (records.size <= HANDLED_ATTEMPTS_MAX) break
      if (status !== settled) continue
      records.delete(key)
      onDrop?.(key)
    }
  }
  const rememberCommand = (key: string, status: CommandReceipt): void => {
    commands.set(key, status)
    pruneSettled(commands, "answered")
  }
  const pruneWithdrawals = (): void => {
    for (const [key, withdrawal] of withdrawals) {
      if (withdrawals.size <= HANDLED_ATTEMPTS_MAX) break
      if (withdrawal.afterWrite === true) continue
      const reservation = receipts.get(key)
      if (reservation === "confirmed" || (reservation === undefined && handled.has(key))) {
        withdrawals.delete(key)
      }
    }
  }
  const retireSettledWithdrawal = (key: string): void => {
    if (withdrawals.get(key)?.afterWrite !== true) withdrawals.delete(key)
  }
  const forgetReservation = (key: string): void => {
    lateAccepts.delete(key)
    handoffsOwed.delete(key)
    takePending.delete(key)
    handedWaitStarts.delete(key)
    ownRowAnswers.delete(key)
    reopened.delete(key)
  }
  const pruneReceipts = (): void =>
    pruneSettled(receipts, "confirmed", (key) => {
      retireSettledWithdrawal(key)
      forgetReservation(key)
    })
  const retireDroppedHandled = (dropped: string): void => {
    beforeReceipts.delete(dropped)
    if (!receipts.has(dropped)) retireSettledWithdrawal(dropped)
  }
  const rememberHandled = (key: string): void =>
    rememberBounded(handled, key, HANDLED_ATTEMPTS_MAX, retireDroppedHandled)

  const snapshot = (): string => {
    const recordedAt = [...withdrawals].flatMap(([key, withdrawal]): [string, number][] =>
      withdrawal.recordedAt === undefined || withdrawal.unnamed === true
        ? []
        : [[key, withdrawal.recordedAt]],
    )
    const unknownWrites = [...stopUnknown].filter((key) => receipts.get(key) === "reserved")
    const unknownSinceSaved = [...unknownSince].filter(([key]) => unknownWrites.includes(key))
    const handedSince = [...handedWaitStarts].filter(([key]) => receipts.get(key) === "reserved")
    const givenUpOwed = [...givenUp].filter(([key]) => owesGivenUp(key))
    const syncFailedKeys = [...syncFailed].filter((key) => receipts.get(key) === "reserved")
    const awaitingTake = [...takePending].filter(awaitsTake)
    const takesConfirmed = [...confirmedTakes].filter((key) => {
      const receipt = receipts.get(key)
      return receipt === "reserved" || receipt === "written"
    })
    const lateAccepted = [...lateAccepts].filter(([key]) => standing(key))
    const owedHandoffs = [...handoffsOwed].filter(standing)
    const heldRows = [...heldLinks].flatMap(([row, keys]) =>
      [...keys].filter(standing).map((key): [string, string] => [key, row]),
    )
    const afterWrite = [...withdrawals]
      .filter(([, withdrawal]) => withdrawal.afterWrite === true)
      .map(([key]) => key)
    const state: UserTurnStateFile = {
      handled: [...handled].slice(-HANDLED_ATTEMPTS_MAX),
      ...(handled.size === 0 ? {} : { handled_before_receipts: [...beforeReceipts] }),
      ...(receipts.size === 0
        ? {}
        : {
            receipt_states: [...receipts].map(([key, status]): [string, ReceiptLifecycle] => [
              key,
              status === "written" && unsynced.has(key) ? "reserved" : status,
            ]),
          }),
      ...(hostQueued.size === 0 ? {} : { host_queued: [...hostQueued] }),
      ...(unknownWrites.length === 0 ? {} : { unknown_writes: unknownWrites }),
      ...(unknownSinceSaved.length === 0 ? {} : { unknown_since: unknownSinceSaved }),
      ...(covered.size === 0 ? {} : { stop_covered: [...covered] }),
      ...(handedSince.length === 0 ? {} : { handed_since: handedSince }),
      ...(withdrawals.size === 0
        ? {}
        : {
            withdrawn: [...withdrawals].map(([key, { reason }]): [string, string] => [key, reason]),
            withdrawn_recorded_at: recordedAt,
          }),
      ...(afterWrite.length === 0 ? {} : { withdrawn_after_write: afterWrite }),
      ...(inboxHolds.length === 0
        ? {}
        : { inbox_holds: inboxHolds.map(([id, uuid]): [string, string] => [id, uuid]) }),
      ...(inboxHolds.length === 0 || inboxHeld === undefined
        ? {}
        : {
            inbox_held: {
              since: inboxHeld.since,
              lines: inboxHeld.lines.map(([id, uuid]): [string, string] => [id, uuid]),
            },
          }),
      ...(lateAccepted.length === 0 ? {} : { late_accepts: lateAccepted }),
      ...(owedHandoffs.length === 0 ? {} : { handoff_pending: owedHandoffs }),
      ...(awaitingTake.length === 0 ? {} : { take_pending: awaitingTake }),
      ...(takesConfirmed.length === 0 ? {} : { take_confirmed: takesConfirmed }),
      ...(ownRowAnswers.size === 0 ? {} : { cannot_tell_own_row: [...ownRowAnswers] }),
      ...(lateWrites.length === 0 ? {} : { late_writes: [...lateWrites] }),
      ...(handoffsRefused.size === 0 ? {} : { handoff_refused: [...handoffsRefused] }),
      ...(rowUuids.size === 0 ? {} : { row_uuids: [...rowUuids] }),
      ...(givenUpOwed.length === 0 ? {} : { given_up: givenUpOwed }),
      ...(cardReplies.size === 0 ? {} : { card_replies: [...cardReplies] }),
      ...(syncFailedKeys.length === 0 ? {} : { sync_failed: syncFailedKeys }),
      ...(rowSyncFailures.size === 0 ? {} : { row_sync_failures: [...rowSyncFailures.values()] }),
      ...(heldRows.length === 0 ? {} : { held_links: heldRows }),
      commands: [...commands].map(([key, receipt]) => [
        key,
        receipt === "interrupted" ? "started" : receipt,
      ]),
      rows: [...rows].slice(-DELIVERED_ROWS_MAX).map(([row, { messageId, exact, attempt }]) => ({
        row,
        message_id: messageId,
        ...(exact ? { exact } : {}),
        ...(attempt === undefined ? {} : { attempt }),
      })),
    }
    return `${JSON.stringify(state)}\n`
  }

  const afterWrites = (persist: () => void | Promise<void>): Promise<void> => {
    const run = settled.then(persist)
    lastWrite = run
    settled = run.catch(() => undefined)
    return run
  }
  const write = (): Promise<void> => afterWrites(() => writeDurableStateFile(file, snapshot()))
  const retire = async (key: string, handoffRefused: boolean): Promise<void> => {
    const previous = receipts.get(key)
    const remembered = handoffRefused && !handoffsRefused.has(key)
    if (previous === undefined && !remembered) return settled
    if (remembered) rememberBounded(handoffsRefused, key, HANDLED_ATTEMPTS_MAX)
    if (previous !== undefined && !handled.has(key) && withdrawals.has(key)) rememberHandled(key)
    receipts.delete(key)
    try {
      await write()
      if (previous === undefined) return
      confirmedTakes.delete(key)
      forgetReservation(key)
    } catch (error) {
      if (remembered) handoffsRefused.delete(key)
      if (previous !== undefined) receipts.set(key, previous)
      throw error
    }
  }
  const saveStopRecords = stopRecordsSave(
    afterWrites,
    () => writeDurableStateFile(file, snapshot()),
    warn,
  )
  const confirm = async (key: string): Promise<void> => {
    const previous = receipts.get(key)
    const command = commands.get(key)
    const owedCardReply = cardReplies.get(key)
    if (withdrawals.has(key) && command === "queued") rememberCommand(key, "answered")
    receipts.set(key, "confirmed")
    cardReplies.delete(key)
    if (previous === undefined) pruneReceipts()
    try {
      await write()
      confirmedTakes.delete(key)
      reopened.delete(key)
    } catch (error) {
      if (previous === undefined) receipts.delete(key)
      else receipts.set(key, previous)
      if (command !== undefined) commands.set(key, command)
      if (owedCardReply !== undefined) cardReplies.set(key, owedCardReply)
      throw error
    }
  }
  const confirmReceipt = (key: string): Promise<void> =>
    receipts.has(key) ? confirm(key) : settled
  const confirmRefusal = async (key: string): Promise<void> => {
    const withdrawal = withdrawals.get(key)
    if (withdrawal?.afterWrite !== true) return confirm(key)
    const { afterWrite: _, ...answered } = withdrawal
    withdrawals.set(key, answered)
    try {
      await (receipts.has(key) ? write() : confirm(key))
    } catch (error) {
      const current = withdrawals.get(key)
      if (current !== undefined) withdrawals.set(key, { ...current, afterWrite: true })
      throw error
    }
  }
  const recordWritten = (key: string): void => {
    const previous = receipts.get(key)
    if (previous === "confirmed") reopened.add(key)
    ownRowAnswers.delete(key)
    receipts.set(key, "written")
    const withdrawal = withdrawals.get(key)
    if (previous === "reserved" && withdrawal !== undefined && withdrawal.afterWrite !== true) {
      withdrawals.set(key, { ...withdrawal, afterWrite: true })
    }
  }

  const rowSyncs = new Map<string, Promise<void>>()
  const unsynced = new Set<string>()
  const syncFailed = new Set(restored.sync_failed ?? [])
  const bridgeUnsynced = new Set<string>()
  let bridgeSyncsRows = false
  const rowSyncFailures = new Map<string, RowSyncFailure>(
    (restored.row_sync_failures ?? []).map((failure) => [failure.file, failure]),
  )
  const failures: RowSyncFailures = {
    of: (file) => rowSyncFailures.get(file),
    record(failure) {
      const before = rowSyncFailures.get(failure.file)
      rowSyncFailures.set(
        failure.file,
        before === undefined
          ? failure
          : {
              file: failure.file,
              size: Math.max(before.size, failure.size),
              directory: before.directory || failure.directory,
            },
      )
      return write()
    },
  }
  const syncRows = (key: string): ReadonlySet<string> => {
    const attempt = parseAttemptKey(key)
    if (attempt === undefined) return new Set()
    const candidates = new Set([inboxUserUUID(attempt.messageId)])
    if (attempt.attempt <= ATTEMPT_MAX) candidates.add(inboxAttemptUUID(attempt))
    const rehanded = rowUuids.get(key)
    if (rehanded !== undefined) candidates.add(rehanded)
    for (const [row, recorded] of rows) {
      if (recorded.messageId === attempt.messageId) candidates.add(row)
    }
    return candidates
  }
  const ownRows = (key: string): ReadonlySet<string> => {
    const attempt = parseAttemptKey(key)
    const own = new Set<string>()
    if (attempt !== undefined && attempt.attempt <= ATTEMPT_MAX) own.add(inboxAttemptUUID(attempt))
    const rehanded = rowUuids.get(key)
    if (rehanded !== undefined) own.add(rehanded)
    return own
  }
  const saveWritten = (key: string): Promise<void> => {
    if (syncRow === undefined || (bridgeSyncsRows && rowSyncFailures.size === 0)) return write()
    let synced = rowSyncs.get(key)
    if (synced === undefined) {
      unsynced.add(key)
      const rows = syncRows(key)
      const check: Promise<"synced" | "failed"> = bridgeSyncsRows
        ? syncRow.held(rows, failures).then((held) => (held ? "failed" : "synced"))
        : syncRow.sync(rows, failures)
      synced = check.then(
        async (outcome) => {
          unsynced.delete(key)
          if (outcome === "synced") return
          syncFailed.add(key)
          if (receipts.get(key) === "written") {
            receipts.set(key, reopened.has(key) ? "confirmed" : "reserved")
          }
          await write().catch(() => undefined)
          throw new NativeRowUnsyncedError(key)
        },
        (error: unknown) => {
          rowSyncs.delete(key)
          throw error
        },
      )
      void synced.catch(() => undefined)
      rememberBoundedEntry(rowSyncs, key, synced, HANDLED_ATTEMPTS_MAX)
    }
    return synced.then(() => write())
  }

  const confirmCommand = async (key: string): Promise<void> => {
    const status = commands.get(key)
    rememberCommand(key, "answered")
    const receipt = withdrawals.has(key) ? undefined : receipts.get(key)
    if (receipt !== undefined) receipts.set(key, "confirmed")
    try {
      await write()
    } catch (error) {
      if (commands.has(key)) commands.set(key, status ?? "queued")
      if (receipt !== undefined) receipts.set(key, receipt)
      throw error
    }
  }
  const writeUnknown = (key: string): boolean =>
    (legacyUnknown.has(key) ||
      legacyConflicts.has(key) ||
      syncFailed.has(key) ||
      bridgeUnsynced.has(key)) &&
    receipts.get(key) === "reserved"
  const rowHeld = (key: string): boolean => syncFailed.has(key) || bridgeUnsynced.has(key)
  const transcriptUnread = (key: string): boolean =>
    nativeUnknown.has(key) && receipts.get(key) === "reserved"
  const writeUntold = (key: string): boolean => transcriptUnread(key) || writeUnknown(key)
  const nativeWritten = (key: string): boolean =>
    !rowHeld(key) &&
    (receipts.get(key) === "written" ||
      (receipts.get(key) === "reserved" && recoverNative.has(key)))
  const mayMarkUnknown = (key: string): boolean =>
    receipts.get(key) === "reserved" && !withdrawals.has(key) && !recoverNative.has(key)
  const handle = (key: string, late?: LateAcceptReason): Promise<void> => {
    rememberHandled(key)
    if (!receipts.has(key)) receipts.set(key, "reserved")
    if (late !== undefined) lateAccepts.set(key, late)
    pruneReceipts()
    return write()
  }
  for (const [key, since] of covered) {
    if (restoredRows.has(key)) leaveUnknown(key, since)
  }
  covered.clear()
  return {
    kind: "receipt",
    receiptFacts: (key) => ({
      unknown: writeUntold(key),
      withdrawn: withdrawals.has(key),
      written: nativeWritten(key),
      confirmed: receipts.get(key) === "confirmed",
    }),
    handled: (key) => handled.has(key),
    handledBeforeReceipts: (key) => beforeReceipts.has(key),
    recordBeforeReceipts(key) {
      const recorded = beforeReceipts.has(key)
      rememberHandled(key)
      beforeReceipts.add(key)
      return write().catch((error: unknown) => {
        if (!recorded) beforeReceipts.delete(key)
        throw error
      })
    },
    handle,
    handleWithoutReservation(key) {
      rememberHandled(key)
      return write()
    },
    handleAwaitingTake(key, late) {
      takePending.add(key)
      return handle(key, late)
    },
    lateAccept: (key) => (standing(key) ? lateAccepts.get(key) : undefined),
    oweHandoff(key) {
      if (!standing(key) || handoffsOwed.has(key)) return settled
      handoffsOwed.add(key)
      return write().catch((error: unknown) => {
        handoffsOwed.delete(key)
        throw error
      })
    },
    handoffOwed: (key) => standing(key) && handoffsOwed.has(key),
    takePending: awaitsTake,
    confirmTake(key) {
      if (!receipts.has(key) || receipts.get(key) === "confirmed") return settled
      confirmedTakes.add(key)
      takePending.delete(key)
      return write()
    },
    confirmCannotTell(key) {
      if (!receipts.has(key)) return settled
      const added = !ownRowAnswers.has(key)
      ownRowAnswers.add(key)
      return confirm(key).catch((error: unknown) => {
        if (added) ownRowAnswers.delete(key)
        throw error
      })
    },
    cannotTellRow: (row) =>
      [...ownRowAnswers].find((key) => !rowHeld(key) && ownRows(key).has(row)),
    supersedable: () => [...ownRowAnswers].filter((key) => !rowHeld(key)),
    rowLanded: (key) =>
      syncRow === undefined ? Promise.resolve(false) : syncRow.holds(() => ownRows(key)),
    canRecover: standing,
    retireReservation: (key) => retire(key, false),
    refuseHandoff: (key) => retire(key, true),
    handoffRefused: (key) => handoffsRefused.has(key),
    hostQueued: (key) => hostQueued.has(key),
    queuedAtHost(key) {
      rememberBounded(hostQueued, key, HANDLED_ATTEMPTS_MAX)
      return write()
    },
    withdrawal: (key) => withdrawals.get(key)?.reason,
    withdrawalRestored: (key) => withdrawals.get(key)?.restored === true,
    withdrawnAttempts: () => [...withdrawals.keys()],
    stopAnswerDue(key) {
      const withdrawal = withdrawals.get(key)
      if (withdrawal === undefined) return undefined
      if (withdrawal.afterWrite !== true) {
        const receipt = receipts.get(key)
        if (receipt === undefined ? handled.has(key) : receipt !== "reserved") return undefined
      }
      return withdrawal.recordedAt === undefined || withdrawal.unnamed === true
        ? { owed: "at-once" }
        : { owed: "after-window", recordedAt: withdrawal.recordedAt }
    },
    now,
    withdraw(key, reason) {
      const previous = withdrawals.get(key)
      const recordedAt = previous === undefined ? now() : previous.recordedAt
      const receipt = receipts.get(key)
      const afterWrite =
        previous === undefined
          ? receipt === "written" || receipt === "confirmed"
          : previous.afterWrite === true
      withdrawals.set(key, {
        reason,
        ...(recordedAt === undefined ? {} : { recordedAt }),
        ...(previous?.unnamed === true ? { unnamed: true as const } : {}),
        ...(previous?.restored === true ? { restored: true as const } : {}),
        ...(afterWrite ? { afterWrite: true as const } : {}),
      })
      pruneWithdrawals()
      return saveStopRecords()
    },
    withdrawalUnnamed(key) {
      const withdrawal = withdrawals.get(key)
      if (withdrawal === undefined || withdrawal.unnamed === true) return
      withdrawals.set(key, { ...withdrawal, unnamed: true })
      if (withdrawal.recordedAt === undefined || unnamedWrite !== undefined) return
      unnamedWrite = afterWrites(() => {
        unnamedWrite = undefined
        return writeDurableStateFile(file, snapshot())
      })
      void unnamedWrite.catch(() => undefined)
    },
    receiptAttempts: () =>
      [...receipts].filter(([, status]) => status !== "confirmed").map(([key]) => key),
    confirmReceipt,
    confirmRefusal,
    receiptConfirmed: (key) => receipts.get(key) === "confirmed",
    nativeWritten,
    nativeUnknown: writeUntold,
    transcriptUnread,
    writeUnknown,
    rowUnsynced: (key) => rowHeld(key) && receipts.get(key) === "reserved",
    async rowDropped(key) {
      if (syncFailed.has(key)) return true
      if (syncRow === undefined || rowSyncFailures.size === 0) return false
      if (!(await syncRow.held(syncRows(key), failures))) return false
      syncFailed.add(key)
      return true
    },
    leaveRowSyncToBridge() {
      bridgeSyncsRows = true
      for (const [key, receipt] of receipts) {
        if ((receipt === "reserved" || receipt === "written") && !confirmedTakes.has(key)) {
          takePending.add(key)
        }
      }
    },
    rowUnsyncedAtBridge(key) {
      const receipt = receipts.get(key)
      if (receipt !== "reserved" && receipt !== "written") return settled
      bridgeUnsynced.add(key)
      receipts.set(key, "reserved")
      return write()
    },
    legacyUnknown: (key) => legacyUnknown.has(key) && receipts.get(key) === "reserved",
    acceptLegacyRow(key) {
      if (!legacyUnknown.has(key)) return false
      const tag = restoredRows.get(key)?.legacy
      if (stopUnknown.has(key) && (tag === undefined || !seenTags.has(tag))) return false
      writeProvedByOwnEvidence(key)
      return true
    },
    legacyAnswer(key) {
      const tag = messageTag(key)
      if (tag !== undefined && restoredByLegacyRow.has(tag)) seenTags.add(tag)
      if (mayMarkUnknown(key)) legacyUnknown.add(key)
    },
    stopLeftUnknown(key) {
      if (!mayMarkUnknown(key)) return Promise.resolve()
      leaveUnknown(key)
      return saveStopRecords()
    },
    leftUnknownByStop: (key) => stopUnknown.has(key) && receipts.get(key) === "reserved",
    stopCovered(unknown, coveredNow) {
      for (const { key, since } of unknown) leaveUnknown(key, since ?? unanswered.get(key))
      for (const { key, since } of coveredNow) {
        rememberBoundedEntry(covered, key, since, HANDLED_ATTEMPTS_MAX)
      }
      return unknown.length === 0 && coveredNow.length === 0 ? settled : saveStopRecords()
    },
    coveredByStop: (key) => covered.has(key),
    uncover(key) {
      covered.delete(key)
    },
    coverUnanswered(key) {
      const since = covered.get(key)
      if (since === undefined) return settled
      covered.delete(key)
      leaveUnknown(key, since)
      return write()
    },
    legacyConflict(key) {
      if (!mayMarkUnknown(key) || legacyConflicts.has(key)) return
      legacyConflicts.set(key, messageTag(key))
    },
    nativeRow(uuid) {
      const own = restoredByRow.get(uuid)
      if (own !== undefined) writeProvedByOwnEvidence(own)
      const tagged = restoredByLegacyRow.get(uuid)
      if (tagged !== undefined) seenTags.add(uuid)
      for (const key of tagged ?? []) {
        if (!withdrawals.has(key) && !recoverNative.has(key)) legacyUnknown.add(key)
      }
      for (const [key, tag] of legacyConflicts) {
        if (tag === uuid) legacyUnknown.add(key)
      }
    },
    readNativeWrites() {
      const read = readNative
      if (read === undefined || (nativeUnknown.size === 0 && !lateRowsUnknown)) return undefined
      readingNative ??= Promise.resolve()
        .then(read)
        .then((rows) => {
          takeRows(rows, nativeUnknown)
          takeLateRows(rows)
          nativeUnknown.clear()
          lateRowsUnknown = false
          readNative = undefined
        })
        .finally(() => {
          readingNative = undefined
        })
      return readingNative
    },
    lateRowRead: (uuid) => lateRowsRead.has(uuid),
    newWrittenEvidence() {
      const keys = [...newlyWritten]
      newlyWritten.clear()
      return keys
    },
    recordNativeWrite(key) {
      if (!standing(key) && !ownRowAnswers.has(key)) return settled
      if (rowHeld(key)) return Promise.reject(new NativeRowUnsyncedError(key))
      recordWritten(key)
      return saveWritten(key)
    },
    settleNativeWrite(key, receipt, recorded) {
      const pending = confirmingNative.get(key)
      if (pending !== undefined) return pending
      if (!standing(key) && !ownRowAnswers.has(key)) return settled
      if (rowHeld(key)) return Promise.reject(new NativeRowUnsyncedError(key))
      if (takePending.has(key)) {
        recordWritten(key)
        return recorded ?? saveWritten(key)
      }
      const confirmation = (async () => {
        recordWritten(key)
        await (recorded ?? saveWritten(key))
        await receipt()
        await confirmReceipt(key)
      })().finally(() => confirmingNative.delete(key))
      confirmingNative.set(key, confirmation)
      return confirmation
    },
    unrecordNativeWrite(key) {
      unsynced.delete(key)
      if (receipts.get(key) === "written") receipts.set(key, "reserved")
    },
    command: (key) => commands.get(key),
    commandReplyPending: (key) => commandReplies.has(key),
    queueCommand(key) {
      rememberCommand(key, "queued")
      return write()
    },
    startCommand(key, mayStart, handoff) {
      return afterWrites(() => {
        if (
          !mayStart() ||
          withdrawals.has(key) ||
          receipts.get(key) === "written" ||
          receipts.get(key) === "confirmed" ||
          commands.get(key) !== "queued"
        )
          return
        rememberCommand(key, "started")
        try {
          writeDurableStateFileSync(file, snapshot())
        } catch (error) {
          commands.set(key, "queued")
          throw error
        }
        handoff()
      })
    },
    async settleCommand(key, reply) {
      const status = commands.get(key)
      if (status === "started" || status === "answered") return true
      commandReplies.add(key)
      try {
        rememberCommand(key, status === "interrupted" ? status : "queued")
        await write()
        const withdrawnCommand = withdrawals.has(key)
        if (!withdrawnCommand && !(await reply())) return false
        await confirmCommand(key)
        return true
      } finally {
        commandReplies.delete(key)
      }
    },
    confirmCommand,
    messageOf: (row) => {
      const recorded = rows.get(row)
      if (recorded !== undefined) return recorded.messageId
      const key =
        rowUuidAttempts.get(row) ?? restoredByRow.get(row) ?? restoredByLegacyRow.get(row)?.[0]
      return key === undefined ? undefined : parseAttemptKey(key)?.messageId
    },
    deliveredRowLink(messageId) {
      let link: RowLink | undefined
      for (const [row, recorded] of rows) {
        if (recorded.messageId !== messageId) continue
        if (recorded.exact || rowNamesMessage(row, messageId)) return "identity"
        link = "words"
      }
      if (link !== undefined) return link
      for (const keys of heldLinks.values()) {
        for (const key of keys) {
          if (standing(key) && parseAttemptKey(key)?.messageId === messageId) return "words"
        }
      }
      return undefined
    },
    linkRow(row, key) {
      const keys = heldLinks.get(row)
      if (keys?.has(key) === true) return settled
      if (keys === undefined) heldLinks.set(row, new Set([key]))
      else keys.add(key)
      return write()
    },
    unlinkRow(row, key) {
      const keys = heldLinks.get(row)
      if (keys?.delete(key) !== true) return settled
      if (keys.size === 0) heldLinks.delete(row)
      return write()
    },
    endRowLinks: (row) => (heldLinks.delete(row) ? write() : settled),
    restoredRowLinks: () =>
      restoredLinks.filter(([key, row]) => standing(key) && heldLinks.get(row)?.has(key) === true),
    rowHeldFor: (key) => standing(key) && [...heldLinks.values()].some((keys) => keys.has(key)),
    bridgeMayHold: (key) =>
      (restoredRows.has(key) || unanswered.has(key)) && receipts.get(key) === "reserved",
    lineUnanswered(key, since) {
      rememberBoundedEntry(unanswered, key, since, HANDLED_ATTEMPTS_MAX)
    },
    handOver(key, since) {
      if (receipts.get(key) !== "reserved") return settled
      const previous = handedWaitStarts.get(key)
      rememberBoundedEntry(handedWaitStarts, key, since, HANDLED_ATTEMPTS_MAX)
      return write().catch((error: unknown) => {
        if (handedWaitStarts.get(key) === since) {
          if (previous === undefined) handedWaitStarts.delete(key)
          else handedWaitStarts.set(key, previous)
        }
        throw error
      })
    },
    handedSince: (key) =>
      receipts.get(key) === "reserved" ? handedWaitStarts.get(key) : undefined,
    unknownSince: (key) =>
      stopUnknown.has(key) && receipts.get(key) === "reserved" ? unknownSince.get(key) : undefined,
    unansweredCommands: () =>
      [...commands].filter(
        ([key, status]) =>
          recoveryKeys.has(key) && (status === "queued" || status === "interrupted"),
      ),
    delivered(row, messageId, link, key) {
      const exact = link === "identity" && !rowNamesMessage(row, messageId)
      const attempt = exact ? key : undefined
      const recorded = rows.get(row)
      const held = heldLinks.delete(row)
      if (
        !held &&
        recorded?.messageId === messageId &&
        (recorded.exact || !exact) &&
        (attempt === undefined || recorded.attempt === attempt)
      ) {
        return lastWrite
      }
      rememberBoundedEntry(
        rows,
        row,
        { messageId, exact, ...(attempt === undefined ? {} : { attempt }) },
        DELIVERED_ROWS_MAX,
      )
      return write()
    },
    identityRowOf(key) {
      const attempt = parseAttemptKey(key)
      if (attempt === undefined) return undefined
      for (const [row, recorded] of rows) {
        if (recorded.messageId !== attempt.messageId) continue
        if (
          recorded.exact
            ? recorded.attempt === key
            : attemptOfInboxRow(attempt.messageId, row)?.attempt === attempt.attempt ||
              rowUuidAttempts.get(row) === key
        ) {
          return row
        }
      }
      return undefined
    },
    unkeyedRowOf(messageId) {
      for (const [row, recorded] of rows) {
        if (recorded.messageId === messageId && recorded.exact && recorded.attempt === undefined) {
          return row
        }
      }
      return undefined
    },
    inboxHolds: () => inboxHolds,
    inboxHeld: () => inboxHeld,
    saveInboxHolds(holds, held) {
      inboxHolds = holds
      inboxHeld = held
      return write()
    },
    lateWrites: () => lateWrites,
    saveLateWrites(watches) {
      lateWrites = watches
      return write()
    },
    oweGivenUpReply(key, drop) {
      givenUp.set(key, drop)
      return write()
    },
    givenUpReply: (key) => (owesGivenUp(key) ? givenUp.get(key) : undefined),
    oweCardReply(key, reply) {
      cardReplies.set(key, reply)
      return write()
    },
    owedCardReplies: () => [...cardReplies.keys()],
    cardReply: (key) => cardReplies.get(key),
    forgoCardReply(key) {
      return cardReplies.delete(key) ? write() : settled
    },
    rowUuid: (key) => rowUuids.get(key),
    rowUuidAttempt: (row) => rowUuidAttempts.get(row),
    saveRowUuid(key, row) {
      const previous = rowUuids.get(key)
      if (previous !== undefined) rowUuidAttempts.delete(previous)
      rowUuids.set(key, row)
      rowUuidAttempts.set(row, key)
      for (const [held, heldRow] of rowUuids) {
        if (rowUuids.size <= DELIVERED_ROWS_MAX) break
        const receipt = receipts.get(held)
        if (receipt === "reserved" || receipt === "written") continue
        rowUuids.delete(held)
        rowUuidAttempts.delete(heldRow)
      }
      return write()
    },
    idle: () => settled,
  }
}

async function activeOrUnreadable(entries: string[]): Promise<boolean> {
  for (let index = 0; index < entries.length; index++) {
    const file = entries[index]
    if (file === undefined) continue
    try {
      const info = await lstat(file)
      const touched = Math.max(info.mtimeMs, info.isFile() ? info.atimeMs : 0)
      if (Date.now() - touched <= STATE_FILE_MAX_AGE_MS) return true
      if (info.isDirectory()) {
        for (const name of await readdir(file)) entries.push(join(file, name))
      }
    } catch (error) {
      if (hasErrnoCode(error, "ENOENT")) continue
      return true
    }
  }
  return false
}

export async function pruneStaleSessionTurns(stateDirectory: string): Promise<void> {
  const directory = join(stateDirectory, TURNS_DIRECTORY)
  const names = await readdir(directory).catch((error: unknown) => {
    if (hasErrnoCode(error, "ENOENT")) return []
    throw error
  })
  const sessions = new Map<string, string[]>()
  for (const name of names) {
    const suffix = SESSION_ENTRY_SUFFIXES.find((ending) => name.endsWith(ending))
    if (suffix === undefined) {
      const file = join(directory, name)
      if (await writtenLongAgo(file)) await rm(file, { recursive: true, force: true })
      continue
    }
    const encoded = name.slice(0, -suffix.length)
    const files = sessions.get(encoded) ?? []
    files.push(join(directory, name))
    sessions.set(encoded, files)
  }
  for (const [encoded, files] of sessions) {
    const sessionId = decodeURIComponent(encoded)
    if (
      await activeOrUnreadable([
        ...files,
        replayStateFile(stateDirectory, sessionId),
        roleStateFile(stateDirectory, sessionId),
        sessionTitleFile(stateDirectory, sessionId),
      ])
    ) {
      continue
    }
    let dispatchEntries: string[]
    try {
      const dispatchState = sessionDirectory(process.env, sessionId)
      dispatchEntries = (
        await readdir(dispatchState).catch((error: unknown) => {
          if (hasErrnoCode(error, "ENOENT")) return []
          throw error
        })
      ).map((name) => join(dispatchState, name))
    } catch {
      continue
    }
    if (await activeOrUnreadable(dispatchEntries)) continue
    for (const file of files) await rm(file, { recursive: true, force: true })
  }
}
