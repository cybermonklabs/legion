import { expect, test } from "bun:test"
import { mkdir, rename, rm } from "node:fs/promises"
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories"
import { until } from "@legion/test-fixtures/wait"
import {
  type AttemptRecord,
  type CannotTellCause,
  type CardInput,
  type CommandInput,
  type DecideInput,
  type Decision,
  decide,
  type Live,
  NO_COMMAND,
  NOT_LIVE,
} from "./attempt-record"
import type { NativeRowSync } from "./claude-transcript"
import type { InboxTakenReport } from "./inbox-taken-report"
import type { InboxDrop } from "./legion-inbox"
import {
  type RecordTurnState,
  readUserTurnState,
  userTurnState,
  userTurnStateFile,
} from "./user-turn-state"

const ROW = "row-own"
/** The report a released bridge's taken answer carries, which the plugin builds itself. */
const ROW_UNSAVED: InboxTakenReport = { reason: "row_unsaved" }
const HOLDS: Live = { ...NOT_LIVE, holds: true }
const SYNCING: Live = { ...NOT_LIVE, syncing: true }
const READ_PENDING: Live = { ...NOT_LIVE, restoreReadPending: true }
const QUEUED: CommandInput = { state: "queued", replyPending: false }
const STARTED: CommandInput = { state: "started", replyPending: false }

/** The decision `decide` gives one attempt: every caller's column, as the table spells it. */
const cell = (
  frame: Decision["frame"],
  pass: Decision["pass"],
  more: {
    readonly canWithdraw?: boolean
    readonly answerGivenUp?: boolean
    readonly cannotTell?: CannotTellCause
    readonly drop?: InboxDrop
    readonly taken?: InboxTakenReport
  } = {},
): Decision => ({ canWithdraw: false, answerGivenUp: false, ...more, frame, pass }) as Decision

/** The cannot-tell answer for `cause`. */
const untold = (
  cause: CannotTellCause,
  more: { readonly canWithdraw?: boolean; readonly answerGivenUp?: boolean } = {},
): Decision => cell("cannot-tell", "cannot-tell", { cannotTell: cause, ...more })

/** The answer of a cause whose frame waits for a pass that posts the cannot-tell reply. */
const waits = (cause: CannotTellCause): Decision =>
  cell("wait", "cannot-tell", { cannotTell: cause })

const input = (
  record: AttemptRecord | undefined,
  more: Partial<Omit<DecideInput, "record">> = {},
): DecideInput => ({
  ...(record === undefined ? {} : { record }),
  live: NOT_LIVE,
  command: NO_COMMAND,
  card: "none" satisfies CardInput,
  replyWaits: () => false,
  ...more,
})

const stopUnknown: AttemptRecord = { state: "cannot-tell", posted: false, cause: "unknown" }

