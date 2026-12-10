// What this session did with the direct messages Dispatch sent it, in one file per session id
// under `CLAUDE_PLUGIN_DATA` (INFRA-1026), beside the `replay-*.json` files and the `roles/`
// records.
//
// The Oh My Pi plugin keeps both of these in its host's transcript
// (`@legion/pi-shared/dispatch-user-turn`, `HANDLED_ATTEMPT_ENTRY`); Claude Code gives this server
// no transcript to write, so they live here:
//
//   - the attempts this session has already handled, as a card or as a turn. The accept route may
//     be asked for an attempt once, so the record goes in before Dispatch is asked, and a frame
//     naming a recorded attempt normally becomes a card with no accept call - a replay, or one
//     forged inside the accept's minute. The record has to outlive the process, because a restart
//     must not accept an attempt the process before it already spent.
//   - receipts for Dispatch-confirmed slash commands, without their text. A returned command
//     must not become a card or run again, even if the process stopped before handing it off.
//   - the Dispatch message each delivered row of the conversation is, which is what tags the row
//     on the live view's frames so a person's own message shows once rather than twice
//     (`packages/dispatch/web/src/features/agent-view/conversation.ts`). A row is recorded only
//     once it exists, which is the point of the write order the router keeps.
//   - native-write evidence for reservations whose receipt still needs confirmation. It is
//     separate from the bounded row history, so pruning rows cannot force another host handoff.
//     A restored plain reservation also counts as written where Claude Code's transcript, or a
//     live row after the restore, holds a user row under the Legion bridge's tag for its message
//     (`inboxUserUUID`). That tag names the message, not the attempt: every restored reserved
//     attempt of the message reads as written, also where Claude Code got the message only as a
//     later attempt's card. Such an attempt is then neither withdrawn nor named by a Stop, and
//     once Dispatch authorizes it, recovery posts its write receipt. This evidence stays in
//     memory and is never saved as an attempt's own write.
//   - the attempts whose write a Stop withdrew before Claude Code took it, each with the
//     bridge's reason, or "" for a withdrawal the Stop recorded itself, also while the Send's
//     accept was still open, and when it was recorded, beside them (`withdrawn_recorded_at`). A
//     frame of one redelivered after a restart answers the same withdrawal again rather than
//     writing the Send after its Stop (`./user-turn-router`, `prepare`), and a Stop's own
//     withdrawal is owed its answer until Dispatch holds the attempt's outcome: at once where no
//     answer of the Stop names it, and otherwise once Dispatch can no longer record the Stop's
//     answer, timed from when it was recorded, also across a restart (`stopAnswerDue`). A file an
//     earlier release wrote holds no times: the restore that reads it gives each of its
//     withdrawals the restore's time and saves it before any answer of them is owed
//     (`saveRestoredTimes`), so the next restart keeps that time.
//
// Settled records are bounded (`rememberBounded` and `rememberBoundedEntry` in `./bounded-set`).
// An unresolved reservation stays until positive evidence settles it, even after later Sends:
// dropping it would prevent recovery when its session resumes. A withdrawal stays while its
// attempt's reservation is held, for the same reason: a frame of that attempt can still come back.
import { join } from "node:path"
import { writeAtomically } from "@legion/envoy-client/dispatch-session-directory"
import type { StopAnswerDue } from "@legion/pi-shared/accept-user-turn"
import { parseAttemptKey } from "@legion/pi-shared/dispatch-user-turn"
import { z } from "zod"
import { rememberBounded, rememberBoundedEntry } from "./bounded-set"
import { inboxUserUUID } from "./legion-inbox"
import { pruneStateDirectory, writeAtomicStateFile, writtenLongAgo } from "./session-state"
import { readStateFile } from "./state-file"

const TURNS_DIRECTORY = "turns"

/** The most handled attempts one session's file keeps, oldest dropped first. A person sends far
 *  fewer than this to one session, and an attempt this old can no longer be accepted: Dispatch
 *  accepts only an attempt a person asked for within the last minute. */
export const HANDLED_ATTEMPTS_MAX = 1_000

