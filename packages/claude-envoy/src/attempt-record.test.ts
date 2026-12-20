import { expect, test } from "bun:test"
import { mkdir, rename, rm } from "node:fs/promises"
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories"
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
import {
  readUserTurnState,
  type UserTurnState,
  userTurnState,
  userTurnStateFile,
} from "./user-turn-state"

const ROW = "row-own"
const HOLDS: Live = { ...NOT_LIVE, holds: true }
const SYNCING: Live = { ...NOT_LIVE, syncing: true }
const READ_PENDING: Live = { ...NOT_LIVE, restoreReadPending: true }
const QUEUED: CommandInput = { state: "queued", replyPending: false }
const STARTED: CommandInput = { state: "started", replyPending: false }

/** The decision `decide` gives one attempt: every caller's column. */
const cell = (
  frame: Decision["frame"],
  pass: Decision["pass"],
  more: Partial<Omit<Decision, "frame" | "pass">> = {},
): Decision => ({ canWithdraw: false, answerGivenUp: false, ...more, frame, pass })

/** The cannot-tell answer for `cause`, with the reply it gets. */
const untold = (
  cause: CannotTellCause,
  more: Partial<Omit<Decision, "frame" | "pass">> = {},
): Decision =>
  cell("cannot-tell", "cannot-tell", { cannotTell: cause, reply: "cannot-tell", ...more })

/** The answer of a cause whose frame waits for a pass that posts the unknown-write reply. */
const waits = (cause: CannotTellCause): Decision =>
  cell("wait", "cannot-tell", { cannotTell: cause, reply: "unknown-write" })

const input = (
  record: AttemptRecord | undefined,
  more: Partial<Omit<DecideInput, "record">> = {},
): DecideInput => ({
  ...(record === undefined ? {} : { record }),
  live: NOT_LIVE,
  command: NO_COMMAND,
  card: "none" satisfies CardInput,
  ...more,
})

const stopUnknown: AttemptRecord = { state: "cannot-tell", posted: false, cause: "unknown" }

// One row per cell of `decide`'s table: each caller's column for one record, the evidence beside
// it, live input, command and card.
const CELLS: readonly (readonly [string, DecideInput, Decision])[] = [
  [
    "a restored reservation while the restore's transcript read is pending",
    input({ state: "reserved" }, { live: READ_PENDING }),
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
    "a Send handed over, after a restart that found no row of it",
    input({ state: "handed" }),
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
    cell("refuse", "give-up-reply"),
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
]

test.each(CELLS)("decide: %s", (_name, given, expected) => {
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
]

test.each(ORDER)("decide, in order: %s", (_name, given, expected) => {
  expect(decide(given)).toEqual(expected)
})

const KEY = "message#1"
const turns = temporaryDirectories("claude-envoy-attempt-record")

/** A turn state on a file of its own, with the attempt KEY reserved and `setup` run on it. */
async function reservedState(
  setup: (state: UserTurnState) => Promise<void>,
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

// Each state is saved before the act it permits, so where its save fails the act does not run, and
// the record is what a later frame or pass reads.
const SAVES: readonly (readonly [
  string,
  (state: UserTurnState) => Promise<void>,
  (state: UserTurnState) => Promise<unknown>,
  (state: UserTurnState) => void,
])[] = [
  [
    "a reservation, before its accept goes on: the accept rejects",
    async () => undefined,
    (state) => state.handle("message#2"),
    (state) => expect(state.record("message#2")?.state).toBe("reserved"),
  ],
  [
    "handed, before the hand-over: the record stays reserved, so the redelivered frame hands it over",
    async () => undefined,
    (state) => state.handOver(KEY),
    (state) => expect(state.record(KEY)?.state).toBe("reserved"),
  ],
  [
    "a held row's link: the link stays in memory for the next save",
    (state) => state.handOver(KEY),
    (state) => state.linkRow("row-held", KEY),
    (state) => expect(state.record(KEY)).toMatchObject({ state: "handed", links: ["row-held"] }),
  ],
  [
    "prompt-taken, before the frame's acknowledgement: the mark stays in memory for the redelivered frame to save",
    (state) => state.handOver(KEY),
    (state) => state.promptTaken(KEY),
    (state) => expect(state.record(KEY)?.state).toBe("prompt-taken"),
  ],
  [
    "a row by identity: the record rests on it in memory for the next save",
    async () => undefined,
    (state) => state.delivered(ROW, "message", "identity", KEY),
    (state) => expect(state.record(KEY)).toMatchObject({ state: "row-by-identity", row: ROW }),
  ],
  [
    "refused owed, before its reply: the record goes back to handed",
    (state) => state.handOver(KEY),
    (state) => state.oweRefusal(KEY),
    (state) => expect(state.record(KEY)?.state).toBe("handed"),
  ],
  [
    "reserved again, after a write rejected with no reply: the record stays handed",
    (state) => state.handOver(KEY),
    (state) => state.unhand(KEY),
    (state) => expect(state.record(KEY)?.state).toBe("handed"),
  ],
  [
    "a cannot-tell reply posted: the answer stays owed, so the next pass posts it again",
    (state) => state.oweCannotTell(KEY, "link"),
    (state) => state.replyPosted(KEY),
    (state) => expect(state.record(KEY)).toMatchObject({ state: "cannot-tell", posted: false }),
  ],
  [
    "a Stop's withdrawal of a reserved attempt: the record is reserved again, so its frame hands it over",
    async () => undefined,
    (state) => state.withdraw(KEY, "withdrawn by a stop of turn t1"),
    (state) => {
      expect(state.record(KEY)?.state).toBe("reserved")
      expect(state.withdrawal(KEY)).toBeUndefined()
    },
  ],
  [
    "given-up, before its reply: the owed reply stays in memory for the next pass to post",
    async () => undefined,
    (state) => state.oweGivenUpReply(KEY, "hook"),
    (state) => {
      expect(state.record(KEY)).toMatchObject({ state: "given-up", posted: false })
      expect(state.givenUpReply(KEY)).toBe("hook")
    },
  ],
]

test.each(SAVES)("a failed save of %s", async (_name, setup, act, after) => {
  const { file, state } = await reservedState(setup)
  expect(await whileUnwritable(file, () => act(state))).toBeInstanceOf(Error)
  after(state)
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