// One row per cell of `decide`'s table: each caller's column for one record, the evidence beside
// it, live input, command and card.
const CELLS: readonly (readonly [string, DecideInput, Decision])[] = [
  [
    "a restored reservation this release saved with no write while the restore's transcript read is pending: a Stop may withdraw it",
    input({ state: "reserved" }, { live: READ_PENDING }),
    cell("wait", "nothing", { canWithdraw: true }),
  ],
  [
    "a restored reservation whose every write was refused having written nothing while the restore's transcript read is pending: a Stop may withdraw it",
    input({ state: "reserved", wrote: "refused" }, { live: READ_PENDING }),
    cell("wait", "nothing", { canWithdraw: true }),
  ],
  [
    "a restored reservation an earlier release saved while the restore's transcript read is pending",
    input({ state: "reserved", earlierRelease: true }, { live: READ_PENDING }),
    cell("wait", "nothing"),
  ],
  [
    "a restored reservation an earlier write of which may have written unseen while the restore's transcript read is pending",
    input({ state: "reserved", wrote: "unknown" }, { live: READ_PENDING }),
    cell("wait", "nothing"),
  ],
  [
    "a restored reservation an earlier write of which the mod failed after it may have written while the restore's transcript read is pending",
    input({ state: "reserved", wrote: "failed" }, { live: READ_PENDING }),
    cell("wait", "nothing"),
  ],
  [
    "a restored Send handed over with a held row's link while the restore's transcript read is pending",
    input({ state: "handed", links: [ROW] }, { live: READ_PENDING }),
    cell("wait", "nothing"),
  ],
  [
    "a restored Send the mod took as a prompt while the restore's transcript read is pending",
    input({ state: "prompt-taken" }, { live: READ_PENDING }),
    cell("wait", "nothing"),
  ],
  [
    "a restored row of the Send's words while the restore's transcript read is pending",
    input({ state: "row-by-words", row: ROW, named: "words" }, { live: READ_PENDING }),
    cell("wait", "nothing"),
  ],
  [
    "a restored row by identity while the restore's transcript read is pending",
    input({ state: "row-by-identity", row: ROW, named: "attempt" }, { live: READ_PENDING }),
    cell("wait", "nothing"),
  ],
  [
    "a restored Send handed over while the restore's transcript read is pending",
    input({ state: "handed" }, { live: READ_PENDING }),
    cell("wait", "nothing"),
  ],
  [
    "a reservation no frame has handed over",
    input({ state: "reserved" }),
    cell("hand-over", "nothing", { canWithdraw: true, answerGivenUp: true }),
  ],
  [
    "a Send handed over whose write this process awaits",
    input({ state: "handed" }, { live: HOLDS }),
    cell("taken", "nothing"),
  ],
  [
    "a Send handed over, after a restart that found no row of it, which only its host's own answer withdraws",
    input({ state: "handed" }),
    cell("hand-over", "nothing", { canWithdraw: false, answerGivenUp: true }),
  ],
  [
    "a Send whose record this process saves handed, before it hands the Send over",
    input({ state: "handed" }, { live: { ...NOT_LIVE, handing: true } }),
    cell("hand-over", "nothing", { canWithdraw: true, answerGivenUp: true }),
  ],
  [
    "a Send handed over, after a restart that found no row of it, in a pane whose bridge takes no receipts",
    input({ state: "handed" }, { unguardedPane: true }),
    untold("unguarded"),
  ],
  [
    "an unguarded pane's cannot-tell answer stays final when a row of the Send's words is found after it",
    input(
      { state: "cannot-tell", cause: "unguarded", posted: true, row: ROW, named: "words" },
      { unguardedPane: true },
    ),
    cell("taken", "nothing"),
  ],
  [
    "a Send handed over with a held row's link, whose write this process awaits",
    input({ state: "handed", links: [ROW] }, { live: HOLDS }),
    cell("taken", "nothing"),
  ],
  [
    "a Send handed over with a held row's link, after a restart",
    input({ state: "handed", links: [ROW] }),
    untold("link"),
  ],
  [
    "a Send the mod took as a prompt, whose row this process awaits",
    input({ state: "prompt-taken" }, { live: HOLDS }),
    cell("taken", "nothing"),
  ],
  [
    "a Send the mod took as a prompt, after a restart",
    input({ state: "prompt-taken" }),
    untold("prompt"),
  ],
  [
    "a Send a released bridge answered taken, its taken status owed, after a restart",
    input({ state: "prompt-taken", taken: { report: ROW_UNSAVED, posted: false } }),
    cell("taken", "taken-status", { taken: ROW_UNSAVED }),
  ],
  [
    "a Send a released bridge answered taken, its taken status owed, whose row this process awaits",
    input(
      { state: "prompt-taken", taken: { report: ROW_UNSAVED, posted: false } },
      { live: HOLDS },
    ),
    cell("taken", "taken-status", { taken: ROW_UNSAVED }),
  ],
  [
    "a Send a released bridge answered taken, its taken status posted, after a restart",
    input({ state: "prompt-taken", taken: { report: ROW_UNSAVED, posted: true } }),
    cell("taken", "nothing"),
  ],
  [
    "a row of the words of a Send a released bridge answered taken, after a restart",
    input({
      state: "row-by-words",
      row: ROW,
      named: "words",
      taken: { report: ROW_UNSAVED, posted: true },
    }),
    cell("take", "take"),
  ],
  [
    "a posted cannot-tell answer of a Send a released bridge then answered taken, its status owed",
    input({
      state: "cannot-tell",
      cause: "unguarded",
      posted: true,
      taken: { report: ROW_UNSAVED, posted: false },
    }),
    cell("taken", "taken-status", { taken: ROW_UNSAVED }),
  ],
  [
    "a posted cannot-tell answer of a Send a released bridge then answered taken, its status posted",
    input({
      state: "cannot-tell",
      cause: "unguarded",
      posted: true,
      taken: { report: ROW_UNSAVED, posted: true },
    }),
    cell("taken", "nothing"),
  ],
  [
    "a row of the Send's words whose sync runs",
    input({ state: "row-by-words", row: ROW, named: "words" }, { live: SYNCING }),
    cell("take", "take"),
  ],
  [
    "a row of the Send's words, after a restart",
    input({ state: "row-by-words", row: ROW, named: "words" }),
    untold("words"),
  ],
  [
    "a row of the Send's words, after a restart, in a pane whose bridge takes no receipts",
    input({ state: "row-by-words", row: ROW, named: "words" }, { unguardedPane: true }),
    untold("words"),
  ],
  [
    "the attempt's own row",
    input({ state: "row-by-identity", row: ROW, named: "attempt" }),
    cell("take", "take"),
  ],
  [
    "a write a sync found durable, its receipt still to post",
    input({ state: "written", row: ROW, named: "attempt" }),
    cell("take", "take"),
  ],
  [
    "a write whose receipt posted",
    input({ state: "confirmed", row: ROW, named: "attempt" }),
    cell("taken", "nothing"),
  ],
  [
    "a cannot-tell reply owed for a held row's link",
    input({ state: "cannot-tell", posted: false, cause: "link" }),
    untold("link"),
  ],
  [
    "a cannot-tell reply owed for a sync that failed",
    input({ state: "cannot-tell", posted: false, cause: "unsynced" }),
    waits("unsynced"),
  ],
  [
    "a cannot-tell reply owed for a guarded bridge's hold of the line",
    input({ state: "reserved" }, { conflict: true }),
    waits("conflict"),
  ],
  ["a cannot-tell reply owed for a Stop's unknown mark", input(stopUnknown), waits("unknown")],
  [
    "a cannot-tell reply posted",
    input({ state: "cannot-tell", posted: true, cause: "link" }),
    cell("taken", "nothing"),
  ],
  [
    "a Stop's withdrawal whose reply is owed",
    input({ state: "withdrawn", posted: false }),
    cell("refuse", "nothing", { canWithdraw: true }),
  ],
  [
    "a Stop's withdrawal whose reply is owed, while this process holds the Send",
    input({ state: "withdrawn", posted: false }, { live: HOLDS }),
    cell("refuse", "nothing"),
  ],
  [
    "a Stop's withdrawal whose reply posted",
    input({ state: "withdrawn", posted: true }),
    cell("refuse", "nothing"),
  ],
  [
    "a Stop's withdrawal of an attempt with no reservation, its reply owed",
    input(undefined, { withdrawal: { posted: false } }),
    cell("refuse", "nothing", { canWithdraw: true }),
  ],
  [
    "a refusal whose reply is owed",
    input({ state: "refused", posted: false }),
    cell("refuse", "refusal-reply"),
  ],
  [
    "a refusal whose reply posted",
    input({ state: "refused", posted: true }),
    cell("refuse", "nothing"),
  ],
  [
    "a give-up whose reply is owed",
    input({ state: "given-up", posted: false, drop: "hook" }),
    cell("refuse", "give-up-reply", { drop: "hook" }),
  ],
  [
    "a give-up whose reply posted",
    input({ state: "given-up", posted: true, drop: "hook" }),
    cell("refuse", "nothing"),
  ],
  [
    "a queued command",
    input({ state: "reserved" }, { command: QUEUED }),
    cell("command", "nothing", { canWithdraw: true, answerGivenUp: true }),
  ],
  [
    "a queued command this process holds",
    input({ state: "reserved" }, { command: QUEUED, live: HOLDS }),
    cell("command", "nothing"),
  ],
  [
    "a queued command whose reply is pending",
    input({ state: "reserved" }, { command: { state: "queued", replyPending: true } }),
    cell("command", "nothing", { answerGivenUp: true }),
  ],
  [
    "a queued command a Stop withdrew, its reply owed",
    input({ state: "withdrawn", posted: false }, { command: QUEUED }),
    cell("command", "nothing", { canWithdraw: true }),
  ],
  [
    "a started command",
    input({ state: "reserved" }, { command: STARTED }),
    cell("command", "nothing", { answerGivenUp: true }),
  ],
  [
    "a kept card with no row",
    input(undefined, { card: "kept" }),
    cell("card", "nothing", { canWithdraw: true, answerGivenUp: true }),
  ],
  [
    "a kept card this process holds",
    input(undefined, { card: "kept", live: HOLDS }),
    cell("card", "nothing", { answerGivenUp: true }),
  ],
  [
    "a kept card whose own row the mod stamped as its message",
    input(undefined, { card: "kept", cardRow: true }),
    cell("card", "nothing", { answerGivenUp: true }),
  ],
  [
    "a card whose reply is owed",
    input(undefined, { card: "answer-owed" }),
    cell("card", "nothing"),
  ],
  [
    "a command attempt that also holds its own row takes the command's answer",
    input({ state: "row-by-identity", row: ROW, named: "attempt" }, { command: QUEUED }),
    cell("command", "nothing"),
  ],
  [
    "an attempt with no record",
    input(undefined),
    cell("hand-over", "nothing", { canWithdraw: true }),
  ],
  [
    "a reservation whose Send this process holds",
    input({ state: "reserved" }, { live: HOLDS }),
    cell("taken", "nothing"),
  ],
  [
    "a row of the Send's words this process holds",
    input({ state: "row-by-words", row: ROW, named: "words" }, { live: HOLDS }),
    cell("take", "take"),
  ],
  [
    "a kept card while the restore's transcript read is pending",
    input(undefined, { card: "kept", live: READ_PENDING }),
    cell("card", "nothing", { answerGivenUp: true }),
  ],
  [
    "an owed give-up while the restore's transcript read is pending",
    input({ state: "given-up", posted: false, drop: "hook" }, { live: READ_PENDING }),
    cell("wait", "nothing"),
  ],
  [
    "a Stop's owed unknown mark while the restore's transcript read is pending",
    input(stopUnknown, { live: READ_PENDING }),
    cell("wait", "nothing"),
  ],
  [
    "a file's reservation owed the cannot-tell reply on no row while the restore's transcript read is pending",
    input({ state: "cannot-tell", posted: false, cause: "missing" }, { live: READ_PENDING }),
    cell("wait", "nothing"),
  ],
  [
    "an owed refusal while the restore's transcript read is pending: no row can change it",
    input({ state: "refused", posted: false }, { live: READ_PENDING }),
    cell("refuse", "refusal-reply"),
  ],
  [
    "a cannot-tell reply owed for a held row's link while the restore's transcript read is pending: no row can change it",
    input({ state: "cannot-tell", posted: false, cause: "link" }, { live: READ_PENDING }),
    untold("link"),
  ],
]