/** The most delivered rows one session's file keeps. It only has to outlive the live view's own
 *  ring, which holds far fewer messages than this. */
const DELIVERED_ROWS_MAX = 1_000

const DeliveredRowSchema = z.object({ row: z.string(), message_id: z.string() })
const CommandReceiptSchema = z.enum(["queued", "started", "answered"])
type CommandReceipt = z.infer<typeof CommandReceiptSchema> | "interrupted"
const ReceiptLifecycleSchema = z.enum(["reserved", "written", "confirmed"])
type ReceiptLifecycle = z.infer<typeof ReceiptLifecycleSchema>

/** A Stop's withdrawal of an attempt: the reason it gave (`UserTurnState.withdrawal`), when it was
 *  first recorded, on the state's clock, by this process or one before it, or when the restore that
 *  read it from a file an earlier release wrote did, whether no answer of the Stop names it
 *  (`withdrawalUnnamed`), and whether the restore read it back from the file
 *  (`withdrawalRestored`). One no answer of its Stop names is read back with no time. */
interface Withdrawal {
  readonly reason: string
  readonly recordedAt?: number
  readonly unnamed?: true
  readonly restored?: true
}

/**
 * A session's file. The lists are oldest first, and a reader of a file written by another
 * release takes what it knows: an unknown key is left alone, and a missing one is empty.
 * `withdrawn_recorded_at` gives the time of each withdrawal in `withdrawn` whose Stop's answer
 * names it, beside that list rather than in its pairs, which a reader of an earlier release
 * parses as two strings each. This release writes it wherever it writes `withdrawn`, empty or
 * not: a withdrawal it gives no time is one no answer of its Stop names, and a file with
 * `withdrawn` and no `withdrawn_recorded_at` is an earlier release's.
 */
export const UserTurnStateSchema = z.object({
  handled: z.array(z.string()).default([]),
  commands: z.array(z.tuple([z.string(), CommandReceiptSchema])).default([]),
  rows: z.array(DeliveredRowSchema).default([]),
  interrupted: z.array(z.string()).optional(),
  receipt_states: z.array(z.tuple([z.string(), ReceiptLifecycleSchema])).optional(),
  host_queued: z.array(z.string()).optional(),
  withdrawn: z.array(z.tuple([z.string(), z.string()])).optional(),
  withdrawn_recorded_at: z.array(z.tuple([z.string(), z.number()])).optional(),
})

export type UserTurnStateFile = z.infer<typeof UserTurnStateSchema>

/** The `.json` suffix is what keeps a session id of `.` or `..` a file of the directory itself,
 *  since `encodeURIComponent` leaves a dot alone. */
export function userTurnStateFile(stateDirectory: string, sessionId: string): string {
  return join(stateDirectory, TURNS_DIRECTORY, `${encodeURIComponent(sessionId)}.json`)
}

/**
 * What a session's file holds; nothing when there is no file, which is a session that has taken
 * no direct message yet. A file that cannot be read, or holds something else, rejects, and the
 * caller then builds no router for the session id (`restoreTurns`): every message arrives as a
 * card, since a record it could not read may hold an attempt already spent.
 */
export async function readUserTurnState(file: string): Promise<UserTurnStateFile> {
  return await readStateFile(
    file,
    UserTurnStateSchema,
    { handled: [], commands: [], rows: [] },
    "holds no record of this session's turns",
  )
}

