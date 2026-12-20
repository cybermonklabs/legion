import { expect, test } from "bun:test"
import { mkdir, rename, rm } from "node:fs/promises"
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories"
import {
  type AttemptView,
  type CardInput,
  type CommandInput,
  type DecideInput,
  type Decision,
  decide,
  type Live,
  NO_COMMAND,
  NOT_LIVE,
  type ThreadAnswer,
} from "./attempt-record"
import {
  readUserTurnState,
  type UserTurnState,
  userTurnState,
  userTurnStateFile,
} from "./user-turn-state"

const ROW = "row-own"
const OWN = "own-id"
const HOLDS: Live = { ...NOT_LIVE, holds: true }
const SYNCING: Live = { ...NOT_LIVE, syncing: true }
const READ_PENDING: Live = { ...NOT_LIVE, restoreReadPending: true }
const QUEUED: CommandInput = { state: "queued", replyPending: false }
const STARTED: CommandInput = { state: "started", replyPending: false }

/** The decision `decide` gives one attempt: every caller's column. */
const cell = (
  frame: Decision["frame"],
  pass: Decision["pass"],
  more: Partial<Pick<Decision, "canWithdraw" | "answerGivenUp" | "sync" | "tag">> = {},
): Decision => ({
  frame,
  pass,
  canWithdraw: more.canWithdraw ?? false,
  answerGivenUp: more.answerGivenUp ?? false,
  sync: more.sync ?? [],
  tag: more.tag ?? "none",
})

const input = (
  attempt: AttemptView | undefined,
  more: {
    readonly live?: Live
    readonly thread?: ThreadAnswer
    readonly ownId?: string
    readonly command?: CommandInput
    readonly card?: CardInput
    readonly cardRow?: boolean
  } = {},
): DecideInput => ({
  ...(attempt === undefined ? {} : { attempt }),
  ...(more.ownId === undefined ? {} : { ownId: more.ownId }),
  live: more.live ?? NOT_LIVE,
  ...(more.thread === undefined ? {} : { thread: more.thread }),
  command: more.command ?? NO_COMMAND,
  card: more.card ?? "none",
  ...(more.cardRow === undefined ? {} : { cardRow: more.cardRow }),
})

const unkeyed: AttemptView = {
  state: "row-by-identity",
  row: ROW,
  named: "message",
  fromMessage: true,
  recordState: "reserved",
}
const tagRow: AttemptView = { ...unkeyed, tagRow: true }
const openUnread: AttemptView = {
  state: "cannot-tell",
  row: ROW,
  named: "message",
  cause: "thread-unread",
  posted: true,
}