test.each(CELLS)("decide: %s", (_name, given, expected) => {
  expect(decide(given)).toEqual(expected)
})

const OFFER_EVENT = "evt-offer-1"
const RESTORED_HAND_OVER = cell("hand-over", "nothing", { answerGivenUp: true })
const PAST_BOUND = { replyWaits: () => false }
const BEFORE_BOUND = { replyWaits: () => true }

// One row per case of a Send handed over to the mod before a restart that no process holds. The
// mod writes one Envoy event id once, from its own write-once record of it, so a frame before the
// Send's bound hands such a Send over again only where that record covers the second write: the
// frame carries the event id the handed save kept, no answer of the mod to that write came (`wrote`
// `unknown`), and no answer said the mod's record did not save. Every other frame hands nothing
// over, and the Send gets its cannot-tell reply at its bound. A recovery pass asks with no frame,
// and only the record decides it.
const WRITE_ONCE: readonly (readonly [string, DecideInput, Decision])[] = [
  [
    "a frame of the event id the handed save kept, where no answer of the mod came, before the Send's bound",
    input(
      { state: "handed", wrote: "unknown", eventId: OFFER_EVENT },
      { ...BEFORE_BOUND, modHost: true, frame: { eventId: OFFER_EVENT } },
    ),
    RESTORED_HAND_OVER,
  ],
  [
    "a frame with no event id",
    input(
      { state: "handed", wrote: "unknown", eventId: OFFER_EVENT },
      { modHost: true, frame: {} },
    ),
    untold("unguarded"),
  ],
  [
    "a frame of another event id",
    input(
      { state: "handed", wrote: "unknown", eventId: OFFER_EVENT },
      { modHost: true, frame: { eventId: "evt-offer-2" } },
    ),
    untold("unguarded"),
  ],
  [
    "a frame of a record an earlier release saved with no event id",
    input(
      { state: "handed", wrote: "unknown", earlierRelease: true },
      { modHost: true, frame: { eventId: OFFER_EVENT } },
    ),
    untold("unguarded"),
  ],
  [
    "a frame of the kept event id, where the mod answered the write with a failure after which it may have written",
    input(
      { state: "handed", wrote: "failed", eventId: OFFER_EVENT },
      { modHost: true, frame: { eventId: OFFER_EVENT } },
    ),
    untold("unguarded"),
  ],
  [
    "a frame of the kept event id, where the mod's answer said its record of the event did not save, or named nothing of it",
    input(
      { state: "handed", wrote: "unknown", eventId: OFFER_EVENT, modRecord: "unsaved" },
      { modHost: true, frame: { eventId: OFFER_EVENT } },
    ),
    untold("unguarded"),
  ],
  [
    "a frame of the kept event id, where the mod's answer said its record of the event saved, before the Send's bound",
    input(
      { state: "handed", wrote: "unknown", eventId: OFFER_EVENT, modRecord: "saved" },
      { ...BEFORE_BOUND, modHost: true, frame: { eventId: OFFER_EVENT } },
    ),
    RESTORED_HAND_OVER,
  ],
  [
    "a frame with no event id before the Send's bound",
    input(
      { state: "handed", wrote: "unknown", eventId: OFFER_EVENT },
      { ...BEFORE_BOUND, modHost: true, frame: {} },
    ),
    cell("wait", "nothing"),
  ],
  [
    "a recovery pass before the Send's bound, for a record whose frame may still hand it over",
    input(
      { state: "handed", wrote: "unknown", eventId: OFFER_EVENT },
      { ...BEFORE_BOUND, modHost: true },
    ),
    RESTORED_HAND_OVER,
  ],
  [
    "a recovery pass, for a record an earlier release saved with no event id",
    input({ state: "handed", wrote: "unknown", earlierRelease: true }, { modHost: true }),
    untold("unguarded"),
  ],
  [
    "a frame with no event id beside a pane's bridge that writes under the attempt's own id, before the Send's bound",
    input({ state: "handed", wrote: "unknown" }, { ...BEFORE_BOUND, frame: {} }),
    RESTORED_HAND_OVER,
  ],
  [
    "a Stop's read while this process saves the record handed for a frame with no event id, before it hands the Send over",
    input(
      { state: "handed", wrote: "open" },
      { modHost: true, live: { ...NOT_LIVE, handing: true } },
    ),
    cell("hand-over", "nothing", { canWithdraw: true, answerGivenUp: true }),
  ],
]