export interface UserTurnState {
  handled(key: string): boolean
  /**
   * Records the attempt `key` as handled, and resolves once the file holding it is in place. The
   * router awaits this before it asks Dispatch to accept: an attempt whose record did not reach
   * the disk must not be spent.
   */
  handle(key: string): Promise<void>
  /** Records the attempt `key` as handled, as `handle` does, and holds no reservation of it: an
   *  attempt this session refuses before any accept, which no recovery may accept. */
  handleWithoutReservation(key: string): Promise<void>
  /** The Dispatch-confirmed command this attempt names, if any. */
  command(key: string): CommandReceipt | undefined
  /** An owned settlement already knows the command's outcome and is posting its reply. */
  commandReplyPending(key: string): boolean
  /** Records a confirmed command before the channel releases the next accept. */
  queueCommand(key: string): Promise<void>
  /** Called under the attempt owner. After earlier file writes, rechecks saved outcomes and
   *  `mayStart`, then records the start and hands off without yielding. It waits for no host result. */
  startCommand(key: string, mayStart: () => boolean, handoff: () => void): Promise<void>
  /** Resolves true for a started or answered command, or once Dispatch confirms the refusal of
   *  a queued one and the file records that fact. A command a Stop withdrew never ran: it is
   *  recorded answered with no reply, and its reservation stays for the recovery of the
   *  withdrawal, which posts the Stop's error reply where the Stop's answer is owed
   *  (`stopAnswerDue`). A replay can retry the same first reply. Each caller holds the
   *  attempt's owner (`actOnAttempt`, `@legion/pi-shared/accept-user-turn`), so two settlements
   *  of one attempt never post at once. */
  settleCommand(key: string, reply: () => Promise<boolean>): Promise<boolean>
  /** Records an answered command reply and confirms its reservation before releasing the owner. */
  confirmCommand(key: string): Promise<void>
  canRecover(key: string): boolean
  /** Drops the reservation of the attempt `key` names: its frame keeps the card, Dispatch refused
   *  the attempt for good, or a server without write receipts accepted it. Restores the reservation
   *  in memory if its deletion cannot be persisted. */
  retireReservation(key: string): Promise<void>
  hostQueued(key: string): boolean
  queuedAtHost(key: string): Promise<void>
  /** Modern reservations still needing reconciliation, even after their Envoy frame settled.
   *  A reservation stays until a native write, a stored reply or Dispatch's own answer settles
   *  it: the bound on this file's other lists never drops one. */
  receiptAttempts(): readonly string[]
  /** Records that Dispatch holds the outcome of the reservation `key` names, which leaves nothing
   *  to recover. An attempt that holds no reservation is left as it is. */
  confirmReceipt(key: string): Promise<void>
  /** Records that Dispatch holds the reply refusing the attempt `key` names, which this session
   *  refused before any accept and holds no reservation of: no frame of it acts on it again. */
  confirmRefusal(key: string): Promise<void>
  /** Whether Dispatch holds the outcome of the attempt `key` names (`confirmReceipt`,
   *  `confirmRefusal`). */
  receiptConfirmed(key: string): boolean
  /** Positive native evidence, retained independently of the bounded row history. */
  nativeWritten(key: string): boolean
  /** Whether the restored plain reservation `key` names is still reserved and its native write
   *  unknown: the restore's read of Claude Code's transcript failed, and neither a later read
   *  (`readNativeWrites`) nor a live row of it (`nativeRow`) has settled it. A failed read proves
   *  neither that Claude Code has the Send nor that it does not, so no Stop withdraws such an
   *  attempt and no frame hands it to Claude Code until then. */
  nativeUnknown(key: string): boolean
  /** Takes a user row Claude Code appended with the id `uuid`: a restored reservation whose
   *  message the Legion bridge tags with that id (`inboxUserUUID`) counts as written at once, in
   *  memory, as the restore's read of the transcript counts it (`restoredNativeCandidates`), and
   *  its native write is no longer unknown. A withdrawn attempt is left as it is. */
  nativeRow(uuid: string): void
  /** Reads Claude Code's transcript again where the restore's read failed (`nativeUnknown`):
   *  each restored reservation whose tagged row it holds counts as written, and every other one
   *  is known unwritten from then on. Reads that overlap share one. A failed read rejects and
   *  changes nothing. Undefined where no restored reservation waits on a read. */
  readNativeWrites(): Promise<void> | undefined
  /** Records positive native evidence of the attempt `key` names at once, in memory and then on
   *  disk, without posting its receipt. An attempt that holds no reservation, or whose outcome
   *  Dispatch holds, is left as it is. A write that fails leaves the evidence in memory, and
   *  `settleNativeWrite` writes it again before it posts the receipt. */
  recordNativeWrite(key: string): Promise<void>
  /** Persists a native write before confirming it, sharing an in-flight or successful receipt.
   *  An observer that already started `recordNativeWrite` supplies that same promise as
   *  `recorded`, so confirmation waits for the record without writing the evidence twice. */
  settleNativeWrite(
    key: string,
    receipt: () => Promise<void>,
    recorded?: Promise<void>,
  ): Promise<void>
  unansweredCommands(): readonly (readonly [string, CommandReceipt])[]
  /** The Dispatch message a delivered row is, or undefined for a row of the session's own. */
  messageOf(row: string): string | undefined
  delivered(row: string, messageId: string): Promise<void>
  idle(): Promise<void>
  /** The reason a Stop gave when it withdrew the write of the attempt `key` names: the bridge's
   *  words, or "" where the Stop held the write back before the host was asked. Undefined for an
   *  attempt no Stop withdrew. */
  withdrawal(key: string): string | undefined
  /** Whether the restore read the withdrawal of the attempt `key` names back from the file: a
   *  process before this one recorded it, so whether a stopped answer of that process names it,
   *  and whether that answer reached Dispatch, this process knows only from when its answer is
   *  owed (`stopAnswerDue`) and from Dispatch's outcome of the attempt. A withdrawal made again
   *  here stays one the restore read. False for an attempt no Stop withdrew. */
  withdrawalRestored(key: string): boolean
  /** Every attempt a Stop withdrew that this file still records (`withdrawal`). */
  withdrawnAttempts(): readonly string[]
  /** When the answer of the Stop that withdrew the attempt `key` names is owed
   *  (`UserTurnWithdrawals.stopAnswerDue`, `@legion/pi-shared/accept-user-turn`), while its
   *  reservation is held and not confirmed, or while the session has not handled the attempt at
   *  all: a Stop withdrew its frame before the frame's prepare, so no reservation of it exists
   *  yet and Dispatch holds no answer of it either. One no answer of its Stop names
   *  (`withdrawalUnnamed`), which the file holds with no time, is owed at once; any other is
   *  timed from when it was recorded, on `now`'s clock, by this process or by one before a
   *  restart, so a restart inside the window of a Stop's answer still waits it out. One read from
   *  a file an earlier release wrote is timed from the restore that read it, and is owed nothing
   *  until that time is saved (`saveRestoredTimes`). A bridge withdrawal named by this server's
   *  Stop follows the same answer window. */
  stopAnswerDue(key: string): StopAnswerDue | undefined
  /** The clock this state times its withdrawals by, in milliseconds. */
  now(): number
  /** Records that a Stop withdrew the write of the attempt `key` names, for `withdrawal`, and
   *  resolves once the file holding it is in place. The withdrawals made before that write starts
   *  share it. A write that fails rejects each of them and takes each back, so `withdrawal` no
   *  longer reads it: the Send goes on as if no Stop had withdrawn it. A withdrawal made again,
   *  also one the restore read back, keeps its Stop's word that no answer names it
   *  (`withdrawalUnnamed`) and the time it was first given, or none where it had none, so
   *  re-recording it cannot extend the window of its Stop's answer (`stopAnswerDue`). Only a new
   *  withdrawal is timed from now. */
  withdraw(key: string, reason: string): Promise<void>
  /** Records that no answer of the Stop that withdrew the attempt `key` names it, so Dispatch
   *  never records that answer for it: the withdrawal's answer is owed at once
   *  (`stopAnswerDue`). The file then gives the withdrawal no time, so a restart reads it owed at
   *  once too; that write runs behind the state's other writes, and one that fails leaves the
   *  time, after which a restart reads it owed once its window has passed. An attempt no Stop
   *  withdrew is left as it is. */
  withdrawalUnnamed(key: string): void
  /** Saves the times this restore gave the withdrawals of a file an earlier release wrote, which
   *  saved none: each was given the time of the restore, and is owed nothing (`stopAnswerDue`)
   *  until that time is in the file, so a later restart reads it and starts no new window. The
   *  calls made while one save runs share it. A save that fails rejects and leaves them owed
   *  nothing, and the next call saves them again, with the same time. Undefined where no such
   *  time waits to be saved. */
  saveRestoredTimes(): Promise<void> | undefined
}