// One row per cell of `decide`'s table: each caller's column for one record, live input, thread
// answer, command and card.
const CELLS: readonly (readonly [string, DecideInput, Decision])[] = [
  [
    "a restored reservation while the restore's transcript read is pending",
    input({ state: "reserved" }, { live: READ_PENDING }),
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
    "a Send handed over with a held row's link, whose write this process awaits",
    input({ state: "handed", links: [ROW] }, { live: HOLDS }),
    cell("taken", "nothing"),
  ],
  [
    "a Send handed over with a held row's link, after a restart",
    input({ state: "handed", links: [ROW] }),
    cell("cannot-tell", "cannot-tell"),
  ],
  [
    "a Send the mod took as a prompt, whose row this process awaits",
    input({ state: "prompt-taken" }, { live: HOLDS }),
    cell("taken", "nothing"),
  ],
  [
    "a Send the mod took as a prompt, after a restart",
    input({ state: "prompt-taken" }),
    cell("cannot-tell", "cannot-tell"),
  ],
  [
    "a row of the Send's words whose sync runs",
    input({ state: "row-by-words", row: ROW, named: "words" }, { live: SYNCING }),
    cell("take", "take", { sync: [ROW], tag: "words" }),
  ],
  [
    "a row of the Send's words, after a restart",
    input({ state: "row-by-words", row: ROW, named: "words" }),
    cell("cannot-tell", "cannot-tell", { tag: "words" }),
  ],
  [
    "the attempt's own row",
    input({ state: "row-by-identity", row: ROW, named: "attempt" }, { ownId: OWN }),
    cell("take", "take", { sync: [ROW, OWN], tag: "identity" }),
  ],
  [
    "a row its message alone names, before the thread is read",
    input(unkeyed),
    cell("read-thread", "read-thread", { tag: "identity" }),
  ],
  [
    "an earlier release's tag row, before the thread is read: its frame waits for a pass",
    input(tagRow),
    cell("wait", "read-thread", { tag: "identity" }),
  ],
  [
    "a row its message alone names, where the thread holds this attempt alone",
    input(unkeyed, { thread: "only" }),
    cell("take", "take", { sync: [ROW], tag: "identity" }),
  ],
  [
    "a row its message alone names, where the thread holds another attempt too",
    input(unkeyed, { thread: "other" }),
    cell("cannot-tell", "cannot-tell", { tag: "identity" }),
  ],
  [
    "a row with no attempt, where the thread cannot be read",
    input(unkeyed, { thread: "unread" }),
    cell("cannot-tell", "cannot-tell", { tag: "identity" }),
  ],
  [
    "an earlier release's tag row, where the thread cannot be read",
    input(tagRow, { thread: "unread" }),
    cell("cannot-tell", "cannot-tell", { tag: "identity" }),
  ],
  [
    "an open cannot-tell answer, before a pass reads the thread again",
    input(openUnread),
    cell("taken", "read-thread", { tag: "identity" }),
  ],
  [
    "an open cannot-tell answer still owed, before a pass reads the thread again",
    input({ ...openUnread, posted: false }),
    cell("cannot-tell", "read-thread", { tag: "identity" }),
  ],
  [
    "an open cannot-tell answer whose thread now holds this attempt alone",
    input(openUnread, { thread: "only" }),
    cell("take", "take", { sync: [ROW], tag: "identity" }),
  ],
  [
    "an open cannot-tell answer whose thread still cannot be read",
    input(openUnread, { thread: "unread" }),
    cell("taken", "nothing", { tag: "identity" }),
  ],
  [
    "a write a sync found durable, its receipt still to post",
    input({ state: "written", row: ROW, named: "attempt" }),
    cell("take", "take", { tag: "identity" }),
  ],
  [
    "a write whose receipt posted",
    input({ state: "confirmed", row: ROW, named: "attempt" }),
    cell("taken", "nothing", { tag: "identity" }),
  ],
  [
    "a cannot-tell reply owed for a held row's link",
    input({ state: "cannot-tell", posted: false, cause: "link" }),
    cell("cannot-tell", "cannot-tell"),
  ],
  [
    "a cannot-tell reply owed for a sync that failed",
    input({ state: "cannot-tell", posted: false, cause: "unsynced" }),
    cell("wait", "cannot-tell"),
  ],
  [
    "a cannot-tell reply posted",
    input({ state: "cannot-tell", posted: true, cause: "link" }),
    cell("taken", "nothing"),
  ],
  [
    "a Stop's withdrawal whose reply is owed",
    input({ state: "withdrawn", posted: false }),
    cell("refuse", "stop-reply"),
  ],
  [
    "a Stop's withdrawal whose reply posted",
    input({ state: "withdrawn", posted: true }),
    cell("refuse", "nothing"),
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
  ["a give-up whose reply is owed", input({ state: "given-up" }), cell("refuse", "give-up-reply")],
  [
    "a queued command",
    input({ state: "reserved" }, { command: QUEUED }),
    cell("command", "command", { canWithdraw: true, answerGivenUp: true }),
  ],
  [
    "a queued command this process holds",
    input({ state: "reserved" }, { command: QUEUED, live: HOLDS }),
    cell("command", "command"),
  ],
  [
    "a queued command whose message holds an earlier attempt's row with no attempt",
    input(unkeyed, { command: QUEUED }),
    cell("command", "command", { canWithdraw: true, answerGivenUp: true }),
  ],
  [
    "a started command",
    input({ state: "reserved" }, { command: STARTED }),
    cell("command", "command", { answerGivenUp: true }),
  ],
  [
    "a kept card with no row",
    input(undefined, { card: "kept" }),
    cell("card", "nothing", { canWithdraw: true, answerGivenUp: true }),
  ],
  [
    "a kept card whose own row the mod stamped as its message",
    input(undefined, { card: "kept", cardRow: true }),
    cell("card", "nothing", { answerGivenUp: true }),
  ],
  [
    "a card whose reply is owed",
    input(undefined, { card: "answer-owed" }),
    cell("card", "card-reply"),
  ],
  [
    "a command attempt that also holds its own row takes the command's answer",
    input({ state: "row-by-identity", row: ROW, named: "attempt" }, { command: QUEUED }),
    cell("command", "command"),
  ],
  [
    "a kept card whose message holds another attempt's row takes the card's answer",
    input(unkeyed, { card: "kept" }),
    cell("card", "nothing", { canWithdraw: true, answerGivenUp: true }),
  ],
]

test.each(CELLS)("decide: %s", (_name, given, expected) => {
  expect(decide(given)).toEqual(expected)
})

const KEY = "message#1"
const turns = temporaryDirectories("claude-envoy-attempt-record")

/** A turn state on a file of its own, with the attempt KEY reserved and `setup` run on it. */
async function reservedState(setup: (state: UserTurnState) => Promise<void>) {
  const file = userTurnStateFile(turns(), "session")
  const state = userTurnState(file, await readUserTurnState(file))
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
    "handed, before the hand-over: the record stays reserved, so the redelivered frame hands it over",
    async () => undefined,
    (state) => state.handOver(KEY),
    (state) => expect(state.view(KEY)?.state).toBe("reserved"),
  ],
  [
    "a held row's link: the link stays in memory for the next save",
    (state) => state.handOver(KEY),
    (state) => state.linkRow("row-held", KEY),
    (state) => expect(state.view(KEY)).toMatchObject({ state: "handed", links: ["row-held"] }),
  ],
  [
    "prompt-taken, before the frame's acknowledgement: the mark stays in memory for the redelivered frame to save",
    (state) => state.handOver(KEY),
    (state) => state.promptTaken(KEY),
    (state) => expect(state.view(KEY)?.state).toBe("prompt-taken"),
  ],
  [
    "cannot-tell owed, before its reply: the record goes back to its link, and no reply posts",
    async (state) => {
      await state.handOver(KEY)
      await state.linkRow("row-held", KEY)
    },
    (state) => state.oweCannotTell(KEY, "link"),
    (state) => expect(state.view(KEY)).toMatchObject({ state: "handed", links: ["row-held"] }),
  ],
  [
    "refused owed, before its reply: the record goes back to handed",
    (state) => state.handOver(KEY),
    (state) => state.oweRefusal(KEY),
    (state) => expect(state.view(KEY)?.state).toBe("handed"),
  ],
  [
    "reserved again, after a write rejected with no reply: the record stays handed",
    (state) => state.handOver(KEY),
    (state) => state.unhand(KEY),
    (state) => expect(state.view(KEY)?.state).toBe("handed"),
  ],
  [
    "a final cannot-tell ending an open one: the answer stays open",
    async (state) => {
      state.takeRowFor(KEY, ROW)
      await state.oweCannotTell(KEY, "thread-unread")
      await state.confirmReceipt(KEY)
    },
    (state) => state.closeCannotTell(KEY, "threads"),
    (state) =>
      expect(state.view(KEY)).toMatchObject({
        state: "cannot-tell",
        cause: "thread-unread",
        posted: true,
      }),
  ],
]

test.each(SAVES)("a failed save of %s", async (_name, setup, act, after) => {
  const { file, state } = await reservedState(setup)
  expect(await whileUnwritable(file, () => act(state))).toBeInstanceOf(Error)
  after(state)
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