test.each(WRITE_ONCE)("decide, beside the mod after a restart: %s", (_name, given, expected) => {
  expect(decide(given)).toEqual(expected)
})

const UNKNOWN_BY_PASS = waits("unknown")

// One row per record past the Send's bound, or just before it, that no process holds. A record a
// write of which may have run unseen is handed over no more past the bound and gets the
// cannot-tell answer a Stop's unknown mark gets, which a recovery pass posts; before the bound, and
// for a record whose every write was refused having written nothing, a frame hands it over again.
const AT_BOUND: readonly (readonly [string, DecideInput, Decision])[] = [
  [
    "a Send handed over whose write ended unanswered, past its bound",
    input({ state: "handed", wrote: "unknown" }, PAST_BOUND),
    UNKNOWN_BY_PASS,
  ],
  [
    "a Send handed over whose write ended unanswered, before its bound",
    input({ state: "handed", wrote: "unknown" }, BEFORE_BOUND),
    cell("hand-over", "nothing", { answerGivenUp: true }),
  ],
  [
    "a Send handed over whose write the mod answered with a failure after which it may have written, past its bound, beside a pane's bridge",
    input({ state: "handed", wrote: "failed" }, PAST_BOUND),
    UNKNOWN_BY_PASS,
  ],
  [
    "a Send handed over beside the mod whose write-once record covers its frame, past its bound",
    input(
      { state: "handed", wrote: "unknown", eventId: OFFER_EVENT },
      { ...PAST_BOUND, modHost: true, frame: { eventId: OFFER_EVENT } },
    ),
    UNKNOWN_BY_PASS,
  ],
  [
    "a reservation whose earlier write ended unanswered or was cut short, past its bound",
    input({ state: "reserved", wrote: "unknown" }, PAST_BOUND),
    UNKNOWN_BY_PASS,
  ],
  [
    "a reservation whose earlier write ended unanswered or was cut short, before its bound",
    input({ state: "reserved", wrote: "unknown" }, BEFORE_BOUND),
    cell("hand-over", "nothing", { canWithdraw: true, answerGivenUp: true }),
  ],
  [
    "a reservation whose every write was refused having written nothing, past its bound",
    input({ state: "reserved", wrote: "refused" }, PAST_BOUND),
    cell("hand-over", "nothing", { canWithdraw: true, answerGivenUp: true }),
  ],
]