/** Restored plain reservations whose native write still needs evidence. Commands have their
 *  own saved outcome, and withdrawals must finish their Stop answer, not a write receipt. */
export function restoredNativeCandidates(
  restored: UserTurnStateFile,
): readonly { readonly key: string; readonly messageId: string }[] {
  const commands = new Set(restored.commands.map(([key]) => key))
  const withdrawn = new Set(restored.withdrawn?.map(([key]) => key))
  const candidates: { key: string; messageId: string }[] = []
  for (const [key, status] of restored.receipt_states ?? []) {
    if (status !== "reserved" || commands.has(key) || withdrawn.has(key)) continue
    const parsed = parseAttemptKey(key)
    if (parsed !== undefined) candidates.push({ key, messageId: parsed.messageId })
  }
  return candidates
}

/** The restore's read of Claude Code's transcript that failed: `read` makes it again, for the
 *  session id the record was restored for (`UserTurnState.readNativeWrites`). */
export interface UnreadNativeRows {
  readonly read: () => Promise<ReadonlySet<string>>
}

/** `nativeRows` is what the restore read of Claude Code's transcript for the restored plain
 *  reservations (`restoredNativeCandidates`): the user row ids it holds, or the read that failed
 *  (`UnreadNativeRows`), or undefined for a host whose transcript gives no such evidence. */