test.each(AT_BOUND)("decide, at the Send's bound: %s", (_name, given, expected) => {
  expect(decide(given)).toEqual(expected)
})

// One row per pair of pieces of evidence that can stand at once, each told apart by which comes
// first: the attempt's own row, a failed fsync's mark, a guarded bridge's hold, a Stop's unknown
// mark and a withdrawal.
const ORDER: readonly (readonly [string, DecideInput, Decision])[] = [
  [
    "a guarded bridge's hold beside a Stop's unknown mark: the hold stands",
    input(stopUnknown, { conflict: true }),
    waits("conflict"),
  ],
  [
    "the attempt's own row beside a guarded bridge's hold: the row is taken",
    input({ state: "reserved" }, { conflict: true, ownRowRead: true }),
    cell("take", "take"),
  ],
  [
    "the attempt's own row beside a Stop's unknown mark: the row is taken",
    input(stopUnknown, { ownRowRead: true }),
    cell("take", "take"),
  ],
  [
    "a failed fsync's mark on a row by identity: the mark stands over the row",
    input(
      { state: "cannot-tell", row: ROW, named: "attempt", posted: false, cause: "unsynced" },
      { ownRowRead: true },
    ),
    waits("unsynced"),
  ],
  [
    "an owed give-up beside the attempt's own row: the row is taken",
    input({ state: "given-up", posted: false, drop: "hook" }, { ownRowRead: true }),
    cell("take", "take"),
  ],
  [
    "a Stop's withdrawal beside the attempt's own row: the withdrawal stands",
    input(
      { state: "row-by-identity", row: ROW, named: "attempt" },
      { withdrawal: { posted: false } },
    ),
    cell("refuse", "nothing", { canWithdraw: true }),
  ],
  [
    "a Stop's withdrawal beside a guarded bridge's hold: the withdrawal stands",
    input({ state: "reserved" }, { conflict: true, withdrawal: { posted: false } }),
    cell("refuse", "nothing", { canWithdraw: true }),
  ],
  [
    "a Stop's withdrawal beside a Stop's unknown mark: the withdrawal stands",
    input(stopUnknown, { withdrawal: { posted: false } }),
    cell("refuse", "nothing", { canWithdraw: true }),
  ],
  [
    "a Stop's withdrawal beside a failed fsync's mark: the withdrawal stands",
    input(
      { state: "cannot-tell", row: ROW, named: "attempt", posted: false, cause: "unsynced" },
      { withdrawal: { posted: false } },
    ),
    cell("refuse", "nothing", { canWithdraw: true }),
  ],
  [
    "a Stop's withdrawal beside the restore's pending read: the withdrawal stands, and no Stop withdraws it again meanwhile",
    input({ state: "reserved" }, { withdrawal: { posted: false }, live: READ_PENDING }),
    cell("refuse", "nothing"),
  ],
]

test.each(ORDER)("decide, in order: %s", (_name, given, expected) => {
  expect(decide(given)).toEqual(expected)
})

const KEY = "message#1"
const turns = temporaryDirectories("claude-envoy-attempt-record")

/** A turn state on a file of its own, with the attempt KEY reserved and `setup` run on it. */
async function reservedState(
  setup: (state: RecordTurnState) => Promise<void>,
  syncRow?: NativeRowSync,
) {
  const file = userTurnStateFile(turns(), "session")
  const state = userTurnState(file, await readUserTurnState(file), undefined, undefined, syncRow)
  await state.handle(KEY)
  await setup(state)
  return { file, state }
}

/** Runs `act` while the turn file `file` cannot be written, and answers what it rejected with. */
async function whileUnwritable(file: string, act: () => Promise<unknown>): Promise<unknown> {
  const saved = `${file}.saved`
  await rename(file, saved)
  await mkdir(file)
  try {
    return await act().then(
      () => undefined,
      (error: unknown) => error,
    )
  } finally {
    await rm(file, { recursive: true })
    await rename(saved, file)
  }
}

// A post's record step saves the error reply posted from the record standing when the post comes
// back: an owed answer of the posted state is posted on its row and cause; a record a row of the
// attempt's own landing during the post moved off its owed answer becomes the posted answer on that
// row, which a sync of the row then supersedes; and a record the sync of its own row already moved
// to written or confirmed stays as it is, its receipt to post or posted. Control: a record step
// that saves whatever record stands as answered (`posted-record-confirms-standing`).
const POSTED: readonly (readonly [
  string,
  (state: RecordTurnState) => Promise<void>,
  AttemptRecord,
])[] = [
  [
    "an owed cannot-tell answer",
    (state) => state.oweCannotTell(KEY, "missing"),
    { state: "cannot-tell", posted: true, cause: "missing" },
  ],
  [
    "a record resting on the attempt's own row",
    (state) => state.delivered(ROW, "message", "identity", KEY),
    { state: "cannot-tell", posted: true, cause: "missing", row: ROW, named: "attempt" },
  ],
  [
    "a record the sync of its own row moved to written",
    async (state) => {
      await state.delivered(ROW, "message", "identity", KEY)
      await state.recordNativeWrite(KEY)
    },
    { state: "written", row: ROW, named: "attempt" },
  ],
  ["a confirmed record", (state) => state.confirmReceipt(KEY), { state: "confirmed" }],
]

test.each(POSTED)(
  "the record step of a posted cannot-tell reply over %s",
  async (_name, setup, saved) => {
    const { file, state } = await reservedState(setup)
    await state.answerPosted(KEY, { state: "cannot-tell", cause: "missing" })
    expect(state.record(KEY)).toEqual(saved)
    const restored = userTurnState(file, await readUserTurnState(file))
    expect(restored.record(KEY)).toEqual(saved)
  },
)