export function userTurnState(
  file: string,
  restored: UserTurnStateFile,
  now: () => number = () => Date.now(),
  nativeRows?: ReadonlySet<string> | UnreadNativeRows,
): UserTurnState {
  const handled = new Set(restored.handled)
  const commands = new Map<string, CommandReceipt>(
    restored.commands.map(([key, receipt]) => [
      key,
      receipt === "started" || restored.interrupted?.includes(key) ? "interrupted" : receipt,
    ]),
  )
  const recoveryKeys = new Set(restored.commands.map(([key]) => key))
  const receipts = new Map<string, ReceiptLifecycle>(restored.receipt_states ?? [])
  // A restored row identifies only the message, not its attempt. Keep this evidence in memory
  // until Dispatch authorizes that attempt through recovery; do not save it as an exact write.
  const recoverNative = new Set<string>()
  /** The restored plain reservations by their message's bridge tag (`inboxUserUUID`): the row id
   *  that counts each as written, read from the transcript or appended live (`nativeRow`). */
  const restoredByRow = new Map<string, string[]>()
  for (const { key, messageId } of restoredNativeCandidates(restored)) {
    const row = inboxUserUUID(messageId)
    const keys = restoredByRow.get(row)
    if (keys === undefined) restoredByRow.set(row, [key])
    else keys.push(key)
  }
  /** The restored plain reservations whose native write is unknown, each with its tag, while the
   *  restore's failed read (`readNative`) waits to be made again (`readNativeWrites`). */
  const nativeUnknown = new Map<string, string>()
  let readNative: (() => Promise<ReadonlySet<string>>) | undefined
  let readingNative: Promise<void> | undefined
  if (nativeRows !== undefined && "read" in nativeRows) {
    readNative = nativeRows.read
    for (const [row, keys] of restoredByRow) for (const key of keys) nativeUnknown.set(key, row)
  } else if (nativeRows !== undefined) {
    for (const [row, keys] of restoredByRow) {
      if (nativeRows.has(row)) for (const key of keys) recoverNative.add(key)
    }
  }
  const hostQueued = new Set(restored.host_queued ?? [])
  /** Each withdrawal by its attempt key: the reason the Stop gave, and when it was recorded, for
   *  one whose Stop's answer may name it (`stopAnswerDue`). The file holds `[key, reason]` in
   *  `withdrawn` and `[key, time]` in `withdrawn_recorded_at`, which a file of this release holds
   *  wherever it holds a withdrawal: a withdrawal it gives no time is one no answer of its Stop
   *  names. A file with no `withdrawn_recorded_at` at all is an earlier release's, which saved no
   *  time: each of its withdrawals is given the time of this restore, held owed nothing until
   *  that time is saved (`unsavedTimes`, `saveRestoredTimes`), so a later restart keeps it rather
   *  than starting a new window. Each is one the restore read (`withdrawalRestored`). */
  const restoredAt = now()
  const earlierRelease = restored.withdrawn_recorded_at === undefined
  const recordedTimes = new Map(restored.withdrawn_recorded_at ?? [])
  const unsavedTimes = new Set<string>()
  const withdrawals = new Map<string, Withdrawal>(
    (restored.withdrawn ?? []).map(([key, reason]) => {
      if (earlierRelease) {
        unsavedTimes.add(key)
        return [key, { reason, recordedAt: restoredAt, restored: true }]
      }
      const recordedAt = recordedTimes.get(key)
      return [
        key,
        recordedAt === undefined
          ? { reason, restored: true }
          : { reason, recordedAt, restored: true },
      ]
    }),
  )
  /** The write that saves the times this restore gave (`saveRestoredTimes`), while it runs. */
  let savingTimes: Promise<void> | undefined
  const confirmingNative = new Map<string, Promise<void>>()
  const commandReplies = new Set<string>()
  const rows = new Map(restored.rows.map(({ row, message_id }) => [row, message_id]))
  let lastWrite: Promise<void> = Promise.resolve()
  let settled = lastWrite
  /** The write the withdrawals made since the last one started wait for (`withdraw`). */
  let withdrawalWrite: Promise<void> | undefined
  /** Each withdrawal that write carries, with the withdrawal it replaced: what a failed write puts
   *  back, reason and time together. */
  const unwrittenWithdrawals = new Map<string, Withdrawal | undefined>()

  /** Bounds apply only to settled history, never to work a restart still has to finish. */
  const pruneSettled = <Status>(records: Map<string, Status>, settled: Status): void => {
    for (const [key, status] of records) {
      if (records.size <= HANDLED_ATTEMPTS_MAX) break
      if (status === settled) records.delete(key)
    }
  }
  const rememberCommand = (key: string, status: CommandReceipt): void => {
    commands.set(key, status)
    pruneSettled(commands, "answered")
  }
  /** The oldest withdrawals past the bound go, each only once its attempt holds no reservation
   *  a restart still has to settle: a frame of a reserved attempt can still come back. */
  const pruneWithdrawals = (): void => {
    for (const key of withdrawals.keys()) {
      if (withdrawals.size <= HANDLED_ATTEMPTS_MAX) break
      const reservation = receipts.get(key)
      if (reservation === undefined || reservation === "confirmed") withdrawals.delete(key)
    }
  }

  const snapshot = (): string => {
    // Wherever the file holds a withdrawal it holds the times too, an empty list included, so a
    // withdrawal given no time is one no answer of its Stop names, owed at once after a restart as
    // in this process, and a file with no times at all is an earlier release's.
    const recordedAt = [...withdrawals].flatMap(([key, withdrawal]): [string, number][] =>
      withdrawal.recordedAt === undefined || withdrawal.unnamed === true
        ? []
        : [[key, withdrawal.recordedAt]],
    )
    const state: UserTurnStateFile = {
      handled: [...handled].slice(-HANDLED_ATTEMPTS_MAX),
      ...(receipts.size === 0 ? {} : { receipt_states: [...receipts] }),
      ...(hostQueued.size === 0 ? {} : { host_queued: [...hostQueued] }),
      ...(withdrawals.size === 0
        ? {}
        : {
            withdrawn: [...withdrawals].map(([key, { reason }]): [string, string] => [key, reason]),
            withdrawn_recorded_at: recordedAt,
          }),
      // Deployed plugins parse only queued|started|answered. Preserve their enum; the optional
      // interrupted list distinguishes an unknown result without making the whole file unreadable.
      commands: [...commands].map(([key, receipt]) => [
        key,
        receipt === "interrupted" ? "queued" : receipt,
      ]),
      ...([...commands.values()].includes("interrupted")
        ? {
            interrupted: [...commands]
              .filter(([, receipt]) => receipt === "interrupted")
              .map(([key]) => key),
          }
        : {}),
      rows: [...rows].slice(-DELIVERED_ROWS_MAX).map(([row, message_id]) => ({ row, message_id })),
    }
    return `${JSON.stringify(state)}\n`
  }

  const afterWrites = (persist: () => void | Promise<void>): Promise<void> => {
    const run = settled.then(persist)
    lastWrite = run
    settled = run.catch(() => undefined)
    return run
  }
  const write = (): Promise<void> => afterWrites(() => writeAtomicStateFile(file, snapshot()))
  const confirm = async (key: string): Promise<void> => {
    const previous = receipts.get(key)
    const command = commands.get(key)
    // Confirmation settles the withdrawal, including the queued command that never ran.
    if (withdrawals.has(key) && command === "queued") rememberCommand(key, "answered")
    receipts.set(key, "confirmed")
    if (previous === undefined) pruneSettled(receipts, "confirmed")
    try {
      await write()
    } catch (error) {
      if (previous === undefined) receipts.delete(key)
      else receipts.set(key, previous)
      if (command !== undefined) commands.set(key, command)
      throw error
    }
  }
  // Confirms the reservation of `key`. An attempt that holds none, such as one retired while its
  // native write was being posted, stays as it is.
  const confirmReceipt = (key: string): Promise<void> =>
    receipts.has(key) ? confirm(key) : settled

  const confirmCommand = async (key: string): Promise<void> => {
    const status = commands.get(key)
    rememberCommand(key, "answered")
    // A withdrawn command leaves its reservation to withdrawal recovery, not a command reply.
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
  return {
    handled: (key) => handled.has(key),
    handle(key) {
      rememberBounded(handled, key, HANDLED_ATTEMPTS_MAX)
      if (!receipts.has(key)) receipts.set(key, "reserved")
      pruneSettled(receipts, "confirmed")
      return write()
    },
    handleWithoutReservation(key) {
      rememberBounded(handled, key, HANDLED_ATTEMPTS_MAX)
      return write()
    },
    canRecover: (key) => receipts.has(key) && receipts.get(key) !== "confirmed",
    async retireReservation(key) {
      const previous = receipts.get(key)
      if (previous === undefined) return settled
      receipts.delete(key)
      try {
        await write()
      } catch (error) {
        receipts.set(key, previous)
        throw error
      }
    },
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
      if (withdrawal === undefined || unsavedTimes.has(key)) return undefined
      const receipt = receipts.get(key)
      if (receipt === undefined ? handled.has(key) : receipt !== "reserved") return undefined
      return withdrawal.recordedAt === undefined || withdrawal.unnamed === true
        ? { owed: "at-once" }
        : { owed: "after-window", recordedAt: withdrawal.recordedAt }
    },
    saveRestoredTimes() {
      if (unsavedTimes.size === 0) return undefined
      savingTimes ??= write().then(
        () => {
          savingTimes = undefined
          unsavedTimes.clear()
        },
        (error: unknown) => {
          savingTimes = undefined
          throw error
        },
      )
      return savingTimes
    },
    now,
    withdraw(key, reason) {
      const previous = withdrawals.get(key)
      if (!unwrittenWithdrawals.has(key)) unwrittenWithdrawals.set(key, previous)
      // A withdrawal made again keeps the time it was first given, or none, so re-recording it
      // never extends the window of the Stop answer that may name it.
      const recordedAt = previous === undefined ? now() : previous.recordedAt
      withdrawals.set(key, {
        reason,
        ...(recordedAt === undefined ? {} : { recordedAt }),
        ...(previous?.unnamed === true ? { unnamed: true as const } : {}),
        ...(previous?.restored === true ? { restored: true as const } : {}),
      })
      pruneWithdrawals()
      withdrawalWrite ??= afterWrites(async () => {
        withdrawalWrite = undefined
        const carried = new Map(unwrittenWithdrawals)
        unwrittenWithdrawals.clear()
        try {
          await writeAtomicStateFile(file, snapshot())
        } catch (error) {
          for (const [key, previous] of carried) {
            // A withdrawal made again since this write started rides the next one, whose failure
            // puts back what came before both.
            if (unwrittenWithdrawals.has(key)) unwrittenWithdrawals.set(key, previous)
            else if (previous === undefined) withdrawals.delete(key)
            else withdrawals.set(key, previous)
          }
          throw error
        }
      })
      return withdrawalWrite
    },
    withdrawalUnnamed(key) {
      const withdrawal = withdrawals.get(key)
      if (withdrawal === undefined || withdrawal.unnamed === true) return
      withdrawals.set(key, { ...withdrawal, unnamed: true })
      // The file then gives the withdrawal no time. A write that fails leaves the time, and a
      // restart then reads the answer owed once its window has passed rather than at once.
      if (withdrawal.recordedAt !== undefined) void write().catch(() => undefined)
    },
    receiptAttempts: () =>
      [...receipts].filter(([, status]) => status !== "confirmed").map(([key]) => key),
    confirmReceipt,
    confirmRefusal: confirm,
    receiptConfirmed: (key) => receipts.get(key) === "confirmed",
    nativeWritten: (key) =>
      receipts.get(key) === "written" ||
      (receipts.get(key) === "reserved" && recoverNative.has(key)),
    nativeUnknown: (key) => nativeUnknown.has(key) && receipts.get(key) === "reserved",
    nativeRow(uuid) {
      for (const key of restoredByRow.get(uuid) ?? []) {
        if (withdrawals.has(key)) continue
        recoverNative.add(key)
        nativeUnknown.delete(key)
      }
    },
    readNativeWrites() {
      const read = readNative
      if (read === undefined || nativeUnknown.size === 0) return undefined
      readingNative ??= Promise.resolve()
        .then(read)
        .then((rows) => {
          for (const [key, row] of nativeUnknown) if (rows.has(row)) recoverNative.add(key)
          nativeUnknown.clear()
          readNative = undefined
        })
        .finally(() => {
          readingNative = undefined
        })
      return readingNative
    },
    recordNativeWrite(key) {
      if (!receipts.has(key) || receipts.get(key) === "confirmed") return settled
      receipts.set(key, "written")
      return write()
    },
    settleNativeWrite(key, receipt, recorded) {
      const pending = confirmingNative.get(key)
      if (pending !== undefined) return pending
      if (!receipts.has(key) || receipts.get(key) === "confirmed") return settled
      const confirmation = (async () => {
        receipts.set(key, "written")
        // Write again after a failed persistence attempt, even when the evidence is in memory.
        await (recorded ?? write())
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
          withdrawals.has(key) ||
          receipts.get(key) === "written" ||
          receipts.get(key) === "confirmed" ||
          commands.get(key) !== "queued"
        )
          return
        rememberCommand(key, "started")
        try {
          // Do not yield between recording the start and handing the command to the host.
          writeAtomically(file, snapshot())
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
        // The previous queue write may have failed after recording the receipt in memory.
        await write()
        // A command a Stop withdrew never ran, and gets no reply here: Dispatch is told of it by
        // the Stop's answer, which the recovery of its withdrawal finishes where it is owed
        // (`stopAnswerDue`), so its reservation stays for that recovery.
        const withdrawnCommand = withdrawals.has(key)
        if (!withdrawnCommand && !(await reply())) return false
        await confirmCommand(key)
        return true
      } finally {
        commandReplies.delete(key)
      }
    },
    confirmCommand,
    messageOf: (row) => rows.get(row),
    unansweredCommands: () =>
      [...commands].filter(
        ([key, status]) =>
          recoveryKeys.has(key) && (status === "queued" || status === "interrupted"),
      ),
    delivered(row, messageId) {
      // The router records the same pair twice by design - the append event the session reported
      // and the call that delivered it, whichever wins - and the second call has nothing to add.
      // Both callers see the actual write result, including a failure to persist the row.
      if (rows.get(row) === messageId) return lastWrite
      rememberBoundedEntry(rows, row, messageId, DELIVERED_ROWS_MAX)
      return write()
    },
    idle: () => settled,
  }
}

/** Drop `turns/` records nothing has touched in `STATE_FILE_MAX_AGE_MS`, as the titles are
 *  dropped: a session's id dies with it, so nothing else ever removes one. */
export async function pruneStaleSessionTurns(stateDirectory: string): Promise<void> {
  await pruneStateDirectory(join(stateDirectory, TURNS_DIRECTORY), writtenLongAgo)
}