// Each state is saved before the act it permits, so where its save fails the act does not run, and
// the record is what a later frame or pass reads, which each row's last column gives.
const SAVES: readonly (readonly [
  string,
  (state: RecordTurnState) => Promise<void>,
  (state: RecordTurnState) => Promise<unknown>,
  (state: RecordTurnState) => void,
  { readonly key?: string; readonly frame: Decision["frame"]; readonly pass: Decision["pass"] },
])[] = [
  [
    "a reservation, before its accept goes on: the accept rejects",
    async () => undefined,
    (state) => state.handle("message#2"),
    (state) => expect(state.record("message#2")?.state).toBe("reserved"),
    { key: "message#2", frame: "hand-over", pass: "nothing" },
  ],
  [
    "handed, before the hand-over: the record stays reserved, so the redelivered frame hands it over",
    async () => undefined,
    (state) => state.handOver(KEY),
    (state) => expect(state.record(KEY)?.state).toBe("reserved"),
    { frame: "hand-over", pass: "nothing" },
  ],
  [
    "a held row's link: the link stays in memory for the next save",
    (state) => state.handOver(KEY),
    (state) => state.linkRow("row-held", KEY),
    (state) => expect(state.record(KEY)).toMatchObject({ state: "handed", links: ["row-held"] }),
    { frame: "cannot-tell", pass: "cannot-tell" },
  ],
  [
    "prompt-taken, before the frame's acknowledgement: the mark stays in memory for the redelivered frame to save",
    (state) => state.handOver(KEY),
    (state) => state.promptTaken(KEY),
    (state) => expect(state.record(KEY)?.state).toBe("prompt-taken"),
    { frame: "cannot-tell", pass: "cannot-tell" },
  ],
  [
    "a row by identity: the record rests on it in memory for the next save",
    async () => undefined,
    (state) => state.delivered(ROW, "message", "identity", KEY),
    (state) => expect(state.record(KEY)).toMatchObject({ state: "row-by-identity", row: ROW }),
    { frame: "take", pass: "take" },
  ],
  [
    "written, after a sync found its row durable: the record stays as it was, so no receipt posts on a written the file does not hold",
    (state) => state.delivered(ROW, "message", "identity", KEY),
    (state) => state.recordNativeWrite(KEY),
    (state) => expect(state.record(KEY)).toMatchObject({ state: "row-by-identity", row: ROW }),
    { frame: "take", pass: "take" },
  ],
  [
    "refused owed, before its reply: the record goes back to handed",
    (state) => state.handOver(KEY),
    (state) => state.oweRefusal(KEY),
    (state) => expect(state.record(KEY)?.state).toBe("handed"),
    { frame: "hand-over", pass: "nothing" },
  ],
  [
    "reserved again, after a write rejected with no reply: the record stays handed",
    (state) => state.handOver(KEY),
    (state) => state.unhand(KEY),
    (state) => expect(state.record(KEY)?.state).toBe("handed"),
    { frame: "hand-over", pass: "nothing" },
  ],
  [
    "a cannot-tell reply posted: the answer stays owed, so the next pass posts it again",
    (state) => state.oweCannotTell(KEY, "link"),
    (state) => state.answerPosted(KEY, { state: "cannot-tell", cause: "link" }),
    (state) => expect(state.record(KEY)).toMatchObject({ state: "cannot-tell", posted: false }),
    { frame: "cannot-tell", pass: "cannot-tell" },
  ],
  [
    "given-up, before its reply: the record goes back as it was, so no pass posts a reply the file does not hold",
    async () => undefined,
    (state) => state.oweGivenUpReply(KEY, "hook"),
    (state) => {
      expect(state.record(KEY)?.state).toBe("reserved")
      expect(state.givenUpReply(KEY)).toBeUndefined()
    },
    { frame: "hand-over", pass: "nothing" },
  ],
]

test.each(SAVES)("a failed save of %s", async (_name, setup, act, after, next) => {
  const { file, state } = await reservedState(setup)
  expect(await whileUnwritable(file, () => act(state))).toBeInstanceOf(Error)
  after(state)
  // What the next frame and pass of the attempt do: they read the record as the failed save left
  // it.
  const decision = decide({
    ...state.attemptFacts(next.key ?? KEY),
    live: NOT_LIVE,
    command: NO_COMMAND,
    card: "none",
    replyWaits: () => false,
  })
  expect([decision.frame, decision.pass]).toEqual([next.frame, next.pass])
})

// A Stop's withdrawal is saved before the Stop answers. A save of it that fails leaves it in
// memory and goes again until one lands, so the record reads withdrawn meanwhile, and the next
// frame and pass of the attempt refuse it; the save that lands holds it. Control: a failed save
// that takes the withdrawal back (`save-takes-back`).
test("a failed save of a Stop's withdrawal of a reserved attempt: the record stays withdrawn, so its frame refuses it, and the save goes again until it lands", async () => {
  const file = userTurnStateFile(turns(), "session")
  const warnings: string[] = []
  const state = userTurnState(
    file,
    await readUserTurnState(file),
    undefined,
    undefined,
    undefined,
    {
      warn: (text) => warnings.push(text),
    },
  )
  await state.handle(KEY)
  await rm(file)
  await mkdir(file)
  const withdrawn = state.withdraw(KEY, "withdrawn by a stop of turn t1")
  await until("the failed save", () => warnings.length > 0)
  expect(state.record(KEY)?.state).toBe("withdrawn")
  const decision = decide({
    ...state.attemptFacts(KEY),
    live: NOT_LIVE,
    command: NO_COMMAND,
    card: "none",
    replyWaits: () => false,
  })
  expect([decision.frame, decision.pass]).toEqual(["refuse", "nothing"])
  await rm(file, { recursive: true })
  await withdrawn
  expect(userTurnState(file, await readUserTurnState(file)).record(KEY)?.state).toBe("withdrawn")
})

test("a failed save of cannot-tell owed, before its reply: no reply posts, and the record goes back to its link", async () => {
  const { file, state } = await reservedState(async (state) => {
    await state.handOver(KEY)
    await state.linkRow("row-held", KEY)
  })
  const posted: string[] = []
  // As the router answers an attempt cannot-tell: the answer saved owed, then its reply posted.
  const answer = () =>
    state.oweCannotTell(KEY, "link").then(() => {
      posted.push(KEY)
    })
  expect(await whileUnwritable(file, answer)).toBeInstanceOf(Error)
  expect(posted).toEqual([])
  expect(state.record(KEY)).toMatchObject({ state: "handed", links: ["row-held"] })
})

test("a failed save of written posts no write receipt, and the next settle saves it and posts it once", async () => {
  const { file, state } = await reservedState((state) =>
    state.delivered(ROW, "message", "identity", KEY),
  )
  const receipts: string[] = []
  const receipt = async () => {
    receipts.push(KEY)
  }
  expect(await whileUnwritable(file, () => state.settleNativeWrite(KEY, receipt))).toBeInstanceOf(
    Error,
  )
  expect(receipts).toEqual([])
  await state.settleNativeWrite(KEY, receipt)
  await state.settleNativeWrite(KEY, receipt)
  expect(receipts).toEqual([KEY])
  expect((await readUserTurnState(file)).receipt_states).toEqual([[KEY, "confirmed"]])
})

test("a failed save of confirmed leaves the write unconfirmed, and the next settle posts its receipt again", async () => {
  const { file, state } = await reservedState((state) =>
    state.delivered(ROW, "message", "identity", KEY),
  )
  const receipts: string[] = []
  const saved = `${file}.saved`
  // The receipt posts, and the file cannot be written from then on, so the confirmation's save fails.
  const receiptThenUnwritable = async () => {
    receipts.push(KEY)
    await rename(file, saved)
    await mkdir(file)
  }
  await expect(state.settleNativeWrite(KEY, receiptThenUnwritable)).rejects.toThrow()
  await rm(file, { recursive: true })
  await rename(saved, file)
  expect(state.record(KEY)?.state).toBe("written")
  await state.settleNativeWrite(KEY, async () => {
    receipts.push(KEY)
  })
  expect(receipts).toEqual([KEY, KEY])
  expect((await readUserTurnState(file)).receipt_states).toEqual([[KEY, "confirmed"]])
})

test("a sync of the write's row that rejects puts the record back as it was, and no receipt posts", async () => {
  const rejecting: NativeRowSync = {
    sync: () => Promise.reject(new Error("the transcript could not be opened")),
    held: () => Promise.resolve(false),
    holds: () => Promise.resolve(false),
    close: () => Promise.resolve(),
  }
  const { state } = await reservedState(
    (state) => state.delivered(ROW, "message", "identity", KEY),
    rejecting,
  )
  const receipts: string[] = []
  await expect(
    state.settleNativeWrite(KEY, async () => {
      receipts.push(KEY)
    }),
  ).rejects.toThrow("the transcript could not be opened")
  expect(receipts).toEqual([])
  expect(state.record(KEY)).toMatchObject({ state: "row-by-identity", row: ROW })
  expect(state.receiptConfirmed(KEY)).toBe(false)
  expect(state.rowSyncing(KEY)).toBe(false)
})
