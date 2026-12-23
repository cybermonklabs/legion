/**
 * The record of what a session did with the messages Dispatch sent it (`../src/user-turn-state`):
 * the attempts it handled, which must outlive the process, and the row each delivered message
 * turned out to be.
 */
import { expect, test } from "bun:test"
import { mkdir, mkdtemp, readdir, readFile, rename, rm, utimes, writeFile } from "node:fs/promises"
import { tmpdir } from "node:os"
import { dirname, join } from "node:path"
import {
  actOnAttempt,
  STOP_ANSWER_WINDOW_MS,
  stopAnswerOwed,
} from "@legion/pi-shared/accept-user-turn"
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories"
import { until } from "@legion/test-fixtures/wait"
import { z } from "zod"
import { type AttemptState, decide, NO_COMMAND, NOT_LIVE } from "../src/attempt-record"
import type { NativeRowSync } from "../src/claude-transcript"
import { inboxAttemptUUID, inboxUserUUID } from "../src/inbox-uuid"
import { STATE_FILE_MAX_AGE_MS } from "../src/session-state"
import {
  HANDLED_ATTEMPTS_MAX,
  NativeRowUnsyncedError,
  pruneStaleSessionTurns,
  type ReceiptTurnState,
  type RecordTurnState,
  readUserTurnState,
  restoredNativeCandidates,
  type UserTurnState,
  type UserTurnStateFile,
  UserTurnStateSchema,
  userTurnState,
  userTurnStateFile,
} from "../src/user-turn-state"

const commandState = temporaryDirectories("claude-envoy-command-state")

/** The state of a session whose Legion bridge takes receipts (`receiptTurnState`), which keeps
 *  each reservation's receipt and no records: the session whose bookkeeping the tests that call it
 *  read (tag rows, a bridge's answers under a message's tag, Stop marks on receipt states). */
const receiptState = (
  ...[file, restored, now, nativeRows, syncRow]: Parameters<typeof userTurnState>
): ReceiptTurnState =>
  userTurnState(file, restored, now, nativeRows, syncRow, { receiptBridge: true })

/** The row id a guarded Legion bridge writes the Send of attempt 1 of each message these tests
 *  name under, and a card of that attempt (`inboxAttemptUUID`): the message's tag
 *  (`inboxUserUUID`) with its low 31 bits XORed with the attempt. Fixed here, apart from the code
 *  that makes it, so the tests also run against a release that tagged rows by message alone, and
 *  fail there by their assertions. */
const FIRST_ATTEMPT_ROW = {
  "written-message": "42096398-d73f-55df-bf44-becc7e1cc379",
  "another-message": "39fcda3c-ab22-523b-b4eb-b33ea4b2e290",
  withdrawn: "fd60c459-d03b-56a8-a00f-5c72ca868c82",
  own: "5b397565-1c3c-5b92-9044-c096dc30a1c3",
} as const

test("the record is kept per session id, and a session id that is not a path segment is encoded", () => {
  expect(userTurnStateFile("/data", "ses_a")).toBe("/data/turns/ses_a.json")
  expect(userTurnStateFile("/data", "..")).toBe("/data/turns/...json")
})

test("a handled attempt is on disk before the write resolves, and a new reader finds it", async () => {
  const directory = await mkdtemp(join(tmpdir(), "claude-envoy-turn-state-"))
  try {
    const file = userTurnStateFile(directory, "ses_a")
    const state = userTurnState(file, await readUserTurnState(file))
    expect(state.handled("m1#1")).toBe(false)

    await state.handle("m1#1")
    await state.delivered("row-7", "m1", "identity")

    const reread = userTurnState(file, await readUserTurnState(file))
    expect(reread.handled("m1#1")).toBe(true)
    expect(reread.handled("m1#2")).toBe(false)
    expect(reread.messageOf("row-7")).toBe("m1")
  } finally {
    await rm(directory, { recursive: true, force: true })
  }
})

// A release before write receipts records each attempt handled and saves no reservation, so a
// frame of one may be of a Send it accepted and never handed over (`handledBeforeReceipts`). An
// attempt the plugin handles is no such one unless it records it so (`recordBeforeReceipts`): not
// while it holds the reservation, not once it retired it or refused the attempt before any accept,
// and not after a restart, also where no release before write receipts handled anything.
for (const [start, earlier] of [
  ["a file a release before write receipts wrote", ["earlier#1"]],
  ["no file", []],
] as const) {
  test(`only an attempt a release before write receipts handled is handled before receipts, across restarts: ${start}`, async () => {
    const file = userTurnStateFile(commandState(), "handled-before-receipts")
    if (earlier.length > 0) {
      await mkdir(dirname(file), { recursive: true })
      await writeFile(file, `${JSON.stringify({ handled: earlier, commands: [], rows: [] })}\n`)
    }
    const state = userTurnState(file, await readUserTurnState(file))
    await state.handle("retired#1")
    await state.retireReservation("retired#1")
    await state.handleWithoutReservation("refused#1")
    await state.handle("reserved#1")
    const restarted = userTurnState(file, await readUserTurnState(file))
    await restarted.handle("later#1")
    const again = userTurnState(file, await readUserTurnState(file))
    for (const current of [state, restarted, again]) {
      const keys = ["earlier#1", "retired#1", "refused#1", "reserved#1", "later#1", "unhandled#1"]
      expect(keys.filter((key) => current.handledBeforeReceipts(key))).toEqual([...earlier])
    }
  })
}

test("an attempt the bounded handled history drops is handled before receipts no more", async () => {
  const file = userTurnStateFile(commandState(), "handled-before-receipts-bound")
  const older = Array.from({ length: HANDLED_ATTEMPTS_MAX - 1 }, (_, index) => `older-${index}#1`)
  const state = userTurnState(file, { handled: ["earlier#1", ...older], commands: [], rows: [] })
  await state.handle("later#1")
  const restarted = userTurnState(file, await readUserTurnState(file))
  for (const current of [state, restarted]) {
    expect(current.handled("earlier#1")).toBe(false)
    expect(current.handledBeforeReceipts("earlier#1")).toBe(false)
    expect(current.handledBeforeReceipts("older-0#1")).toBe(true)
  }
  expect((await readUserTurnState(file)).handled_before_receipts).toEqual(older)
})

// Dispatch can answer the plugin's own accept or recovery of an attempt with an acceptance a
// release before write receipts made, as it answers a new pod's first accept of a Send the old
// pod's release accepted. The plugin records that attempt handled before receipts, and the record
// holds across a restart, also for an attempt whose handled mark the bounded history had dropped,
// so a frame of it is decided as one of an attempt that release handled. A record whose write
// fails is not taken.
test("an attempt recorded handled before receipts is one across restarts, and one whose record fails to write is not", async () => {
  const file = userTurnStateFile(commandState(), "recorded-before-receipts")
  const state = userTurnState(file, await readUserTurnState(file))
  await state.handle("moved#1")
  await state.recordBeforeReceipts("moved#1")
  await state.retireReservation("moved#1")
  await state.recordBeforeReceipts("dropped#1")
  const restarted = userTurnState(file, await readUserTurnState(file))
  for (const current of [state, restarted]) {
    for (const key of ["moved#1", "dropped#1"]) {
      expect(current.handled(key)).toBe(true)
      expect(current.handledBeforeReceipts(key)).toBe(true)
      expect(current.canRecover(key)).toBe(false)
    }
    expect(current.handledBeforeReceipts("unrecorded#1")).toBe(false)
  }

  const directory = commandState()
  await writeFile(join(directory, "turns"), "")
  const unwritable = userTurnState(userTurnStateFile(directory, "ses_a"), {
    handled: [],
    commands: [],
    rows: [],
  })
  await expect(unwritable.recordBeforeReceipts("moved#1")).rejects.toThrow()
  expect(unwritable.handledBeforeReceipts("moved#1")).toBe(false)
})

test("both callers see the failure to persist the same delivered row", async () => {
  const directory = commandState()
  const blocker = join(directory, "turns")
  const file = userTurnStateFile(directory, "ses_a")
  await writeFile(blocker, "")
  const state = userTurnState(file, { handled: [], commands: [], rows: [] })
  const results = await Promise.allSettled([
    state.delivered("row-7", "m1", "identity"),
    state.delivered("row-7", "m1", "identity"),
  ])
  expect(results.map(({ status }) => status)).toEqual(["rejected", "rejected"])
  await rm(blocker)
  await state.handle("m2#1")
  expect((await readUserTurnState(file)).rows).toEqual([
    { row: "row-7", message_id: "m1", exact: true },
  ])
})

/** Messages of the rows below, each a person's Send, and the rows Claude Code wrote of inputs under
 *  ids of its own. */
const DELIVERED = {
  attempt: "5a8e2f1c-7d34-4b9a-a6e0-3c1f9b2d4e81",
  tag: "9d2c6a4e-1b7f-4e35-8c09-6f3a2e1d5b74",
  rehanded: "2e7b9f3d-4c1a-4d86-b5e2-8a0c6f9d1e37",
  words: "7c1e5b9a-3f2d-4a68-9e4b-1d7c3a5f8e02",
} as const
const REHANDED_ROW = "b4f81c2e-6a3d-4e97-a0c5-2d9e7f1b3a68"
const SAME_WORDS_ROW = "e3a7d1b5-9c2f-4b60-8d4e-6f0a2c8e1b95"

// A turn file a release with write receipts wrote holds the rows it tied to their message by
// identity, with no mark where the row's own id shows it: the row id the bridge wrote a line of
// the message under, an attempt's own or the message's tag, and the row id it handed an
// attempt's line over again under (`row_uuids`). Each shows its message delivered. A row a release
// before write receipts linked to its Send by the row's words, under Claude Code's own id, ties
// it to nothing, and shows only that whether the message was delivered cannot be told, though it
// still names the message the live view draws; a message with no row shows nothing.
test("a restored row shows its message delivered where its id ties it to the message, and not where only words linked it", async () => {
  const file = userTurnStateFile(commandState(), "restored-delivered-rows")
  await mkdir(dirname(file), { recursive: true })
  await writeFile(
    file,
    JSON.stringify({
      handled: [],
      commands: [],
      rows: [
        {
          row: inboxAttemptUUID({ messageId: DELIVERED.attempt, attempt: 1 }),
          message_id: DELIVERED.attempt,
        },
        { row: inboxUserUUID(DELIVERED.tag), message_id: DELIVERED.tag },
        { row: REHANDED_ROW, message_id: DELIVERED.rehanded },
        { row: SAME_WORDS_ROW, message_id: DELIVERED.words },
      ],
      row_uuids: [[`${DELIVERED.rehanded}#1`, REHANDED_ROW]],
    }),
  )
  const state = receiptState(file, await readUserTurnState(file))
  expect(
    [DELIVERED.attempt, DELIVERED.tag, DELIVERED.rehanded].map((id) => state.deliveredRowLink(id)),
  ).toEqual(["identity", "identity", "identity"])
  expect(state.deliveredRowLink(DELIVERED.words)).toBe("words")
  expect(state.deliveredRowLink("a-message-with-no-row")).toBeUndefined()
  expect(state.messageOf(SAME_WORDS_ROW)).toBe(DELIVERED.words)
})

// A row under Claude Code's own id that its writer tied to its message by identity is marked so
// in the file, and shows the message delivered after a restart; a later record of the row by its
// words keeps the mark, and a later record by identity marks a row first linked by words. A row
// whose id ties it to the message needs no mark, and a row linked by words alone gets none.
test("a row its writer tied to its message by identity is marked in the file and shows the message delivered after a restart", async () => {
  const file = userTurnStateFile(commandState(), "marked-delivered-rows")
  const state = userTurnState(file, await readUserTurnState(file))
  const attemptRow = inboxAttemptUUID({ messageId: DELIVERED.attempt, attempt: 1 })
  await state.delivered("mod-row", DELIVERED.tag, "identity")
  await state.delivered("mod-row", DELIVERED.tag, "words")
  await state.delivered(SAME_WORDS_ROW, DELIVERED.words, "words")
  await state.delivered("later-row", DELIVERED.rehanded, "words")
  expect(state.deliveredRowLink(DELIVERED.rehanded)).toBe("words")
  await state.delivered("later-row", DELIVERED.rehanded, "identity")
  await state.delivered(attemptRow, DELIVERED.attempt, "identity")
  expect((await readUserTurnState(file)).rows).toEqual([
    { row: "mod-row", message_id: DELIVERED.tag, exact: true },
    { row: SAME_WORDS_ROW, message_id: DELIVERED.words },
    { row: "later-row", message_id: DELIVERED.rehanded, exact: true },
    { row: attemptRow, message_id: DELIVERED.attempt },
  ])
  const restarted = userTurnState(file, await readUserTurnState(file))
  expect(
    [DELIVERED.tag, DELIVERED.rehanded, DELIVERED.attempt].map((id) =>
      restarted.deliveredRowLink(id),
    ),
  ).toEqual(["identity", "identity", "identity"])
  expect(restarted.deliveredRowLink(DELIVERED.words)).toBe("words")
})

// A row the turn state holds for one attempt of a message, under that attempt's own id or by its
// writer's word, is that attempt's alone. Named again as a row of a retry of the message, the row
// moves neither record: the retry stays reserved, also after a restart, so its frame never takes
// the Send on a row of an attempt a Stop may have withdrawn, and the first attempt keeps its row.
// Control: `takeRow` taking a row that another attempt's id or record names.
test("a row the turn state holds for one attempt of a message moves no record of a retry that names it", async () => {
  const file = userTurnStateFile(commandState(), "another-attempts-row")
  const state = userTurnState(file, await readUserTurnState(file))
  const [first, retry] = [`${DELIVERED.attempt}#1`, `${DELIVERED.attempt}#2`]
  await state.handle(first)
  await state.handle(retry)
  await state.delivered("first-row", DELIVERED.attempt, "identity", first)
  await state.delivered("first-row", DELIVERED.attempt, "identity", retry)
  await state.delivered(
    inboxAttemptUUID({ messageId: DELIVERED.attempt, attempt: 1 }),
    DELIVERED.attempt,
    "identity",
    retry,
  )
  expect(state.record(retry)).toEqual({ state: "reserved" })
  expect(state.record(first)).toMatchObject({
    state: "row-by-identity",
    row: "first-row",
    named: "attempt",
  })
  const restarted = userTurnState(file, await readUserTurnState(file))
  expect(restarted.record(retry)).toEqual({ state: "reserved" })
})

test("a returned slash command retries a queued refusal but not an answered one after restore", async () => {
  const file = userTurnStateFile(commandState(), "ses_a")
  const key = "m1#1"
  const rows = [{ row: "row-1", message_id: "m1" }]
  await Bun.write(file, JSON.stringify({ handled: [key], rows }))
  const restored = await readUserTurnState(file)
  expect(restored).toEqual({ handled: [key], commands: [], rows })
  const state = userTurnState(file, restored)
  expect(state.command(key)).toBeUndefined()
  await state.queueCommand(key)
  expect(
    await state.settleCommand(key, async () => {
      expect((await readUserTurnState(file)).commands).toEqual([[key, "queued"]])
      return false
    }),
  ).toBe(false)

  const queued = userTurnState(file, await readUserTurnState(file))
  expect(queued.command(key)).toBe("queued")
  expect(await queued.settleCommand(key, async () => true)).toBe(true)
  expect((await readUserTurnState(file)).commands).toEqual([[key, "answered"]])

  const answered = userTurnState(file, await readUserTurnState(file))
  expect(answered.command(key)).toBe("answered")
  expect(answered.command("m1#2")).toBeUndefined()
  expect(
    await answered.settleCommand(key, async () => {
      throw new Error("a restore tried to post an answered refusal again")
    }),
  ).toBe(true)
})

test("a relay that closes before a slash command can start refuses it without handoff", async () => {
  const file = userTurnStateFile(commandState(), "ses_a")
  const key = "m1#1"
  const state = userTurnState(file, await readUserTurnState(file))
  await state.handle(key)
  await state.queueCommand(key)
  const starting = state.startCommand(
    key,
    () => {
      throw new Error("the relay closed")
    },
    () => {
      throw new Error("the command reached the closed relay")
    },
  )
  const closing = state.settleCommand(key, async () => {
    expect((await readUserTurnState(file)).commands).toEqual([[key, "queued"]])
    return true
  })
  await expect(starting).rejects.toThrow("the relay closed")
  expect(await closing).toBe(true)
  expect((await readUserTurnState(file)).commands).toEqual([[key, "answered"]])
  const restored = userTurnState(file, await readUserTurnState(file))
  expect(restored.receiptAttempts()).toEqual([])
  expect(restored.canRecover(key)).toBe(false)
  expect(restored.receiptConfirmed(key)).toBe(true)
})

test("a record nothing has touched for a month is swept, and a current one is kept", async () => {
  const directory = await mkdtemp(join(tmpdir(), "claude-envoy-turn-state-"))
  try {
    const old = userTurnStateFile(directory, "ses_old")
    const live = userTurnStateFile(directory, "ses_live")
    await userTurnState(old, { handled: [], commands: [], rows: [] }).handle("m1#1")
    await userTurnState(live, { handled: [], commands: [], rows: [] }).handle("m2#1")
    const longAgo = new Date(Date.now() - STATE_FILE_MAX_AGE_MS - 60_000)
    await utimes(old, longAgo, longAgo)

    await pruneStaleSessionTurns(directory)

    expect(await readdir(join(directory, "turns"))).toEqual(["ses_live.json"])
  } finally {
    await rm(directory, { recursive: true, force: true })
  }
})

test("a restarted started command retries its missing reply without running the command again", async () => {
  const file = userTurnStateFile(commandState(), "interrupted-command")
  const key = "message#1"
  const running = userTurnState(file, await readUserTurnState(file))
  await running.handle(key)
  await running.queueCommand(key)
  let handoffs = 0
  await running.startCommand(
    key,
    () => true,
    () => {
      handoffs++
    },
  )
  const resumed = userTurnState(file, await readUserTurnState(file))
  expect(resumed.unansweredCommands()).toEqual([[key, "interrupted"]])
  expect(await resumed.settleCommand(key, async () => false)).toBe(false)
  // A plugin of the release before answers a returned frame of a started command with nothing, and
  // one of a queued command that it was not sent, which may be false here.
  expect((await readUserTurnState(file)).commands).toEqual([[key, "started"]])
  const again = userTurnState(file, await readUserTurnState(file))
  expect(again.unansweredCommands()).toEqual([[key, "interrupted"]])
  let replies = 0
  expect(
    await again.settleCommand(key, async () => {
      replies++
      return true
    }),
  ).toBe(true)
  const answered = userTurnState(file, await readUserTurnState(file))
  expect(answered.unansweredCommands()).toEqual([])
  expect(replies).toBe(1)
  expect(handoffs).toBe(1)
})

test("a known durable Codex queue item remains distinct from a native write after restart", async () => {
  const file = userTurnStateFile(commandState(), "native-queue")
  const state = userTurnState(file, await readUserTurnState(file))
  await state.handle("message#1")
  await state.queuedAtHost("message#1")
  const resumed = userTurnState(file, await readUserTurnState(file))
  expect(resumed.hostQueued("message#1")).toBe(true)
  expect(resumed.messageOf("message")).toBeUndefined()
  expect(resumed.canRecover("message#1")).toBe(true)
  await resumed.retireReservation("message#1")
  expect(userTurnState(file, await readUserTurnState(file)).canRecover("message#1")).toBe(false)
})

test("modern reservations outlive frame settlement until their positive receipt is confirmed", async () => {
  const file = userTurnStateFile(commandState(), "pending-native-receipt")
  const state = userTurnState(file, await readUserTurnState(file))
  await state.handle("message#1")
  await state.queuedAtHost("message#1")
  await state.delivered("native-row", "message", "identity")
  const resumed = userTurnState(file, await readUserTurnState(file))
  expect(resumed.receiptAttempts()).toEqual(["message#1"])
  await resumed.confirmReceipt("message#1")
  const confirmed = userTurnState(file, await readUserTurnState(file))
  expect(confirmed.receiptAttempts()).toEqual([])
  expect(confirmed.canRecover("message#1")).toBe(false)
  expect(confirmed.receiptConfirmed("message#1")).toBe(true)
  expect(confirmed.messageOf("native-row")).toBe("message")
})

/** How many later attempts a row of the bounded history handles and confirms through the turn
 *  state itself; the last of them takes the history past `HANDLED_ATTEMPTS_MAX`. The attempts
 *  before them come from the saved file (`saveHistoryBeforeBound`): every save of the turn file
 *  fsyncs, so a row that saved twice per attempt up to the bound would spend its time there. */
const LIVE_LATER = 2

/** Saves at `file` what a session saves once it reserved `oldest` and then handled and confirmed
 *  the attempts `later-0#1` on, all but the last `LIVE_LATER` of `HANDLED_ATTEMPTS_MAX`: each
 *  attempt handled, its receipt, and its record. A handle of `oldest` after the restore keeps it
 *  oldest, since the history keeps the place of an attempt it already holds, and a session whose
 *  bridge takes receipts reads the receipts alone. */
async function saveHistoryBeforeBound(file: string, oldest: string): Promise<void> {
  const later = Array.from(
    { length: HANDLED_ATTEMPTS_MAX - LIVE_LATER },
    (_, index) => `later-${index}#1`,
  )
  const history: UserTurnStateFile = {
    handled: [oldest, ...later],
    handled_before_receipts: [],
    commands: [],
    rows: [],
    receipt_states: [
      [oldest, "reserved"],
      ...later.map((key): [string, "confirmed"] => [key, "confirmed"]),
    ],
    attempts: [
      { key: oldest, state: "reserved" },
      ...later.map((key) => ({ key, state: "confirmed" as const })),
    ],
  }
  await mkdir(dirname(file), { recursive: true })
  await writeFile(file, `${JSON.stringify(history)}\n`)
}

/** Handles and confirms through `state` the last `LIVE_LATER` later attempts of the history
 *  `saveHistoryBeforeBound` saved. */
async function handleLastLater(state: UserTurnState): Promise<void> {
  for (let index = HANDLED_ATTEMPTS_MAX - LIVE_LATER; index < HANDLED_ATTEMPTS_MAX; index++) {
    await state.handle(`later-${index}#1`)
    await state.confirmReceipt(`later-${index}#1`)
  }
}

test("later Sends never drop a reservation whose positive receipt is still missing", async () => {
  const file = userTurnStateFile(commandState(), "receipt-retention")
  await saveHistoryBeforeBound(file, "unconfirmed#1")
  const state = userTurnState(file, await readUserTurnState(file))
  await state.handle("unconfirmed#1")
  await handleLastLater(state)
  const resumed = userTurnState(file, await readUserTurnState(file))
  expect(resumed.receiptAttempts()).toEqual(["unconfirmed#1"])
  // Each settled reservation leaves with its confirmation, so the file stays bounded.
  expect((await readUserTurnState(file)).receipt_states?.length).toBeLessThanOrEqual(
    HANDLED_ATTEMPTS_MAX,
  )
  // A reservation a legacy host downgrades leaves too, and never returns as unresolved work.
  await resumed.retireReservation("unconfirmed#1")
  expect(userTurnState(file, await readUserTurnState(file)).receiptAttempts()).toEqual([])
})

// A reservation's late reason and owed handoff are its own. A reservation of the key made again,
// as a settled line of its Send makes one (`../src/user-turn-router`), states neither: once the
// bounded history has forgotten a key whose reservation was confirmed, which forgets both with it,
// and once its reservation was retired, which forgets both at the retirement (`retireReservation`).
for (const [ended, how] of [
  ["confirmed", "the bounded history forgot its confirmed reservation"],
  ["retired", "its reservation was retired, whose retirement forgets both"],
] as const) {
  test(`a key reserved again after ${how} carries no stale late-accept reason and no stale owed handoff`, async () => {
    const file = userTurnStateFile(commandState(), `reserved-again-${ended}`)
    const key = "again#1"
    await saveHistoryBeforeBound(file, key)
    const state = userTurnState(file, await readUserTurnState(file))
    await state.handle(key, "behind_bridge_hold")
    await state.oweHandoff(key)
    expect(state.lateAccept(key)).toBe("behind_bridge_hold")
    expect(state.handoffOwed(key)).toBe(true)
    await (ended === "confirmed" ? state.confirmReceipt(key) : state.retireReservation(key))
    await handleLastLater(state)
    expect(state.handled(key)).toBe(false)
    expect(state.receiptConfirmed(key)).toBe(false)
    await state.handle(key)
    expect(state.canRecover(key)).toBe(true)
    expect([state.lateAccept(key), state.handoffOwed(key)]).toEqual([undefined, false])
  })
}

/** A row sync whose fsync fails, so the row it covers may have been dropped. */
const failedSync: NativeRowSync = {
  sync: async () => "failed",
  held: async () => false,
  holds: async () => false,
  close: async () => undefined,
}

// Whether an attempt's Send may already be in Claude Code's conversation is a fact about the
// attempt, not about one reservation of it: its own row in the transcript shows it written, and a
// failed fsync, the bridge's take with no sync, evidence under its message's tag alone, a guarded
// bridge's hold of its line or a Stop's mark leave it unknown. A key reserved again after the
// bounded history forgot it keeps that fact, so the router hands its Send to Claude Code no more
// (`nativeWritten`, `nativeUnknown` in `../src/user-turn-router`), as the cannot-tell reply an
// unknown one got says: it was not sent again.
const ATTEMPT_FACTS: readonly (readonly [
  string,
  "written" | "unknown",
  (file: string, key: string) => Promise<UserTurnState>,
])[] = [
  [
    "whose own row the restore found in the transcript",
    "written",
    async (file, key) => {
      await userTurnState(file, await readUserTurnState(file)).handle(key)
      const own = new Set([FIRST_ATTEMPT_ROW["written-message"]])
      return userTurnState(file, await readUserTurnState(file), undefined, own)
    },
  ],
  [
    "whose row a failed fsync may have dropped",
    "unknown",
    async (file, key) => {
      const restored = await readUserTurnState(file)
      const state = userTurnState(file, restored, undefined, undefined, failedSync)
      await state.handle(key)
      await expect(state.recordNativeWrite(key)).rejects.toThrow(NativeRowUnsyncedError)
      return state
    },
  ],
  [
    "whose take the bridge reported before any sync covered its row",
    "unknown",
    async (file, key) => {
      const state = receiptState(file, await readUserTurnState(file))
      await state.handle(key)
      await state.rowUnsyncedAtBridge(key)
      return state
    },
  ],
  [
    "whose only evidence is a bridge's answer under its message's tag",
    "unknown",
    async (file, key) => {
      const state = receiptState(file, await readUserTurnState(file))
      await state.handle(key)
      state.legacyAnswer(key)
      return state
    },
  ],
  [
    "whose line a guarded bridge held back",
    "unknown",
    async (file, key) => {
      const state = userTurnState(file, await readUserTurnState(file))
      await state.handle(key)
      state.legacyConflict(key)
      return state
    },
  ],
  [
    "a Stop left unknown",
    "unknown",
    async (file, key) => {
      const state = userTurnState(file, await readUserTurnState(file))
      await state.handle(key)
      await state.stopLeftUnknown(key)
      return state
    },
  ],
]

for (const [fact, write, mark] of ATTEMPT_FACTS) {
  test(`an attempt ${fact} is still ${write} once reserved again after the bounded history forgot its confirmed reservation, so its Send is not handed to Claude Code again`, async () => {
    const key = "written-message#1"
    const file = userTurnStateFile(commandState(), "attempt-fact")
    await saveHistoryBeforeBound(file, key)
    const state = await mark(file, key)
    const known = write === "written" ? [true, false] : [false, true]
    expect([state.nativeWritten(key), state.nativeUnknown(key)]).toEqual(known)
    await state.confirmReceipt(key)
    await handleLastLater(state)
    expect(state.handled(key)).toBe(false)
    expect(state.receiptConfirmed(key)).toBe(false)
    await state.handle(key)
    expect([state.nativeWritten(key), state.nativeUnknown(key)]).toEqual(known)
  })
}

// A retired reservation, such as a legacy accept's, must stay retired when Dispatch's answer
// later confirms its attempt: a recoverable attempt sends its next frame to the recovery route,
// which a server without write receipts does not have. Only a refusal records a confirmation
// for an attempt that holds no reservation, and that one keeps its attempt consumed after a
// restart without becoming recovery work.
test("confirming a retired reservation leaves it unrecoverable, while a refusal's confirmation keeps its attempt consumed", async () => {
  const file = userTurnStateFile(commandState(), "confirmation-without-reservation")
  const state = userTurnState(file, await readUserTurnState(file))
  await state.handle("legacy#1")
  await state.retireReservation("legacy#1")
  await state.confirmReceipt("legacy#1")
  await state.handleWithoutReservation("refused#1")
  await state.confirmRefusal("refused#1")
  const resumed = userTurnState(file, await readUserTurnState(file))
  expect(resumed.canRecover("legacy#1")).toBe(false)
  expect(resumed.receiptConfirmed("legacy#1")).toBe(false)
  expect(resumed.handled("refused#1")).toBe(true)
  expect(resumed.receiptConfirmed("refused#1")).toBe(true)
  expect(resumed.receiptAttempts()).toEqual([])
})

test("native evidence survives handled and row history pruning until its receipt settles", async () => {
  const file = userTurnStateFile(commandState(), "native-evidence-retention")
  const key = "unconfirmed#1"
  const later = Array.from({ length: HANDLED_ATTEMPTS_MAX }, (_, index) => `later-${index}#1`)
  const state = receiptState(file, {
    handled: [key, ...later],
    commands: [],
    rows: [
      { row: "native-row", message_id: "unconfirmed" },
      ...later.map((message_id) => ({ row: `row-${message_id}`, message_id })),
    ],
    receipt_states: [
      [key, "reserved"],
      ...later.map((attempt): [string, "confirmed"] => [attempt, "confirmed"]),
    ],
  })
  await expect(
    state.settleNativeWrite(key, async () => {
      expect(
        (await readUserTurnState(file)).receipt_states?.find(([attempt]) => attempt === key),
      ).toEqual([key, "written"])
      throw new Error("receipt failed")
    }),
  ).rejects.toThrow("receipt failed")
  await state.handle("newest#1")
  await state.confirmReceipt("newest#1")
  const resumed = receiptState(file, await readUserTurnState(file))
  expect(resumed.handled(key)).toBe(false)
  expect(resumed.messageOf("native-row")).toBeUndefined()
  expect(resumed.nativeWritten(key)).toBe(true)
  expect(resumed.receiptAttempts()).toEqual([key])
  let confirmations = 0
  await resumed.settleNativeWrite(key, async () => {
    confirmations++
  })
  await resumed.settleNativeWrite(key, async () => {
    confirmations++
  })
  const saved = receiptState(file, await readUserTurnState(file))
  expect(saved.receiptAttempts()).toEqual([])
  expect(confirmations).toBe(1)
})

test("native confirmation shares pending work, retries a failure and leaves legacy attempts alone", async () => {
  const file = userTurnStateFile(commandState(), "native-confirmation")
  const state = userTurnState(file, await readUserTurnState(file))
  const key = "native#1"
  await state.handle(key)
  const posting = Promise.withResolvers<void>()
  let confirmations = 0
  const first = state.settleNativeWrite(key, async () => {
    confirmations++
    await posting.promise
    throw new Error("receipt failed")
  })
  const again = state.settleNativeWrite(key, async () => {
    throw new Error("a concurrent confirmation posted twice")
  })
  expect(again).toBe(first)
  posting.resolve()
  await expect(first).rejects.toThrow("receipt failed")
  expect(state.receiptAttempts()).toEqual([key])
  await state.settleNativeWrite(key, async () => {
    confirmations++
  })
  expect(confirmations).toBe(2)
  const restored = userTurnState(file, await readUserTurnState(file))
  await restored.settleNativeWrite(key, async () => {
    throw new Error("a successful confirmation posted after restart")
  })
  await restored.handle("legacy#1")
  await restored.retireReservation("legacy#1")
  await restored.settleNativeWrite("legacy#1", async () => {
    throw new Error("legacy metadata gained a native receipt")
  })
  expect(restored.nativeWritten("legacy#1")).toBe(false)
  expect(restored.receiptAttempts()).toEqual([])
})

test("a native observer records evidence before its owned receipt without confirming the reservation", async () => {
  const file = userTurnStateFile(commandState(), "native-observer")
  const state = userTurnState(file, await readUserTurnState(file))
  const key = "observed#1"
  await state.handle(key)
  const recorded = state.recordNativeWrite(key)
  expect(state.nativeWritten(key)).toBe(true)
  expect(state.receiptConfirmed(key)).toBe(false)
  await recorded
  const restored = userTurnState(file, await readUserTurnState(file))
  expect(restored.nativeWritten(key)).toBe(true)
  expect(restored.receiptAttempts()).toEqual([key])
  let posts = 0
  await state.settleNativeWrite(
    key,
    async () => {
      expect((await readUserTurnState(file)).receipt_states).toContainEqual([key, "written"])
      posts++
    },
    recorded,
  )
  expect(posts).toBe(1)
  expect((await readUserTurnState(file)).receipt_states).toContainEqual([key, "confirmed"])
  await state.recordNativeWrite(key)
  await state.recordNativeWrite("legacy#1")
  expect(state.receiptConfirmed(key)).toBe(true)
  expect(state.nativeWritten("legacy#1")).toBe(false)
})

// A reservation handled on a Legion bridge that takes receipts records its native write as any
// other, and its receipt waits for the bridge's durable take: across a restart the file tells a
// write whose take is pending, a refusal of its line among them, from one whose take came. A file
// that names no such reservation, as one written beside a bridge that takes no receipts, posts its
// written reservation's receipt at once.
test("a native write handled awaiting the bridge's take is recorded and posts its receipt only once the take is, across a restart too", async () => {
  const file = userTurnStateFile(commandState(), "native-take")
  const state = receiptState(file, await readUserTurnState(file))
  const posted: string[] = []
  const receipt = (key: string) => async () => {
    posted.push(key)
  }
  await state.handleAwaitingTake("pending#1")
  await state.handleAwaitingTake("taken#1")
  expect(state.takePending("pending#1")).toBe(true)
  await state.settleNativeWrite("pending#1", receipt("pending#1"))
  await state.recordNativeWrite("taken#1")
  await state.confirmTake("taken#1")
  expect(posted).toEqual([])
  expect(state.nativeWritten("pending#1")).toBe(true)
  expect((await readUserTurnState(file)).receipt_states).toEqual([
    ["pending#1", "written"],
    ["taken#1", "written"],
  ])

  const restarted = receiptState(file, await readUserTurnState(file))
  restarted.leaveRowSyncToBridge()
  expect(restarted.takePending("pending#1")).toBe(true)
  expect(restarted.takePending("taken#1")).toBe(false)
  await restarted.settleNativeWrite("pending#1", receipt("pending#1"))
  await restarted.settleNativeWrite("taken#1", receipt("taken#1"))
  expect(posted).toEqual(["taken#1"])
  await restarted.confirmTake("pending#1")
  await restarted.settleNativeWrite("pending#1", receipt("pending#1"))
  expect(posted).toEqual(["taken#1", "pending#1"])
  expect(restarted.receiptAttempts()).toEqual([])

  const earlier = receiptState(userTurnStateFile(commandState(), "native-take-earlier"), {
    handled: ["earlier#1"],
    commands: [],
    rows: [],
    receipt_states: [["earlier#1", "written"]],
  })
  expect(earlier.takePending("earlier#1")).toBe(false)
  await earlier.settleNativeWrite("earlier#1", receipt("earlier#1"))
  expect(posted).toEqual(["taken#1", "pending#1", "earlier#1"])
})

test("an observer record that cannot persist posts no receipt and a later owned settlement retries it", async () => {
  const directory = commandState()
  const file = userTurnStateFile(directory, "native-observer-retry")
  const blocker = join(directory, "turns")
  const key = "observed#1"
  const state = receiptState(file, {
    handled: [key],
    commands: [],
    rows: [],
    receipt_states: [[key, "reserved"]],
  })
  await writeFile(blocker, "")
  const recorded = state.recordNativeWrite(key)
  expect(state.nativeWritten(key)).toBe(true)
  await expect(recorded).rejects.toThrow()
  let posts = 0
  await expect(
    state.settleNativeWrite(
      key,
      async () => {
        posts++
      },
      recorded,
    ),
  ).rejects.toThrow()
  expect(posts).toBe(0)
  expect(state.receiptAttempts()).toEqual([key])
  await rm(blocker)
  await state.settleNativeWrite(key, async () => {
    expect((await readUserTurnState(file)).receipt_states).toContainEqual([key, "written"])
    posts++
  })
  expect(posts).toBe(1)
  expect(receiptState(file, await readUserTurnState(file)).receiptConfirmed(key)).toBe(true)
})

/** A session file holding one reserved attempt, `key`, as a frame of it left it. */
const reservedAttempt = (key: string) => ({
  handled: [key],
  commands: [],
  rows: [],
  receipt_states: [[key, "reserved"]] as [string, "reserved"][],
})

/** A turn file holding two restored plain reservations, one of a message the bridge wrote and
 *  one of a message it did not, beside a reserved command and a reserved withdrawal, which
 *  native evidence never settles. */
const restoredWithCommandAndWithdrawal = {
  handled: ["written-message#1", "absent-message#1", "command#1", "withdrawn#1"],
  commands: [["command#1", "queued"]] as [string, "queued"][],
  rows: [],
  receipt_states: [
    ["written-message#1", "reserved"],
    ["absent-message#1", "reserved"],
    ["command#1", "reserved"],
    ["withdrawn#1", "reserved"],
  ] as [string, "reserved"][],
  withdrawn: [["withdrawn#1", ""]] as [string, string][],
}

// The restore's read of the transcript failed, which proves neither way: only the restored plain
// reservations wait, unknown. A read made again that fails changes nothing. The next that succeeds
// is shared by the reads that overlap it, counts the written message's reservation written and the
// other one unwritten, and leaves no read owed.
test("a failed restore read leaves only restored plain reservations unknown until a later read succeeds, and overlapping reads share it", async () => {
  const file = userTurnStateFile(commandState(), "unread-native")
  let reads = 0
  let failing = true
  const rows = Promise.withResolvers<ReadonlySet<string>>()
  const state = userTurnState(file, restoredWithCommandAndWithdrawal, undefined, {
    read: async () => {
      reads++
      if (failing) throw new Error("the transcript could not be read")
      return await rows.promise
    },
  })
  let reading: Promise<void> | undefined
  try {
    expect(state.nativeUnknown("written-message#1")).toBe(true)
    expect(state.nativeUnknown("absent-message#1")).toBe(true)
    expect(state.nativeUnknown("command#1")).toBe(false)
    expect(state.nativeUnknown("withdrawn#1")).toBe(false)
    await expect(state.readNativeWrites()).rejects.toThrow("the transcript could not be read")
    expect(state.nativeUnknown("written-message#1")).toBe(true)
    expect(state.nativeWritten("written-message#1")).toBe(false)

    failing = false
    reading = state.readNativeWrites()
    expect(state.readNativeWrites()).toBe(reading)
    rows.resolve(new Set([FIRST_ATTEMPT_ROW["written-message"]]))
    await reading
    expect(reads).toBe(2)
    expect(state.nativeUnknown("written-message#1")).toBe(false)
    expect(state.nativeWritten("written-message#1")).toBe(true)
    expect(state.nativeUnknown("absent-message#1")).toBe(false)
    expect(state.nativeWritten("absent-message#1")).toBe(false)
    expect(state.readNativeWrites()).toBeUndefined()
    // The row's evidence stays in memory; the next file write keeps the saved reservation.
    await state.handle("other#1")
    expect((await readUserTurnState(file)).receipt_states).toContainEqual([
      "written-message#1",
      "reserved",
    ])
  } finally {
    rows.resolve(new Set())
    await reading
  }
})

// A restored reservation's own row is its write, so a read of the transcript and a live append
// count it alike, whether a Stop withdrew it or not: the state reads the Send written, the test
// its write receipt posts on, and its drain names the take once. Shown in both kinds of session,
// on a reservation whose restore read failed, so that both a later read and a live append can find
// its row after the Stop. Controls: the drain's withdrawal filter restored beside a bridge that
// takes receipts (`receipt-drain-drops-withdrawn-take`), and a live row of a withdrawn reservation
// that counts nothing (`live-row-skips-withdrawn`).
test.each([
  ["a receipt state", "by a later read", "receipt", "read"],
  ["a receipt state", "live", "receipt", "live"],
  ["a record state", "by a later read", "record", "read"],
  ["a record state", "live", "record", "live"],
] as const)(
  "%s's drain names the take of a restored reservation a Stop withdrew whose own row is seen %s",
  async (_kind, _how, kind, how) => {
    const key = "written-message#1"
    let failing = true
    const make = kind === "receipt" ? receiptState : userTurnState
    const state = make(
      userTurnStateFile(commandState(), `${kind}-withdrawn-take-${how}`),
      {
        handled: [key],
        commands: [],
        rows: [],
        receipt_states: [[key, "reserved"]],
      },
      undefined,
      {
        read: async () => {
          if (failing) throw new Error("the transcript could not be read")
          return new Set([FIRST_ATTEMPT_ROW["written-message"]])
        },
      },
    )
    await expect(state.readNativeWrites()).rejects.toThrow("the transcript could not be read")
    await state.withdraw(key, "stopped")
    failing = false
    if (how === "live") state.nativeRow(FIRST_ATTEMPT_ROW["written-message"])
    else await state.readNativeWrites()
    expect(state.withdrawal(key)).toBe("stopped")
    expect(state.nativeWritten(key)).toBe(true)
    expect(state.newWrittenEvidence()).toEqual([key])
    expect(state.newWrittenEvidence()).toEqual([])
  },
)

// A row under a message's tag alone is no Send's own row: beside a bridge that takes receipts it
// marks a restored reservation of the message unknown, which a later Stop leaves alone. A
// reservation a Stop withdrew is never marked unknown (`mayMarkUnknown`), so a tag row leaves it
// known, read or live: no frame of it waits on Dispatch's thread, and no Stop reads it as left
// unknown by a tag. Control: a read that marks a withdrawn reservation unknown by a tag row
// (`read-tag-row-marks-withdrawn`).
test.each([
  ["by a later read", "read"],
  ["live", "live"],
] as const)(
  "a receipt state leaves a restored reservation a Stop withdrew known when a row under its message's tag alone is seen %s",
  async (_how, how) => {
    const key = "held#1"
    let failing = true
    const state = receiptState(
      userTurnStateFile(commandState(), `receipt-withdrawn-tag-${how}`),
      {
        handled: [key],
        commands: [],
        rows: [],
        receipt_states: [[key, "reserved"]],
      },
      undefined,
      {
        read: async () => {
          if (failing) throw new Error("the transcript could not be read")
          return new Set([inboxUserUUID("held")])
        },
      },
    )
    await expect(state.readNativeWrites()).rejects.toThrow("the transcript could not be read")
    await state.withdraw(key, "stopped")
    failing = false
    if (how === "live") state.nativeRow(inboxUserUUID("held"))
    else await state.readNativeWrites()
    expect(state.withdrawal(key)).toBe("stopped")
    expect(state.legacyUnknown(key)).toBe(false)
  },
)

// A user row Claude Code appends under a restored reservation's own row id counts that
// reservation written at once, also one whose write the failed restore read left unknown, and
// leaves a withdrawn attempt and an unrelated row alone.
test("a live user row under a restored reservation's own row id counts it written at once, and leaves a withdrawal alone", () => {
  const state = userTurnState(
    userTurnStateFile(commandState(), "live-native"),
    restoredWithCommandAndWithdrawal,
    undefined,
    {
      read: async () => {
        throw new Error("the transcript could not be read")
      },
    },
  )
  state.nativeRow(FIRST_ATTEMPT_ROW["another-message"])
  expect(state.nativeUnknown("written-message#1")).toBe(true)
  state.nativeRow(FIRST_ATTEMPT_ROW["written-message"])
  expect(state.nativeWritten("written-message#1")).toBe(true)
  expect(state.nativeUnknown("written-message#1")).toBe(false)
  expect(state.nativeUnknown("absent-message#1")).toBe(true)
  state.nativeRow(FIRST_ATTEMPT_ROW.withdrawn)
  expect(state.nativeWritten("withdrawn#1")).toBe(false)
})

// A row an earlier release wrote names the message alone, so it can be another attempt's, a
// retry's card included: read at the restore or appended live, it counts no attempt written and
// leaves each reserved attempt of the message unknown, which no later read settles. Only
// Dispatch's word that the message holds this one attempt makes it this attempt's write, and the
// attempt's own row settles it at once.
test("a row under a message's tag alone counts no restored attempt written and leaves each unknown until Dispatch's thread or its own row settles it", async () => {
  const restored = {
    handled: ["held#1", "held#2", "live#1", "own#1"],
    commands: [],
    rows: [],
    receipt_states: [
      ["held#1", "reserved"],
      ["held#2", "reserved"],
      ["live#1", "reserved"],
      ["own#1", "reserved"],
    ] as [string, "reserved"][],
  }
  const file = userTurnStateFile(commandState(), "legacy-native")
  const state = receiptState(
    file,
    restored,
    undefined,
    new Set([inboxUserUUID("held"), inboxUserUUID("own")]),
  )
  for (const key of ["held#1", "held#2", "own#1"]) {
    expect(state.nativeWritten(key)).toBe(false)
    expect(state.legacyUnknown(key)).toBe(true)
    expect(state.nativeUnknown(key)).toBe(true)
  }
  expect(state.readNativeWrites()).toBeUndefined()
  expect(state.nativeUnknown("live#1")).toBe(false)
  state.nativeRow(inboxUserUUID("live"))
  expect(state.nativeWritten("live#1")).toBe(false)
  expect(state.legacyUnknown("live#1")).toBe(true)
  state.nativeRow(FIRST_ATTEMPT_ROW.own)
  expect(state.nativeWritten("own#1")).toBe(true)
  expect(state.nativeUnknown("own#1")).toBe(false)
  state.acceptLegacyRow("held#1")
  expect(state.nativeWritten("held#1")).toBe(true)
  expect(state.nativeUnknown("held#1")).toBe(false)
  expect(state.legacyUnknown("held#2")).toBe(true)
  // The evidence stays in memory: the file still holds each reservation as it was.
  await state.handle("other#1")
  expect((await readUserTurnState(file)).receipt_states).toContainEqual(["held#1", "reserved"])
})

// An attempt above `ATTEMPT_MAX`, which a forged frame can name and Dispatch never stores, has no
// row id of its own (`inboxAttemptUUID` refuses it). A file holding its reservation still
// restores: the reservation is no native candidate, so it waits on no read of the transcript and
// stays reserved for recovery, while a candidate beside it is settled by the read.
test("a restored reservation of an attempt past what a row id holds restores as no native candidate and stays reserved for recovery", async () => {
  const unnamed = "past-row-ids#2147483648"
  const file = userTurnStateFile(commandState(), "attempt-past-row-ids")
  await mkdir(dirname(file), { recursive: true })
  await writeFile(
    file,
    `${JSON.stringify({
      handled: [unnamed, "written-message#1"],
      commands: [],
      rows: [],
      receipt_states: [
        [unnamed, "reserved"],
        ["written-message#1", "reserved"],
      ],
    })}\n`,
  )
  const restored = await readUserTurnState(file)
  const state = userTurnState(file, restored, undefined, {
    read: async () => new Set([FIRST_ATTEMPT_ROW["written-message"]]),
  })
  expect(restoredNativeCandidates(restored)).toEqual([
    { key: "written-message#1", messageId: "written-message", attempt: 1 },
  ])
  expect(state.nativeUnknown(unnamed)).toBe(false)
  expect(state.nativeUnknown("written-message#1")).toBe(true)
  await state.readNativeWrites()
  expect(state.nativeWritten("written-message#1")).toBe(true)
  expect(state.nativeWritten(unnamed)).toBe(false)
  expect(state.canRecover(unnamed)).toBe(true)
  expect(state.receiptAttempts()).toContain(unnamed)
})

// A guarded bridge's hold of an attempt's line proves no write, written or still waiting: the
// attempt is unknown, and Dispatch's word that the message holds that one attempt does not make it
// written. A row of the message's tag that Claude Code then appends is message-scoped evidence,
// which that word settles; so is a bridge's answer taken to a line under the tag alone.
test("a guarded bridge's hold leaves an attempt unknown that no thread settles until a row of its message's tag appears, and a taken answer under the tag is message-scoped evidence", async () => {
  const state = receiptState(userTurnStateFile(commandState(), "legacy-conflict"), {
    handled: [],
    commands: [],
    rows: [],
  })
  await state.handle("held#1")
  await state.handle("answered#1")
  expect(state.nativeUnknown("held#1")).toBe(false)
  state.legacyConflict("held#1")
  expect(state.nativeUnknown("held#1")).toBe(true)
  expect(state.writeUnknown("held#1")).toBe(true)
  expect(state.legacyUnknown("held#1")).toBe(false)
  state.acceptLegacyRow("held#1")
  expect(state.nativeWritten("held#1")).toBe(false)
  expect(state.writeUnknown("held#1")).toBe(true)
  state.nativeRow(inboxUserUUID("held"))
  expect(state.legacyUnknown("held#1")).toBe(true)
  state.acceptLegacyRow("held#1")
  expect(state.nativeWritten("held#1")).toBe(true)
  expect(state.nativeUnknown("held#1")).toBe(false)
  state.legacyAnswer("answered#1")
  expect(state.legacyUnknown("answered#1")).toBe(true)
  expect(state.nativeWritten("answered#1")).toBe(false)
  state.acceptLegacyRow("answered#1")
  expect(state.nativeWritten("answered#1")).toBe(true)
})

/** The restore's read of Claude Code's transcript, which failed: a later read finds `rows`. */
const unreadTranscript = (rows: readonly string[] = []) => ({
  read: async (): Promise<ReadonlySet<string>> => new Set(rows),
})

// The Stop cannot tell which attempt owned the bridge's line. Save that uncertainty until the
// attempt settles, so a restart cannot treat a transcript miss as permission to hand it over.
test("a Stop saves its unknown mark until confirmation or retirement", async () => {
  const file = userTurnStateFile(commandState(), "stop-left-unknown")
  const keys = ["own#1", "another-message#1"]
  const state = userTurnState(
    file,
    {
      handled: keys,
      commands: [],
      rows: [],
      receipt_states: keys.map((key): [string, "reserved"] => [key, "reserved"]),
    },
    undefined,
    unreadTranscript(),
  )
  for (const key of keys) {
    expect(state.transcriptUnread(key)).toBe(true)
    await state.stopLeftUnknown(key)
    expect(state.writeUnknown(key)).toBe(true)
  }
  expect((await readUserTurnState(file)).unknown_writes).toEqual(keys)
  await state.confirmReceipt("own#1")
  expect((await readUserTurnState(file)).unknown_writes).toEqual(["another-message#1"])
  await actOnAttempt("another-message#1", () => state.retireReservation("another-message#1"))
  expect((await readUserTurnState(file)).unknown_writes).toBeUndefined()
})

/** Reads a saved unknown mark through the schema, as a restart does. */
async function restoreStopLeftUnknown(file: string, keys: readonly string[]) {
  await mkdir(dirname(file), { recursive: true })
  await writeFile(
    file,
    `${JSON.stringify({
      handled: keys,
      commands: [],
      rows: [],
      receipt_states: keys.map((key) => [key, "reserved"]),
      unknown_writes: keys,
    })}\n`,
  )
  return await readUserTurnState(file)
}

// Restore the mark before applying transcript rows. An attempt's own row still proves its write and
// drops the mark, but a transcript miss cannot clear the Stop's uncertainty, on restore or on a
// later read.
for (const restoreRead of ["succeeds", "fails"] as const) {
  test(`a saved Stop unknown mark survives a restore whose read ${restoreRead}`, async () => {
    const file = userTurnStateFile(commandState(), "stop-left-unknown-restore")
    const unseen = "absent-message#1"
    const own = "own#1"
    const restored = await restoreStopLeftUnknown(file, [unseen, own])
    const rows = [FIRST_ATTEMPT_ROW.own]
    const state = receiptState(
      file,
      restored,
      undefined,
      restoreRead === "fails" ? unreadTranscript(rows) : new Set(rows),
    )
    if (restoreRead === "fails") {
      for (const key of [unseen, own]) {
        expect(state.transcriptUnread(key)).toBe(true)
        expect(state.writeUnknown(key)).toBe(true)
      }
      await state.readNativeWrites()
    }
    expect(state.transcriptUnread(unseen)).toBe(false)
    expect(state.writeUnknown(unseen)).toBe(true)
    expect(state.nativeUnknown(unseen)).toBe(true)
    expect(state.nativeWritten(unseen)).toBe(false)
    expect(state.nativeWritten(own)).toBe(true)
    expect(state.nativeUnknown(own)).toBe(false)
    expect(state.leftUnknownByStop(unseen)).toBe(true)
    expect(state.leftUnknownByStop(own)).toBe(false)
    // The own row's evidence stays in memory, as every restored row's does, and the next restart's
    // read finds the row again; the mark goes with it, so the file keeps the unseen one's alone.
    await state.handle("other#1")
    expect((await readUserTurnState(file)).unknown_writes).toEqual([unseen])
  })
}

// A Stop left an attempt unknown and saved the mark. The attempt's own row, from a later read of
// the transcript or appended live, counts it written and drops the mark, so the next save leaves
// the mark out. A restart whose read then fails waits for a later read, as for any restored Send,
// rather than holding the mark that would make recovery answer a Send Claude Code wrote with the
// error that its write cannot be told.
for (const found of ["a later read", "a live row"] as const) {
  test(`a Stop's saved unknown mark goes with the attempt's own row from ${found}, so a restart whose read fails holds no mark`, async () => {
    const live = found === "a live row"
    const file = userTurnStateFile(
      commandState(),
      `stop-left-unknown-own-row-${live ? "live" : "read"}`,
    )
    const own = "own#1"
    const state = receiptState(
      file,
      await restoreStopLeftUnknown(file, [own]),
      undefined,
      unreadTranscript(live ? [] : [FIRST_ATTEMPT_ROW.own]),
    )
    expect(state.leftUnknownByStop(own)).toBe(true)
    if (live) state.nativeRow(FIRST_ATTEMPT_ROW.own)
    else await state.readNativeWrites()
    expect(state.nativeWritten(own)).toBe(true)
    expect(state.leftUnknownByStop(own)).toBe(false)
    await state.handle("other#1")
    const saved = await readUserTurnState(file)
    expect(saved.receipt_states).toContainEqual([own, "reserved"])
    expect(saved.unknown_writes).toBeUndefined()
    const restarted = receiptState(file, saved, undefined, unreadTranscript())
    expect(restarted.transcriptUnread(own)).toBe(true)
    expect(restarted.leftUnknownByStop(own)).toBe(false)
    expect(restarted.writeUnknown(own)).toBe(false)
  })
}

// A Stop's mark says only that the line the bridge withdrew may be another attempt's: it is no
// evidence that Claude Code wrote this one. Dispatch's thread holding this one attempt makes a row
// or answer under the message's tag its write, so with none seen the thread proves nothing, and the
// attempt stays unknown for recovery's error. A row under the tag that Claude Code appends, or a
// bridge's answer under it, is such evidence, which the thread then settles.
test("a Stop's unknown mark alone is no write that Dispatch's thread proves, and a row or answer under the message's tag beside it is", async () => {
  const file = userTurnStateFile(commandState(), "stop-left-unknown-thread")
  const keys = ["own#1", "another-message#1"]
  const state = receiptState(
    file,
    {
      handled: keys,
      commands: [],
      rows: [],
      receipt_states: keys.map((key): [string, "reserved"] => [key, "reserved"]),
    },
    undefined,
    unreadTranscript(),
  )
  for (const key of keys) {
    await state.stopLeftUnknown(key)
    expect(state.legacyUnknown(key)).toBe(true)
    expect(state.acceptLegacyRow(key)).toBe(false)
    expect(state.nativeWritten(key)).toBe(false)
    expect(state.writeUnknown(key)).toBe(true)
    expect(state.leftUnknownByStop(key)).toBe(true)
  }
  state.nativeRow(inboxUserUUID("own"))
  state.legacyAnswer("another-message#1")
  for (const key of keys) {
    expect(state.acceptLegacyRow(key)).toBe(true)
    expect(state.nativeWritten(key)).toBe(true)
    expect(state.writeUnknown(key)).toBe(false)
    expect(state.leftUnknownByStop(key)).toBe(false)
  }
  await state.handle("other#1")
  expect((await readUserTurnState(file)).unknown_writes).toBeUndefined()
})

// Unknown marks cannot override a withdrawal or positive write evidence.
test("a Stop leaves withdrawn and written attempts unmarked", async () => {
  const file = userTurnStateFile(commandState(), "stop-left-unknown-settled")
  const state = receiptState(
    file,
    restoredWithCommandAndWithdrawal,
    undefined,
    new Set([FIRST_ATTEMPT_ROW["written-message"]]),
  )
  await state.handle("recorded#1")
  await state.recordNativeWrite("recorded#1")
  const before = await readFile(file, "utf8")
  for (const key of ["withdrawn#1", "written-message#1", "recorded#1"]) {
    await state.stopLeftUnknown(key)
    expect(state.writeUnknown(key)).toBe(false)
  }
  expect(state.withdrawal("withdrawn#1")).toBe("")
  expect(state.nativeWritten("written-message#1")).toBe(true)
  expect(state.nativeWritten("recorded#1")).toBe(true)
  expect(await readFile(file, "utf8")).toBe(before)
  await state.handle("other#1")
  expect((await readUserTurnState(file)).unknown_writes).toBeUndefined()
})

test("unresolved command replies survive the settled-history bound", async () => {
  const file = userTurnStateFile(commandState(), "command-retention")
  const pending = Array.from({ length: HANDLED_ATTEMPTS_MAX + 1 }, (_, i) => `pending-${i}#1`)
  const state = userTurnState(file, {
    handled: [],
    commands: pending.map((key) => [key, "queued"]),
    rows: [],
  })
  await state.queueCommand("newest#1")
  await state.settleCommand("settled#1", async () => true)
  const resumed = userTurnState(file, await readUserTurnState(file))
  expect(resumed.unansweredCommands().map(([key]) => key)).toEqual([...pending, "newest#1"])
  expect(resumed.command("settled#1")).toBeUndefined()
})

test("a failed receipt-state write remains recoverable and retries persistence", async () => {
  const file = userTurnStateFile(commandState(), "failed-confirmation")
  const key = "message#1"
  const state = userTurnState(file, await readUserTurnState(file))
  await state.handle(key)
  await rm(file)
  await mkdir(file)
  await expect(state.confirmReceipt(key)).rejects.toThrow()
  expect(state.receiptAttempts()).toEqual([key])
  await rm(file, { recursive: true })
  await state.confirmReceipt(key)
  expect(userTurnState(file, await readUserTurnState(file)).receiptAttempts()).toEqual([])
})

/** Blocks state saves during the check, then restores the file, even when the check fails. */
async function withBlockedStateFile(
  file: string,
  check: (backup: string) => Promise<void>,
): Promise<void> {
  const backup = `${file}.saved`
  await rename(file, backup)
  try {
    await mkdir(file)
    await check(backup)
  } finally {
    await rm(file, { recursive: true })
    await rename(backup, file)
  }
}

/** A turn state where records are kept, restored from `restored` on `file` and timed by `now`,
 *  with the lines its `warn` says, which tell that a save of a Stop's records failed. */
function warnedState(file: string, restored: UserTurnStateFile, now?: () => number) {
  const warnings: string[] = []
  const state = userTurnState(file, restored, now, undefined, undefined, {
    warn: (text) => warnings.push(text),
  })
  return { state, warnings }
}

for (const lifecycle of ["reserved", "written", "confirmed"] as const) {
  test(`failed reservation retirement restores the ${lifecycle} state until deletion persists`, async () => {
    const file = userTurnStateFile(commandState(), `failed-retirement-${lifecycle}`)
    const key = "message#1"
    const state = userTurnState(file, await readUserTurnState(file))
    await state.handle(key)
    if (lifecycle === "written") await state.recordNativeWrite(key)
    if (lifecycle === "confirmed") await state.confirmReceipt(key)
    await withBlockedStateFile(file, async (backup) => {
      await expect(actOnAttempt(key, () => state.retireReservation(key))).rejects.toThrow()
      expect(state.canRecover(key)).toBe(lifecycle !== "confirmed")
      expect(state.nativeWritten(key)).toBe(lifecycle === "written")
      expect(state.receiptConfirmed(key)).toBe(lifecycle === "confirmed")
      expect((await readUserTurnState(backup)).receipt_states).toEqual([[key, lifecycle]])
    })
    await actOnAttempt(key, () => state.retireReservation(key))
    expect(state.canRecover(key)).toBe(false)
    expect(state.nativeWritten(key)).toBe(false)
    expect(state.receiptConfirmed(key)).toBe(false)
    expect(userTurnState(file, await readUserTurnState(file)).receiptAttempts()).toEqual([])
    expect((await readUserTurnState(file)).receipt_states).toBeUndefined()
  })
}

// A retirement whose save fails puts its reservation back with the late reason its first accept
// stated and its owed handoff, so the accept a retry makes states that reason, also after a restart.
test("a retirement whose save fails keeps its reservation's late-accept reason and owed handoff, in memory and in the next save", async () => {
  const file = userTurnStateFile(commandState(), "failed-retirement-late-accept")
  const key = "message#1"
  const state = userTurnState(file, await readUserTurnState(file))
  await state.handle(key, "before_receipts")
  await state.oweHandoff(key)
  await withBlockedStateFile(file, async () => {
    await expect(actOnAttempt(key, () => state.retireReservation(key))).rejects.toThrow()
  })
  expect([state.lateAccept(key), state.handoffOwed(key)]).toEqual(["before_receipts", true])
  await state.delivered("later-row", "later-message", "identity")
  const restarted = userTurnState(file, await readUserTurnState(file))
  expect([restarted.lateAccept(key), restarted.handoffOwed(key)]).toEqual(["before_receipts", true])
})

// It puts back the reservation's wait for the Legion bridge's take too, so the native write of the
// reservation that stands again posts no receipt before that take.
test("a retirement whose save fails keeps its reservation's wait for the bridge's take, so its native write posts no receipt before the take", async () => {
  const file = userTurnStateFile(commandState(), "failed-retirement-take-pending")
  const key = "message#1"
  const state = receiptState(file, await readUserTurnState(file))
  await state.handleAwaitingTake(key)
  await withBlockedStateFile(file, async () => {
    await expect(actOnAttempt(key, () => state.retireReservation(key))).rejects.toThrow()
  })
  let receipts = 0
  await state.settleNativeWrite(key, async () => {
    receipts += 1
  })
  expect([state.takePending(key), receipts, state.nativeWritten(key)]).toEqual([true, 0, true])
})

// A started command whose confirmation cannot be written stays started, with its reservation
// held, in memory and in the file: a later start does not run it again, a later write saves no
// answered reply and no confirmed reservation, and a restart still owes the reply. The
// confirmation made again once the file can be written is on disk as any other.
test("a failed command confirmation keeps the started command and its reservation until the confirmation persists", async () => {
  const file = userTurnStateFile(commandState(), "failed-command-confirmation")
  const key = "command#1"
  const state = userTurnState(file, await readUserTurnState(file))
  await state.handle(key)
  await state.queueCommand(key)
  let handoffs = 0
  const handoff = (): void => {
    handoffs++
  }
  await state.startCommand(key, () => true, handoff)
  await withBlockedStateFile(file, async (backup) => {
    await expect(actOnAttempt(key, () => state.confirmCommand(key))).rejects.toThrow()
    expect(state.command(key)).toBe("started")
    expect(state.canRecover(key)).toBe(true)
    expect(state.receiptConfirmed(key)).toBe(false)
    const saved = await readUserTurnState(backup)
    expect(saved.commands).toEqual([[key, "started"]])
    expect(saved.receipt_states).toEqual([[key, "reserved"]])
  })
  await state.startCommand(key, () => true, handoff)
  expect(handoffs).toBe(1)
  await state.handle("later#1")
  const restarted = userTurnState(file, await readUserTurnState(file))
  expect(restarted.unansweredCommands()).toEqual([[key, "interrupted"]])
  expect(restarted.receiptAttempts()).toEqual([key, "later#1"])
  await actOnAttempt(key, () => state.confirmCommand(key))
  const repaired = userTurnState(file, await readUserTurnState(file))
  expect(repaired.command(key)).toBe("answered")
  expect(repaired.unansweredCommands()).toEqual([])
  expect(repaired.receiptConfirmed(key)).toBe(true)
  expect(repaired.receiptAttempts()).toEqual(["later#1"])
})

// The earlier withdrawals are settled: Dispatch holds each attempt's outcome, so the bound drops
// the oldest of them. A withdrawal still owed its refusal is never one the bound drops.
test("a Stop's withdrawal outlives a restart, keeps the newest attempts, and a file without it holds none", async () => {
  const file = userTurnStateFile(commandState(), "withdrawn")
  const earlier = Array.from({ length: HANDLED_ATTEMPTS_MAX }, (_, index): [string, string] => [
    `earlier-${index}#1`,
    "",
  ])
  const state = userTurnState(file, {
    handled: [],
    commands: [],
    rows: [],
    receipt_states: earlier.map(([key]): [string, "confirmed"] => [key, "confirmed"]),
    withdrawn: earlier,
  })
  await state.withdraw("stopped#1", "withdrawn by a stop of turn t1")
  const saved = await readUserTurnState(file)
  expect(saved.withdrawn).toHaveLength(HANDLED_ATTEMPTS_MAX)
  const resumed = userTurnState(file, saved)
  expect(resumed.withdrawal("stopped#1")).toBe("withdrawn by a stop of turn t1")
  expect(resumed.withdrawal("earlier-1#1")).toBe("")
  expect(resumed.withdrawal("earlier-0#1")).toBeUndefined()
  // A file an earlier build wrote names no withdrawal, and reads as none.
  await writeFile(file, `${JSON.stringify({ handled: ["stopped#1"], commands: [], rows: [] })}\n`)
  expect(userTurnState(file, await readUserTurnState(file)).withdrawal("stopped#1")).toBeUndefined()
})

// A withdrawal stays while its attempt's reservation is held, however many withdrawals come after
// it: a frame of that attempt can still come back, also after a restart, and must answer the
// withdrawal again. Once the attempt is settled, its withdrawal is history the bound drops,
// oldest first, as it drops the later withdrawals, whose attempts are settled from the start.
test("a withdrawal whose reservation is still held outlives a thousand later withdrawals, also after a restart", async () => {
  const file = userTurnStateFile(commandState(), "withdrawn-held")
  const later = Array.from({ length: HANDLED_ATTEMPTS_MAX - 1 }, (_, index): [string, string] => [
    `later-${index}#1`,
    "",
  ])
  const state = userTurnState(file, {
    handled: ["held#1"],
    commands: [],
    rows: [],
    receipt_states: [
      ["held#1", "reserved"],
      ...later.map(([key]): [string, "confirmed"] => [key, "confirmed"]),
    ],
    withdrawn: [["held#1", ""], ...later],
  })
  // The thousandth later withdrawal takes the record past its bound.
  await state.withdraw("newest#1", "withdrawn by a stop of turn t9")
  const saved = await readUserTurnState(file)
  expect(saved.withdrawn).toHaveLength(HANDLED_ATTEMPTS_MAX)
  const resumed = userTurnState(file, saved)
  expect(resumed.withdrawal("held#1")).toBe("")
  expect(resumed.withdrawal("later-0#1")).toBeUndefined()
  expect(resumed.withdrawal("later-1#1")).toBe("")
  expect(resumed.withdrawal("newest#1")).toBe("withdrawn by a stop of turn t9")
  // Settled, the held attempt's withdrawal is the oldest history, and the next withdrawal drops it.
  await resumed.confirmReceipt("held#1")
  await resumed.withdraw("after-settling#1", "")
  const settled = userTurnState(file, await readUserTurnState(file))
  expect(settled.withdrawal("held#1")).toBeUndefined()
  expect(settled.withdrawal("after-settling#1")).toBe("")
})

// The withdrawals a Stop makes before the session's file is written share that one save. A save
// that fails keeps each of them in memory, where every frame reads them, so no Send a Stop
// withdrew is written meanwhile, and goes again on the write queue until one lands; only then does
// each resolve. Controls: a failed save that takes the withdrawals back (`save-takes-back`); a save
// that does not go again (`save-once`).
test("the withdrawals made before a save share it, and a save that fails keeps each of them and goes again until one lands", async () => {
  const directory = commandState()
  const blocker = join(directory, "turns")
  const file = userTurnStateFile(directory, "withdrawn-unwritten")
  await writeFile(blocker, "")
  const { state, warnings } = warnedState(file, { handled: [], commands: [], rows: [] })
  const first = state.withdraw("first#1", "")
  const second = state.withdraw("second#1", "withdrawn by a stop of turn t1")
  expect(second).toBe(first)
  await until("the failed save", () => warnings.length > 0)
  expect(state.withdrawal("first#1")).toBe("")
  expect(state.withdrawal("second#1")).toBe("withdrawn by a stop of turn t1")
  await rm(blocker)
  await first
  expect((await readUserTurnState(file)).withdrawn).toEqual([
    ["first#1", ""],
    ["second#1", "withdrawn by a stop of turn t1"],
  ])
  expect(warnings).toHaveLength(1)
})

// A withdrawal no answer of its Stop names, read back from the file, which holds the times beside
// the pairs and none for it, is owed its answer at once. Made again while the file cannot be
// written, it stays as it was, reason and time, while its save goes again; so it is still owed at
// once, not a Stop's answer window later, also once that save lands and after a restart.
test("a withdrawal read back from the file and made again with a save that fails is still owed its answer at once, also once the save lands", async () => {
  const directory = commandState()
  const blocker = join(directory, "turns")
  const file = userTurnStateFile(directory, "withdrawn-again")
  const key = "again#1"
  const { state, warnings } = warnedState(
    file,
    { ...reservedAttempt(key), withdrawn: [[key, ""]], withdrawn_recorded_at: [] },
    () => 1_000_000,
  )
  expect(stopAnswerOwed(state.stopAnswerDue(key), state.now())).toBe(true)
  await writeFile(blocker, "")
  const replayed = state.withdraw(key, "")
  await until("the failed save", () => warnings.length > 0)
  expect(state.withdrawal(key)).toBe("")
  expect(stopAnswerOwed(state.stopAnswerDue(key), state.now())).toBe(true)
  await rm(blocker)
  await replayed
  const resumed = userTurnState(file, await readUserTurnState(file), () => 1_000_000)
  expect(stopAnswerOwed(resumed.stopAnswerDue(key), resumed.now())).toBe(true)
})

// A withdrawal is saved with when it was recorded, beside its pair, so a session that restarts
// inside the window of the Stop's answer that may name it still waits that window out: the answer
// may yet reach Dispatch.
test("a withdrawal's time outlives a restart beside its pair, so a restarted session waits out its Stop answer's window", async () => {
  let clock = 1_000_000
  const key = "timed#1"
  const file = userTurnStateFile(commandState(), "withdrawn-timed")
  const state = userTurnState(file, reservedAttempt(key), () => clock)
  await state.withdraw(key, "")
  const saved = await readUserTurnState(file)
  expect(saved.withdrawn).toEqual([[key, ""]])
  expect(saved.withdrawn_recorded_at).toEqual([[key, 1_000_000]])
  clock += 1_000
  const resumed = userTurnState(file, saved, () => clock)
  expect(resumed.stopAnswerDue(key)).toEqual({ owed: "after-window", recordedAt: 1_000_000 })
  expect(stopAnswerOwed(resumed.stopAnswerDue(key), resumed.now())).toBe(false)
  clock = 1_000_000 + STOP_ANSWER_WINDOW_MS
  expect(stopAnswerOwed(resumed.stopAnswerDue(key), resumed.now())).toBe(true)
})

for (const receipt of ["written", "confirmed"] as const) {
  test(`a ${receipt} row's withdrawal owes its Stop answer apart from its native write across a restart and a failed confirmation`, async () => {
    const key = "withdrawn-row#1"
    const file = userTurnStateFile(commandState(), `withdrawn-after-${receipt}`)
    const recordedAt = 1_000_000
    let now = recordedAt
    const state = userTurnState(
      file,
      { handled: [key], commands: [], rows: [], receipt_states: [[key, receipt]] },
      () => now,
    )
    await state.withdraw(key, "")
    now += 1_000
    const resumed = userTurnState(file, await readUserTurnState(file), () => now)
    expect(resumed.stopAnswerDue(key)).toEqual({ owed: "after-window", recordedAt })
    expect(stopAnswerOwed(resumed.stopAnswerDue(key), now)).toBe(false)
    now = recordedAt + STOP_ANSWER_WINDOW_MS
    expect(stopAnswerOwed(resumed.stopAnswerDue(key), now)).toBe(true)
    resumed.withdrawalUnnamed(key)
    await resumed.idle()
    expect(resumed.stopAnswerDue(key)).toEqual({ owed: "at-once" })
    await withBlockedStateFile(file, async () => {
      await expect(resumed.confirmRefusal(key)).rejects.toThrow()
      expect(resumed.stopAnswerDue(key)).toEqual({ owed: "at-once" })
      expect(resumed.nativeWritten(key)).toBe(receipt === "written")
      expect(resumed.receiptConfirmed(key)).toBe(receipt === "confirmed")
    })
    const retry = userTurnState(file, await readUserTurnState(file), () => now)
    expect(retry.stopAnswerDue(key)).toEqual({ owed: "at-once" })
    await retry.confirmRefusal(key)
    const saved = await readUserTurnState(file)
    expect(saved.receipt_states).toEqual([[key, receipt]])
    expect(saved.withdrawn_after_write).toBeUndefined()
    const answered = userTurnState(file, saved, () => now)
    expect(answered.stopAnswerDue(key)).toBeUndefined()
    expect(answered.nativeWritten(key)).toBe(receipt === "written")
    expect(answered.receiptConfirmed(key)).toBe(receipt === "confirmed")
  })
}

test("a confirmed row's unanswered withdrawal outlives the withdrawal bound until its Stop answer is saved", async () => {
  const key = "withdrawn-row#1"
  const file = userTurnStateFile(commandState(), "withdrawn-after-write-bound")
  const later = Array.from({ length: HANDLED_ATTEMPTS_MAX - 1 }, (_, index): [string, string] => [
    `later-${index}#1`,
    "",
  ])
  const state = userTurnState(file, {
    handled: [key],
    commands: [],
    rows: [],
    receipt_states: [
      [key, "confirmed"],
      ...later.map(([attempt]): [string, "confirmed"] => [attempt, "confirmed"]),
    ],
    withdrawn: [[key, ""], ...later],
    withdrawn_recorded_at: [],
    withdrawn_after_write: [key],
  })
  await state.withdraw("newest#1", "")
  const resumed = userTurnState(file, await readUserTurnState(file))
  expect(resumed.withdrawal(key)).toBe("")
  expect(resumed.stopAnswerDue(key)).toEqual({ owed: "at-once" })
  expect(resumed.withdrawal("later-0#1")).toBeUndefined()
  await resumed.confirmRefusal(key)
  await resumed.withdraw("after-answer#1", "")
  expect(userTurnState(file, await readUserTurnState(file)).withdrawal(key)).toBeUndefined()
})

/** Has every save of the turn file `file` fail until the answer is called: a directory takes the
 *  file's path, and no save renames a file over it. The file is not put back, so the save that
 *  lands then is all the file holds. */
async function refuseSaves(file: string): Promise<() => Promise<void>> {
  await rm(file, { force: true })
  await mkdir(file)
  return () => rm(file, { recursive: true })
}

// A Stop's withdrawal of a reserved attempt is on disk. The withdrawal is made again, and the
// attempt's native write is recorded before that save runs; then the save fails, and the write's
// own save with it. The withdrawal stays as it was while its save goes again, and the duty the
// write gave it stands: the Stop's answer is still owed apart from the receipt. The write itself
// is not recorded while the file does not hold it, and the next settle records it again. Once the
// file can be written, the saves keep the duty across a restart.
test("a replayed withdrawal whose save fails keeps the duty a native write recorded meanwhile gave it", async () => {
  const key = "replayed#1"
  const file = userTurnStateFile(commandState(), "withdrawn-replay-written")
  const recordedAt = 1_000_000
  let now = recordedAt
  const { state, warnings } = warnedState(file, reservedAttempt(key), () => now)
  await state.withdraw(key, "")
  expect(state.stopAnswerDue(key)).toEqual({ owed: "after-window", recordedAt })
  now += 1_000
  const allowSaves = await refuseSaves(file)
  const replayed = state.withdraw(key, "")
  await expect(state.recordNativeWrite(key)).rejects.toThrow()
  await until("the failed save", () => warnings.length > 0)
  expect(state.withdrawal(key)).toBe("")
  expect(state.nativeWritten(key)).toBe(false)
  expect(state.stopAnswerDue(key)).toEqual({ owed: "after-window", recordedAt })
  await allowSaves()
  await replayed
  await state.settleNativeWrite(key, async () => undefined)
  const saved = await readUserTurnState(file)
  expect(saved.withdrawn_after_write).toEqual([key])
  expect(saved.receipt_states).toEqual([[key, "confirmed"]])
  const resumed = userTurnState(file, saved, () => now)
  expect(resumed.receiptConfirmed(key)).toBe(true)
  expect(resumed.stopAnswerDue(key)).toEqual({ owed: "after-window", recordedAt })
})

// A Stop's withdrawal is on disk, timed and named. It is made again with another reason, and
// before that save runs the Stop's answer leaves it unnamed. The save fails, and the unnamed
// mark's save with it: the withdrawal keeps its first reason, as one made again does, and the
// unnamed mark stands, so the answer is still owed at once while the save goes again. The save
// that lands once the file can be written keeps both across a restart.
test("a replayed withdrawal whose save fails keeps its first reason and an unnamed mark made meanwhile, and the save that lands keeps both", async () => {
  const key = "replayed-unnamed#1"
  const file = userTurnStateFile(commandState(), "withdrawn-replay-unnamed")
  const recordedAt = 1_000_000
  const { state, warnings } = warnedState(file, reservedAttempt(key), () => recordedAt)
  await state.withdraw(key, "withdrawn by a stop of turn t1")
  expect(state.stopAnswerDue(key)).toEqual({ owed: "after-window", recordedAt })
  const allowSaves = await refuseSaves(file)
  const replayed = state.withdraw(key, "withdrawn by a stop of turn t2")
  state.withdrawalUnnamed(key)
  await until("the failed save", () => warnings.length > 0)
  expect(state.withdrawal(key)).toBe("withdrawn by a stop of turn t1")
  expect(state.stopAnswerDue(key)).toEqual({ owed: "at-once" })
  await allowSaves()
  await replayed
  const resumed = userTurnState(file, await readUserTurnState(file), () => recordedAt)
  expect(resumed.withdrawal(key)).toBe("withdrawn by a stop of turn t1")
  expect(resumed.stopAnswerDue(key)).toEqual({ owed: "at-once" })
})

// A withdrawal whose receipt is confirmed is made again, and before that save runs a later outcome
// takes the receipt out of the bounded history, and the settled withdrawal with it. Both saves
// fail. The withdrawal stays retired while the replay's save goes again, and the save that lands
// leaves it out of the file.
test("a replayed withdrawal whose save fails stays retired where settled history dropped it meanwhile", async () => {
  const key = "replayed-settled#1"
  const file = userTurnStateFile(commandState(), "withdrawn-replay-retired")
  const later = Array.from({ length: HANDLED_ATTEMPTS_MAX - 1 }, (_, i) => `later-${i}#1`)
  await mkdir(dirname(file), { recursive: true })
  await writeFile(
    file,
    `${JSON.stringify({
      handled: [key, ...later],
      commands: [],
      rows: [],
      receipt_states: [[key, "confirmed"], ...later.map((attempt) => [attempt, "confirmed"])],
      withdrawn: [[key, "withdrawn by a stop of turn t1"]],
      withdrawn_recorded_at: [],
    })}\n`,
  )
  const { state, warnings } = warnedState(file, await readUserTurnState(file))
  const allowSaves = await refuseSaves(file)
  const replayed = state.withdraw(key, "withdrawn by a stop of turn t2")
  await expect(state.confirmRefusal("newest#1")).rejects.toThrow()
  await until("the failed save", () => warnings.length > 0)
  expect(state.withdrawal(key)).toBeUndefined()
  expect(state.withdrawnAttempts()).toEqual([])
  await allowSaves()
  await replayed
  expect(userTurnState(file, await readUserTurnState(file)).withdrawal(key)).toBeUndefined()
})

// A Stop withdrew a reserved attempt long ago: the bounded handled history has since dropped the
// attempt's mark, though its reservation stays. Retiring that reservation gives the attempt its
// handled mark back, as only a handled attempt holds one: the withdrawal still guards its frames
// and reads as settled, owed nothing, also after a restart. A retirement whose save fails keeps
// the reservation and the withdrawal as they were, beside the true handled mark.
test("retiring the reservation of a withdrawn attempt whose handled mark aged out keeps its withdrawal settled, also after a failed save and a restart", async () => {
  const key = "aged#1"
  const file = userTurnStateFile(commandState(), "withdrawn-retired-aged")
  await mkdir(dirname(file), { recursive: true })
  await writeFile(
    file,
    `${JSON.stringify({
      handled: [],
      commands: [],
      rows: [],
      receipt_states: [[key, "reserved"]],
      withdrawn: [[key, ""]],
      withdrawn_recorded_at: [],
    })}\n`,
  )
  const state = userTurnState(file, await readUserTurnState(file))
  expect(state.handled(key)).toBe(false)
  expect(state.stopAnswerDue(key)).toEqual({ owed: "at-once" })
  await withBlockedStateFile(file, async (backup) => {
    await expect(actOnAttempt(key, () => state.retireReservation(key))).rejects.toThrow()
    expect(state.canRecover(key)).toBe(true)
    expect(state.withdrawal(key)).toBe("")
    expect(state.handled(key)).toBe(true)
    expect(state.stopAnswerDue(key)).toEqual({ owed: "at-once" })
    expect((await readUserTurnState(backup)).receipt_states).toEqual([[key, "reserved"]])
  })
  await actOnAttempt(key, () => state.retireReservation(key))
  const resumed = userTurnState(file, await readUserTurnState(file))
  expect(resumed.canRecover(key)).toBe(false)
  expect(resumed.receiptAttempts()).toEqual([])
  expect(resumed.withdrawal(key)).toBe("")
  expect(resumed.handled(key)).toBe(true)
  expect(resumed.stopAnswerDue(key)).toBeUndefined()
})

// A recovery settles the native write of a reserved attempt a Stop withdrew, with no record of
// the write before it (`settleNativeWrite` with no `recorded`). That write gives the withdrawal
// its duty apart from the receipt, saved with the confirmed receipt: a restart still owes the
// Stop's answer, a later confirmation of the receipt does not answer it, and the confirmed
// refusal does, leaving the receipt as it is.
test("a native write settled with no record before it gives a reserved attempt's withdrawal its duty, which only the confirmed refusal clears", async () => {
  const key = "settled-direct#1"
  const file = userTurnStateFile(commandState(), "withdrawn-settled-direct")
  const recordedAt = 1_000_000
  const state = userTurnState(file, reservedAttempt(key), () => recordedAt)
  await state.withdraw(key, "")
  let receipts = 0
  await state.settleNativeWrite(key, async () => {
    receipts++
  })
  expect(receipts).toBe(1)
  expect(state.receiptConfirmed(key)).toBe(true)
  const saved = await readUserTurnState(file)
  expect(saved.withdrawn_after_write).toEqual([key])
  expect(saved.receipt_states).toEqual([[key, "confirmed"]])
  const resumed = userTurnState(file, saved, () => recordedAt)
  expect(resumed.stopAnswerDue(key)).toEqual({ owed: "after-window", recordedAt })
  await resumed.confirmReceipt(key)
  expect(resumed.stopAnswerDue(key)).toEqual({ owed: "after-window", recordedAt })
  await resumed.confirmRefusal(key)
  const answered = await readUserTurnState(file)
  expect(answered.withdrawn_after_write).toBeUndefined()
  expect(answered.receipt_states).toEqual([[key, "confirmed"]])
  expect(userTurnState(file, answered, () => recordedAt).stopAnswerDue(key)).toBeUndefined()
})

// A Stop withdrew the frame of an attempt before its prepare, so the session neither reserved nor
// handled it, and the refusal it owes is not yet confirmed. However many settled withdrawals come
// after it, the bound never drops it, also across a restart; once its refusal is confirmed it is
// settled history the bound drops.
test("a withdrawal owed its refusal before any prepare outlives a thousand settled withdrawals, also after a restart, until its refusal is confirmed", async () => {
  const key = "unprepared#1"
  const file = userTurnStateFile(commandState(), "withdrawn-unprepared")
  const settled = Array.from({ length: HANDLED_ATTEMPTS_MAX + 1 }, (_, i) => `settled-${i}#1`)
  const state = userTurnState(file, {
    handled: [],
    commands: [],
    rows: [],
    receipt_states: settled.map((attempt): [string, "confirmed"] => [attempt, "confirmed"]),
    withdrawn: [[key, ""], ...settled.map((attempt): [string, string] => [attempt, ""])],
    withdrawn_recorded_at: [],
  })
  expect(state.stopAnswerDue(key)).toEqual({ owed: "at-once" })
  await state.withdraw("newest#1", "")
  const saved = await readUserTurnState(file)
  expect(saved.withdrawn).toHaveLength(HANDLED_ATTEMPTS_MAX)
  const resumed = userTurnState(file, saved)
  expect(resumed.withdrawal(key)).toBe("")
  expect(resumed.stopAnswerDue(key)).toEqual({ owed: "at-once" })
  expect(resumed.withdrawal("settled-2#1")).toBeUndefined()
  expect(resumed.withdrawal("settled-3#1")).toBe("")
  await resumed.withdraw("later#1", "")
  expect(resumed.withdrawal(key)).toBe("")
  await resumed.confirmRefusal(key)
  expect(resumed.stopAnswerDue(key)).toBeUndefined()
  await resumed.withdraw("after-refusal#1", "")
  expect(userTurnState(file, await readUserTurnState(file)).withdrawal(key)).toBeUndefined()
})

// A withdrawal whose Stop duty is cleared, by its confirmed refusal or by the session handling the
// attempt with no reservation, stays while the bounded history holds the receipt or handled mark
// that shows it cleared. When the history drops that record, the withdrawal goes with it: left
// alone, a withdrawal with neither would read as one of an attempt never prepared, owed its
// refusal again.
for (const [cleared, slug] of [
  ["its refusal confirmed", "refusal"],
  ["its attempt handled with no reservation", "handled"],
] as const) {
  test(`a withdrawal whose Stop duty was cleared, ${cleared}, stays cleared through a thousand later outcomes and a restart`, async () => {
    const key = "cleared#1"
    const file = userTurnStateFile(commandState(), `withdrawn-cleared-${slug}`)
    /** Records one outcome of `attempt`, as the duty of `key` was cleared. */
    const settle = (on: ReturnType<typeof userTurnState>, attempt: string): Promise<void> =>
      slug === "refusal" ? on.confirmRefusal(attempt) : on.handleWithoutReservation(attempt)
    const state = userTurnState(file, {
      handled: [],
      commands: [],
      rows: [],
      withdrawn: [[key, ""]],
      withdrawn_recorded_at: [],
    })
    expect(state.stopAnswerDue(key)).toEqual({ owed: "at-once" })
    await settle(state, key)
    expect(state.stopAnswerDue(key)).toBeUndefined()
    // The 999 later outcomes before the boundary, as the file holds them once saved: a confirmed
    // record and receipt of each, or each handled with no reservation, after the record of the
    // cleared duty.
    const later = Array.from({ length: HANDLED_ATTEMPTS_MAX - 1 }, (_, i) => `later-${i}#1`)
    const onDisk = await readUserTurnState(file)
    const filled = userTurnState(
      file,
      slug === "refusal"
        ? {
            ...onDisk,
            receipt_states: [
              ...(onDisk.receipt_states ?? []),
              ...later.map((attempt): [string, "confirmed"] => [attempt, "confirmed"]),
            ],
            attempts: [
              ...(onDisk.attempts ?? []),
              ...later.map((attempt) => ({ key: attempt, state: "confirmed" as const })),
            ],
          }
        : { ...onDisk, handled: [...onDisk.handled, ...later] },
    )
    expect(filled.withdrawal(key)).toBe("")
    expect(filled.stopAnswerDue(key)).toBeUndefined()
    // This outcome takes the record that shows the duty cleared out of the bounded history.
    await settle(filled, `later-${HANDLED_ATTEMPTS_MAX - 1}#1`)
    expect(filled.withdrawal(key)).toBeUndefined()
    expect(filled.stopAnswerDue(key)).toBeUndefined()
    const resumed = userTurnState(file, await readUserTurnState(file))
    expect(resumed.withdrawal(key)).toBeUndefined()
    expect(resumed.stopAnswerDue(key)).toBeUndefined()
    await settle(resumed, `later-${HANDLED_ATTEMPTS_MAX}#1`)
    expect(resumed.stopAnswerDue(key)).toBeUndefined()
    expect(resumed.withdrawnAttempts()).toEqual([])
  })
}

// A withdrawal still owed the Stop's answer apart from its write receipt stays when the bounded
// history drops that receipt. Once that answer is confirmed, the refusal is confirmed as any
// other, so the answered withdrawal never reads as one of an attempt never prepared, also after a
// restart. The file holds 999 later confirmed receipts after the row's, and one more confirmed
// refusal takes the row's receipt out of the bounded history.
test("an after-write duty outlives its dropped receipt, and once answered stays answered across a restart", async () => {
  const key = "written-row#1"
  const file = userTurnStateFile(commandState(), "withdrawn-after-write-dropped")
  const later = Array.from({ length: HANDLED_ATTEMPTS_MAX - 1 }, (_, i) => `later-${i}#1`)
  const state = userTurnState(file, {
    handled: [],
    commands: [],
    rows: [],
    receipt_states: [
      [key, "confirmed"],
      ...later.map((attempt): [string, "confirmed"] => [attempt, "confirmed"]),
    ],
    withdrawn: [[key, ""]],
    withdrawn_recorded_at: [],
    withdrawn_after_write: [key],
  })
  await state.confirmRefusal(`later-${HANDLED_ATTEMPTS_MAX - 1}#1`)
  expect(state.receiptConfirmed(key)).toBe(false)
  expect(state.withdrawal(key)).toBe("")
  expect(state.stopAnswerDue(key)).toEqual({ owed: "at-once" })
  await state.confirmRefusal(key)
  expect(state.stopAnswerDue(key)).toBeUndefined()
  const saved = await readUserTurnState(file)
  expect(saved.withdrawn_after_write).toBeUndefined()
  expect(userTurnState(file, saved).stopAnswerDue(key)).toBeUndefined()
})

// A withdrawal made again, such as the bridge's withdrawal of an attempt a Stop already withdrew,
// keeps the reason and the time it was first given, also after a restart read it back: the first
// save wins, so re-recording the attempt records no second withdrawal and never extends the window
// of the Stop answer that may name it. One recorded before the restart keeps that time, and one
// saved with no time stays owed at once.
const FIRST_RECORDED = 1_000_000
const RESTORED = FIRST_RECORDED + 30_000
for (const [saved, recordedAt] of [
  ["recorded before the restart", FIRST_RECORDED],
  ["saved with no time, as no answer of its Stop names it", undefined],
] as const) {
  test(`a withdrawal made again after a restart keeps the time it was first given, so its Stop answer's window is not extended: ${saved}`, async () => {
    let clock = RESTORED
    const key = "again-timed#1"
    const file = userTurnStateFile(commandState(), `withdrawn-again-${recordedAt ?? "untimed"}`)
    // The times the file holds: the first record's, or none.
    const times: [string, number][] = recordedAt === undefined ? [] : [[key, recordedAt]]
    const restored = userTurnState(
      file,
      {
        ...reservedAttempt(key),
        withdrawn: [[key, ""]],
        withdrawn_recorded_at: times,
      },
      () => clock,
    )
    clock += 1_000
    await restored.withdraw(key, "withdrawn by a stop of turn t2")
    const onDisk = await readUserTurnState(file)
    expect(onDisk.withdrawn).toEqual([[key, ""]])
    expect(onDisk.withdrawn_recorded_at).toEqual(
      recordedAt === undefined ? [] : [[key, recordedAt]],
    )
    const resumed = userTurnState(file, onDisk, () => clock)
    if (recordedAt === undefined) {
      expect(resumed.stopAnswerDue(key)).toEqual({ owed: "at-once" })
      return
    }
    expect(resumed.stopAnswerDue(key)).toEqual({ owed: "after-window", recordedAt })
    clock = recordedAt + STOP_ANSWER_WINDOW_MS - 1
    expect(stopAnswerOwed(resumed.stopAnswerDue(key), resumed.now())).toBe(false)
    clock += 1
    expect(stopAnswerOwed(resumed.stopAnswerDue(key), resumed.now())).toBe(true)
  })
}

// A release before write receipts parses only the handled, command and delivered-row lists, and
// reads a file holding the plugin's mark of the attempts it handled as it reads its own.
test("a file marking the attempts handled before receipts stays readable to a release before write receipts", async () => {
  const file = userTurnStateFile(commandState(), "handled-before-receipts-older-reader")
  const state = userTurnState(file, { handled: ["earlier#1"], commands: [], rows: [] })
  await state.handle("later#1")
  const earlierSchema = UserTurnStateSchema.pick({ handled: true, commands: true, rows: true })
  const onDisk: unknown = JSON.parse(await readFile(file, "utf8"))
  expect(earlierSchema.parse(onDisk)).toEqual({
    handled: ["earlier#1", "later#1"],
    commands: [],
    rows: [],
  })
})

// A withdrawal no answer of its Stop names is owed its answer at once, and the file then gives it
// no time, so a restart reads it owed at once too, never a Stop's answer window later.
test("a withdrawal no answer of its Stop names is saved with no time, so a restart reads it owed at once", async () => {
  const key = "unnamed#1"
  const file = userTurnStateFile(commandState(), "withdrawn-unnamed")
  const state = userTurnState(file, reservedAttempt(key), () => 1_000_000)
  await state.withdraw(key, "")
  state.withdrawalUnnamed(key)
  expect(state.stopAnswerDue(key)).toEqual({ owed: "at-once" })
  await state.idle()
  const saved = await readUserTurnState(file)
  expect(saved.withdrawn).toEqual([[key, ""]])
  expect(saved.withdrawn_recorded_at).toEqual([])
  expect(userTurnState(file, saved, () => 1_000_001).stopAnswerDue(key)).toEqual({
    owed: "at-once",
  })
})

// The write that drops an unnamed withdrawal's time fails. This process still owes the answer at
// once. The file keeps the time, so a restart reads the answer owed once the Stop answer's window
// has passed from it: later than at once, but bounded, and never not at all.
test("where the write that drops an unnamed withdrawal's time fails, a restart reads its answer owed once its window has passed", async () => {
  let clock = 1_000_000
  const key = "unnamed-unwritten#1"
  const file = userTurnStateFile(commandState(), "withdrawn-unnamed-unwritten")
  const state = userTurnState(file, reservedAttempt(key), () => clock)
  await state.withdraw(key, "")
  await withBlockedStateFile(file, async () => {
    state.withdrawalUnnamed(key)
    await state.idle()
    expect(stopAnswerOwed(state.stopAnswerDue(key), state.now())).toBe(true)
  })
  const saved = await readUserTurnState(file)
  expect(saved.withdrawn_recorded_at).toEqual([[key, 1_000_000]])
  clock += 1
  const resumed = userTurnState(file, saved, () => clock)
  expect(stopAnswerOwed(resumed.stopAnswerDue(key), resumed.now())).toBe(false)
  clock = 1_000_000 + STOP_ANSWER_WINDOW_MS
  expect(stopAnswerOwed(resumed.stopAnswerDue(key), resumed.now())).toBe(true)
})

// A Stop withdrew a frame before its accept, so the attempt held no reservation; the accept then
// reserved it. The withdrawal moves into the record the reservation makes, so the attempt holds
// one withdrawal, which the file names once and a restart reads back once.
test("a withdrawal recorded before the attempt's reservation moves into the record its handle makes, and the file holds it once", async () => {
  const key = "withdrawn-first#1"
  const file = userTurnStateFile(commandState(), "withdrawn-before-reserved")
  const recordedAt = 1_000_000
  const state = userTurnState(file, await readUserTurnState(file), () => recordedAt)
  await state.withdraw(key, "withdrawn by a stop of turn t1")
  await state.handle(key)
  expect(state.record(key)).toMatchObject({
    state: "withdrawn",
    withdrawal: { reason: "withdrawn by a stop of turn t1", recordedAt },
    posted: false,
  })
  expect(state.withdrawnAttempts()).toEqual([key])
  const onDisk = await readUserTurnState(file)
  expect(onDisk.withdrawn).toEqual([[key, "withdrawn by a stop of turn t1"]])
  expect(onDisk.withdrawn_recorded_at).toEqual([[key, recordedAt]])
  expect(onDisk.attempts).toEqual([
    {
      key,
      state: "withdrawn",
      withdrawal: { reason: "withdrawn by a stop of turn t1", recorded_at: recordedAt },
      posted: false,
      rv: 1,
    },
  ])
  const resumed = userTurnState(file, onDisk, () => recordedAt)
  expect(resumed.withdrawnAttempts()).toEqual([key])
  expect(resumed.withdrawal(key)).toBe("withdrawn by a stop of turn t1")
  expect(resumed.stopAnswerDue(key)).toEqual({ owed: "after-window", recordedAt })
})

// The server knows at its start whether the session's Legion bridge takes receipts. A file written
// beside a bridge that takes none holds records, and beside them what a session whose bridge takes
// receipts reads of them: each reservation's receipt state, and an unknown mark for a Send that may
// have reached Claude Code with nothing that bridge reads to tell it. Restored beside such a
// bridge, the state keeps receipts and no records, and saves receipt states and no records.
// Restored beside a bridge that takes none again, the file holds no record, so each reservation
// that may have been handed over meanwhile is owed the cannot-tell answer (`missing`) and handed
// over no more. The written Send's receipt posts once throughout, and the withdrawn Send stays
// refused.
test("a turn file written beside a bridge that takes no receipts and restored beside one that takes them holds receipt states and no records, and restored beside one that takes none again owes each reservation the cannot-tell answer", async () => {
  const file = userTurnStateFile(commandState(), "bridge-kind-round-trip")
  const written = "written-message#1"
  const reserved = "reserved-message#1"
  const handed = "handed-message#1"
  const withdrawn = "withdrawn-message#1"
  const receipts: string[] = []
  const receipt = (key: string) => async () => {
    receipts.push(key)
  }
  const decided = (state: RecordTurnState, key: string) =>
    decide({
      ...state.attemptFacts(key),
      live: NOT_LIVE,
      command: NO_COMMAND,
      card: "none",
      replyWaits: () => false,
    })
  const terminal = userTurnState(file, await readUserTurnState(file))
  for (const key of [written, reserved, handed, withdrawn]) await terminal.handle(key)
  await terminal.delivered("row-written", "written-message", "identity", written)
  await terminal.recordNativeWrite(written)
  await terminal.handOver(handed)
  await terminal.withdraw(withdrawn, "")
  const first = await readUserTurnState(file)
  expect(first.attempts?.map(({ key, state }) => [key, state])).toEqual([
    [written, "written"],
    [reserved, "reserved"],
    [handed, "handed"],
    [withdrawn, "withdrawn"],
  ])
  expect(first.receipt_states).toEqual([
    [written, "written"],
    [reserved, "reserved"],
    [handed, "reserved"],
    [withdrawn, "reserved"],
  ])
  expect(first.unknown_writes).toEqual([handed])

  const pane = userTurnState(file, first, undefined, undefined, undefined, { receiptBridge: true })
  expect(pane.withdrawal(withdrawn)).toBe("")
  expect(pane.writeUnknown(reserved)).toBe(false)
  expect(pane.writeUnknown(handed)).toBe(true)
  await pane.settleNativeWrite(written, receipt(written))
  const second = await readUserTurnState(file)
  expect(second.attempts).toBeUndefined()
  expect(second.receipt_states).toEqual([
    [written, "confirmed"],
    [reserved, "reserved"],
    [handed, "reserved"],
    [withdrawn, "reserved"],
  ])

  const back = userTurnState(file, second)
  const owed = { state: "cannot-tell", posted: false, cause: "missing" } as const
  expect(back.record(written)?.state).toBe("confirmed")
  expect(back.record(reserved)).toEqual(owed)
  expect(back.record(handed)).toEqual(owed)
  expect(back.record(withdrawn)).toMatchObject({ state: "withdrawn", posted: false })
  expect(decided(back, written).frame).toBe("taken")
  expect(decided(back, withdrawn).frame).toBe("refuse")
  expect(decided(back, reserved).frame).toBe("cannot-tell")
  expect(decided(back, handed).frame).toBe("cannot-tell")
  await back.settleNativeWrite(written, receipt(written))
  expect(receipts).toEqual([written])
})

/** What a session whose Legion bridge takes receipts does with the attempt `key` of a turn file
 *  it restored, read from the state's own answers as its router reads them once it has left the
 *  row syncs to the bridge (`leaveRowSyncToBridge`): a withdrawal refuses the frame, its Stop's
 *  answer owed or answered; a confirmed receipt answers it; a write counted takes it; an unknown
 *  write is answered cannot-tell by a pass with nothing handed over; an owed give-up posts its
 *  reply, naming its drop, with nothing handed over; and any other reservation is handed over. A
 *  write counted whose receipt waits for the bridge's take is taken only where the transcript
 *  holds its row under the attempt's own id (`ownRowRead`): the bridge takes the line handed to it
 *  again (`handSeenAgain`) on such a row alone, and owes it for good otherwise. */
const receiptAnswer = (state: ReceiptTurnState, key: string, ownRowRead: boolean): string => {
  state.leaveRowSyncToBridge()
  const take = state.takePending(key) && !ownRowRead ? "the bridge's take, owed for good" : "take"
  if (state.withdrawal(key) !== undefined) {
    const owed = state.stopAnswerDue(key) === undefined ? "answered" : "owed"
    return `withdrawn, ${owed}${state.nativeWritten(key) ? `, ${take}` : ""}`
  }
  if (state.receiptConfirmed(key)) return "answered"
  if (state.nativeWritten(key)) return take
  if (state.nativeUnknown(key)) return "cannot-tell"
  const drop = state.givenUpReply(key)
  if (drop !== undefined) return `not-run-reply, ${drop}`
  return state.receiptAttempts().includes(key) ? "hand-over" : "nothing"
}

/** The same words for what a record session's restore of that file does with `key`, in a pane
 *  whose released bridge names lines by their message, the upgrade path (`decide`). Its refusal's
 *  reply says what the give-up reply of `prompt_check` says, that the session refused the Send
 *  before it ran, so the projection saves an owed refusal as that give-up. */
const recordAnswer = (state: RecordTurnState, key: string): string => {
  const decision = decide({
    ...state.attemptFacts(key),
    live: NOT_LIVE,
    command: NO_COMMAND,
    card: "none",
    unguardedPane: true,
    replyWaits: () => false,
  })
  if (decision.frame === "wait") return decision.pass
  if (decision.frame !== "refuse") return decision.frame === "taken" ? "answered" : decision.frame
  if (decision.pass === "give-up-reply") return `not-run-reply, ${decision.drop}`
  if (decision.pass === "refusal-reply") return "not-run-reply, prompt_check"
  if (state.withdrawal(key) === undefined) return "answered"
  const owed = state.stopAnswerDue(key) === undefined ? "answered" : "owed"
  return `withdrawn, ${owed}${state.nativeWritten(key) ? ", take" : ""}`
}

const PROJECTED = "55555555-5555-4555-8555-555555555555#1"
const PROJECTED_OWN_ROW = inboxAttemptUUID({
  messageId: "55555555-5555-4555-8555-555555555555",
  attempt: 1,
})

// A record session saves, beside its records, what a session whose bridge takes receipts reads of
// them, so a pane that restarts beside such a bridge, the upgrade, answers each Send as its record
// does. Each record below goes through the record session's own save and the receipt session's
// own restore, and the restore must do what the record would: hand over only what the record hands
// over, take only what it takes, answer cannot-tell what it cannot tell, post a reply that the
// Send did not run, naming the same drop, where the record owes a refusal or a give-up, and owe or
// answer a Stop's withdrawal as the record does. A record before its answer is also saved while a
// sync of its write still reads for the row, which the save writes as the record was before the
// write. The take of each record saved with its receipt `written` is confirmed beside it, and no
// other's: this plugin's own sync made that row durable, and the bridge holds no row under the
// attempt's own id of a Send its released bridge wrote, so a take it was asked for would be owed
// for good. The record answers as in a pane on a released bridge, where a Send handed over before
// the restart cannot be told (361); a pane on a bridge that writes under the attempt's own id
// saves the same (decision B). Controls: the save of this release before the projection read each
// record's saved receipt (`projection-by-lifecycle`); a save that confirms no take beside a record
// projected written (`written-take-unconfirmed`).
/** A saved record of the attempt `PROJECTED`, as `attempts` holds it. */
type SavedAttempt = Readonly<Record<string, unknown>> & { readonly row?: string }
const PROJECTIONS: readonly (readonly [string, SavedAttempt, "syncing"?])[] = [
  ["reserved", { state: "reserved" }],
  ["handed", { state: "handed" }],
  ["handed with a held row's link", { state: "handed", links: ["held-row"] }],
  ["prompt-taken", { state: "prompt-taken" }],
  ["row-by-words", { state: "row-by-words", row: "words-row", named: "words" }],
  ["row-by-identity", { state: "row-by-identity", row: PROJECTED_OWN_ROW, named: "attempt" }],
  ["handed, its write's sync reading", { state: "handed" }, "syncing"],
  [
    "row-by-words, its write's sync reading",
    { state: "row-by-words", row: "words-row", named: "words" },
    "syncing",
  ],
  [
    "row-by-identity, its write's sync reading",
    { state: "row-by-identity", row: PROJECTED_OWN_ROW, named: "attempt" },
    "syncing",
  ],
  ["written", { state: "written", row: PROJECTED_OWN_ROW, named: "attempt" }],
  ["written on a row of its words", { state: "written", row: "words-row", named: "words" }],
  ["confirmed", { state: "confirmed" }],
  ...(
    [
      "link",
      "prompt",
      "words",
      "missing",
      "unguarded",
      "unsynced",
      "conflict",
      "unknown",
      "same-words",
    ] as const
  ).map((cause): readonly [string, SavedAttempt] => [
    `cannot-tell owed, cause ${cause}`,
    { state: "cannot-tell", posted: false, cause },
  ]),
  ["cannot-tell posted", { state: "cannot-tell", posted: true, cause: "missing" }],
  [
    "cannot-tell posted on its own row, that row in the transcript",
    {
      state: "cannot-tell",
      posted: true,
      cause: "missing",
      row: PROJECTED_OWN_ROW,
      named: "attempt",
    },
  ],
  ["refused owed", { state: "refused", posted: false }],
  ["refused posted", { state: "refused", posted: true }],
  ["withdrawn, its reply owed", { state: "withdrawn", withdrawal: { reason: "", recorded_at: 1 } }],
  [
    "withdrawn, its reply posted",
    { state: "withdrawn", withdrawal: { reason: "" }, receipt: "confirmed", posted: true },
  ],
  [
    "withdrawn with its receipt written",
    {
      state: "withdrawn",
      withdrawal: { reason: "", recorded_at: 1, after_write: true },
      receipt: "written",
      posted: false,
    },
  ],
  ["given-up owed", { state: "given-up", posted: false, drop: "hook" }],
  [
    "given-up owed, its drop the prompt check",
    { state: "given-up", posted: false, drop: "prompt_check" },
  ],
  ["given-up posted", { state: "given-up", posted: true, drop: "hook" }],
]
// Each case has three members, so bun hands the test no `done` callback in place of a third.
test.each(
  PROJECTIONS.map(([name, record, during]) => [name, record, during ?? "at rest"] as const),
)(
  "a record saved %s is restored beside a bridge that takes receipts to the answer the record gives",
  async (_name, record, during) => {
    const file = userTurnStateFile(commandState(), "projection")
    await mkdir(dirname(file), { recursive: true })
    await writeFile(
      file,
      JSON.stringify({
        handled: [PROJECTED],
        commands: [],
        rows: [],
        attempts: [{ key: PROJECTED, ...record }],
      }),
    )
    // The transcript holds the attempt's own row where the record rests on it, and no row else.
    const transcript = new Set<string>(
      "row" in record && record.row === PROJECTED_OWN_ROW ? [PROJECTED_OWN_ROW] : [],
    )
    const reading: NativeRowSync = {
      sync: () => new Promise(() => undefined),
      held: async () => false,
      holds: async () => false,
      close: async () => undefined,
    }
    const saving = userTurnState(
      file,
      await readUserTurnState(file),
      undefined,
      transcript,
      during === "syncing" ? reading : undefined,
    )
    if (during === "syncing") void saving.recordNativeWrite(PROJECTED).catch(() => undefined)
    await saving.handleWithoutReservation("other#1")
    const saved = await readUserTurnState(file)
    expect(saved.take_confirmed ?? []).toEqual(
      (saved.receipt_states ?? [])
        .filter(([, receipt]) => receipt === "written")
        .map(([key]) => key),
    )
    const records = userTurnState(file, saved, undefined, transcript)
    const receipts = receiptState(file, saved, undefined, transcript)
    expect(receiptAnswer(receipts, PROJECTED, transcript.has(PROJECTED_OWN_ROW))).toBe(
      recordAnswer(records, PROJECTED),
    )
  },
)

/** Main's schema of the turn file, copied from 8e79a101's src/user-turn-state.ts:59-71: what a
 *  downgrade to main reads of this release's file. */
const MainDeliveredRowSchema = z.object({ row: z.string(), message_id: z.string() })
const MainCommandReceiptSchema = z.enum(["queued", "started", "answered"])
const MainUserTurnStateSchema = z.object({
  handled: z.array(z.string()).default([]),
  commands: z.array(z.tuple([z.string(), MainCommandReceiptSchema])).default([]),
  rows: z.array(MainDeliveredRowSchema).default([]),
})

// A downgrade to main reads this release's turn file through main's schema, which drops every key
// it does not know. Main refuses a frame of an attempt its file holds handled (main's
// accept-user-turn.ts:145), so a Send this release handed over, which Claude Code may have, is
// never handed over again by main, whatever its record says at the save main reads: handed with
// no answer yet, the riskiest, taken as a prompt, resting on a row of its words, or written. Main
// reads the Send's row, where there is one, as its message. Controls: a save that leaves a
// handed-over attempt out of `handled` (`handed-not-handled`), and one that leaves out every attempt
// with a record (`recorded-not-handled`).
const DOWNGRADE_SAVES: readonly (readonly [
  AttemptState,
  (state: RecordTurnState, key: string) => Promise<unknown>,
  string | undefined,
])[] = [
  ["handed", async () => undefined, undefined],
  ["prompt-taken", (state, key) => state.promptTaken(key), undefined],
  [
    "row-by-words",
    (state, key) => state.delivered("row-words", "downgraded", "words", key),
    "row-words",
  ],
  [
    "written",
    async (state, key) => {
      await state.delivered("row-own", "downgraded", "identity", key)
      await state.recordNativeWrite(key)
    },
    "row-own",
  ],
]
test.each(DOWNGRADE_SAVES)(
  "a downgrade to main reads a Send this release handed over, saved %s, as handled, so main never hands it over again",
  async (saved, step, row) => {
    const file = userTurnStateFile(commandState(), `downgrade-to-main-${saved}`)
    const key = "downgraded#1"
    const state = userTurnState(file, await readUserTurnState(file))
    await state.handle(key)
    await state.handOver(key)
    await step(state, key)
    const ours = await readUserTurnState(file)
    expect(ours.attempts?.find((attempt) => attempt.key === key)?.state).toBe(saved)
    const main = MainUserTurnStateSchema.parse(JSON.parse(await readFile(file, "utf8")))
    expect(main.handled).toContain(key)
    expect(main.rows).toEqual(row === undefined ? [] : [{ row, message_id: "downgraded" }])
  },
)

// A handed record keeps the digest of its Send's words where its hand-over gives one, so a restart
// can count that Send among the Sends of those words in flight (`../src/user-turn-router`): the
// save carries it beside the wait start, the restore reads it back, and a downgrade to main, whose
// schema keeps no records, still reads the Send handled. The record's next state, as a prompt the
// mod took, drops it. Control: a handed record saved with no digest (`handed-drops-digest`).
test("a handed record keeps the digest of its Send's words across a restart, a downgrade to main reads its Send handled, and the record's next state drops the digest", async () => {
  const file = userTurnStateFile(commandState(), "handed-words")
  const key = "handed-words#1"
  const state = userTurnState(file, await readUserTurnState(file))
  await state.handle(key)
  await state.handOver(key, 5_000, "digest-of-the-words")
  expect(await savedRecordOf(file, key)).toMatchObject({
    state: "handed",
    since: 5_000,
    words_digest: "digest-of-the-words",
  })
  const main = MainUserTurnStateSchema.parse(JSON.parse(await readFile(file, "utf8")))
  expect(main.handled).toContain(key)
  const restarted = userTurnState(file, await readUserTurnState(file))
  expect(restarted.record(key)).toMatchObject({
    state: "handed",
    since: 5_000,
    wordsDigest: "digest-of-the-words",
  })
  await restarted.promptTaken(key)
  expect(restarted.record(key)?.wordsDigest).toBeUndefined()
  expect((await savedRecordOf(file, key))?.words_digest).toBeUndefined()
})

// A turn file an unreleased commit of this release wrote can hold what this one no longer makes: a
// record resting on a row named by the message alone, a cannot-tell answer of a cause since
// removed, and a key no reader has. Its start does not break: the row reads as words, as main's
// rows do, the cause as a missing row, and the unknown key is ignored; saved with no `rv`, each
// record reads as an earlier release's. Control: a schema that refuses the unreleased naming and
// cause (`unreleased-fields-refused`).
test("a turn file of an unreleased commit restores, its row named by the message read as words and its removed cause as a missing row", async () => {
  const file = userTurnStateFile(commandState(), "unreleased-file")
  await mkdir(dirname(file), { recursive: true })
  await writeFile(
    file,
    JSON.stringify({
      handled: ["tagged#1", "unread#1"],
      commands: [],
      rows: [{ row: "row-tagged", message_id: "tagged" }],
      receipt_states: [
        ["tagged#1", "reserved"],
        ["unread#1", "confirmed"],
      ],
      attempts: [
        { key: "tagged#1", state: "row-by-identity", row: "row-tagged", named: "message" },
        {
          key: "unread#1",
          state: "cannot-tell",
          row: "row-unread",
          named: "message",
          cause: "thread-unread",
          posted: true,
        },
      ],
      proven: ["tagged#1"],
    }),
  )
  const state = userTurnState(file, await readUserTurnState(file))
  expect(state.record("tagged#1")).toEqual({
    state: "row-by-words",
    row: "row-tagged",
    named: "words",
    earlierRelease: true,
  })
  expect(state.record("unread#1")).toEqual({
    state: "cannot-tell",
    row: "row-unread",
    named: "words",
    cause: "missing",
    posted: true,
    earlierRelease: true,
  })
  expect(state.deliveredRowLink("tagged")).toBe("words")
})

// A restored reservation that a Stop left unknown gets that mark's cannot-tell reply, and its own
// row lands only once the reply posted: the posted mark, a cannot-tell answer, rests on that row as
// a posted cannot-tell of cause `missing` does, and a sync that finds the row durable supersedes it
// with a written record. Control: a posted mark that its own row leaves on no row
// (`posted-mark-unrested`).
test("a Stop's posted unknown mark of a restored reservation rests on its own row when that row lands later, and the row's sync moves it to written", async () => {
  const file = userTurnStateFile(commandState(), "posted-mark")
  await mkdir(dirname(file), { recursive: true })
  await writeFile(
    file,
    JSON.stringify({
      handled: [PROJECTED],
      commands: [],
      rows: [],
      attempts: [{ key: PROJECTED, state: "handed" }],
    }),
  )
  const state = userTurnState(file, await readUserTurnState(file), undefined, new Set<string>())
  await state.stopLeftUnknown(PROJECTED)
  expect(state.record(PROJECTED)).toMatchObject({
    state: "cannot-tell",
    cause: "unknown",
    posted: false,
  })
  await state.answerPosted(PROJECTED, { state: "cannot-tell", cause: "unknown" })
  state.nativeRow(PROJECTED_OWN_ROW)
  expect(state.cannotTellRow(PROJECTED_OWN_ROW)).toBe(PROJECTED)
  expect(state.supersedable()).toEqual([PROJECTED])
  await state.recordNativeWrite(PROJECTED)
  expect(state.record(PROJECTED)).toMatchObject({ state: "written", row: PROJECTED_OWN_ROW })
})

/** The record of `key` as the turn file at `file` holds it now. */
async function savedRecordOf(file: string, key: string) {
  return (await readUserTurnState(file)).attempts?.find((attempt) => attempt.key === key)
}

// This release saves each record with `rv` 1: its handed save, as every save of it, is durable
// before the write it permits, so a reserved record so marked has had no write its record does not
// show. An earlier release saves none, and its handed save may not have been durable, so a reserved
// record it saved may have had a write its record does not show. The restore reads the mark record
// by record, and later saves keep each as it was read: this release's own steps on a record an
// earlier release saved leave it unmarked.
// Controls: a save that drops the mark (`P2-save-drops-rv`), and a restore that reads every record
// marked (`P2-restore-marks-all`).
test("a file holding records with and without rv restores each by its own mark, and later saves keep each mark", async () => {
  const file = userTurnStateFile(commandState(), "record-marks")
  const keys = ["unmarked-reserved#1", "marked-reserved#1", "unmarked-handed#1", "marked-handed#1"]
  await mkdir(dirname(file), { recursive: true })
  await writeFile(
    file,
    `${JSON.stringify({
      handled: keys,
      commands: [],
      rows: [],
      receipt_states: keys.map((key) => [key, "reserved"]),
      attempts: [
        { key: "unmarked-reserved#1", state: "reserved" },
        { key: "marked-reserved#1", state: "reserved", rv: 1 },
        { key: "unmarked-handed#1", state: "handed" },
        { key: "marked-handed#1", state: "handed", rv: 1 },
      ],
    })}\n`,
  )
  const state = userTurnState(file, await readUserTurnState(file))
  expect(keys.map((key) => state.record(key)?.earlierRelease === true)).toEqual([
    true,
    false,
    true,
    false,
  ])
  await state.handOver("unmarked-reserved#1", 5_000)
  await state.unhand("unmarked-reserved#1")
  await state.handle("new#1")
  const saved = await readUserTurnState(file)
  expect(saved.attempts?.map(({ key, state: at, rv }) => [key, at, rv])).toEqual([
    ["unmarked-reserved#1", "reserved", undefined],
    ["marked-reserved#1", "reserved", 1],
    ["unmarked-handed#1", "handed", undefined],
    ["marked-handed#1", "handed", 1],
    ["new#1", "reserved", 1],
  ])
  const restarted = userTurnState(file, saved)
  expect([...keys, "new#1"].map((key) => restarted.record(key)?.earlierRelease === true)).toEqual([
    true,
    false,
    true,
    false,
    false,
  ])
})

// Every save of a record this release makes carries the mark, in the same save as the record and
// whatever state it saves, so no state of it reads as an earlier release's after a restart.
// Control: `P2-save-drops-rv`.
const MARKED_SAVES: readonly (readonly [
  string,
  readonly (readonly [AttemptState, (state: RecordTurnState, key: string) => Promise<unknown>])[],
])[] = [
  [
    "handed, refused, handed again, taken as a prompt, resting on a row of its words, answered cannot-tell",
    [
      ["reserved", (state, key) => state.handle(key)],
      ["handed", (state, key) => state.handOver(key, 5_000)],
      ["reserved", (state, key) => state.unhand(key)],
      ["handed", (state, key) => state.handOver(key, 6_000)],
      ["prompt-taken", (state, key) => state.promptTaken(key)],
      ["row-by-words", (state, key) => state.delivered("row-words", "marked", "words", key)],
      ["cannot-tell", (state, key) => state.oweCannotTell(key, "words")],
      [
        "cannot-tell",
        (state, key) => state.answerPosted(key, { state: "cannot-tell", cause: "words" }),
      ],
    ],
  ],
  [
    "resting on its own row, written, confirmed",
    [
      ["reserved", (state, key) => state.handle(key)],
      ["row-by-identity", (state, key) => state.delivered("row-own", "marked", "identity", key)],
      ["written", (state, key) => state.recordNativeWrite(key)],
      ["confirmed", (state, key) => state.confirmReceipt(key)],
    ],
  ],
  [
    "withdrawn",
    [
      ["reserved", (state, key) => state.handle(key)],
      ["withdrawn", (state, key) => state.withdraw(key, "")],
    ],
  ],
]
test.each(MARKED_SAVES)(
  "each save of a record this release makes carries rv 1: %s",
  async (_name, steps) => {
    const file = userTurnStateFile(commandState(), "marked-saves")
    const key = "marked#1"
    const state = userTurnState(file, await readUserTurnState(file))
    for (const [saved, step] of steps) {
      await step(state, key)
      await state.idle()
      const record = await savedRecordOf(file, key)
      expect([record?.state, record?.rv]).toEqual([saved, 1])
    }
  },
)

// A refusal that wrote nothing puts the record back to reserved. It keeps the person's wait start
// and that the write was refused, also across a restart. Controls: an unhand that drops the wait
// start (`P2-unhand-drops-since`), and one that leaves the write open (`P2-unhand-keeps-open`).
test("a record a refusal unhands keeps its wait start and its refused write, also after a restart", async () => {
  const file = userTurnStateFile(commandState(), "unhanded-since")
  const key = "unhanded#1"
  const state = userTurnState(file, await readUserTurnState(file))
  await state.handle(key)
  await state.handOver(key, 5_000)
  expect(await savedRecordOf(file, key)).toMatchObject({ since: 5_000, wrote: "open" })
  await state.unhand(key)
  const unhanded = { state: "reserved", since: 5_000, wrote: "refused" } as const
  expect(state.record(key)).toEqual(unhanded)
  const saved = await readUserTurnState(file)
  expect(saved.attempts?.find((attempt) => attempt.key === key)).toMatchObject(unhanded)
  expect(userTurnState(file, saved).record(key)).toMatchObject(unhanded)
})

// A write a restart cut short may have written, as one that ended unanswered may: the restore reads
// the write saved open as unknown. Neither a later refusal nor a later hand-over takes that back,
// since the cut write may still have run. Control: a restore that keeps the write open
// (`P2-restart-keeps-open`).
test("a write a restart cut reads unknown, and a later refusal and hand-over keep it unknown", async () => {
  const file = userTurnStateFile(commandState(), "cut-write")
  const key = "cut#1"
  const state = userTurnState(file, await readUserTurnState(file))
  await state.handle(key)
  await state.handOver(key, 5_000)
  const restarted = userTurnState(file, await readUserTurnState(file))
  expect(restarted.record(key)).toMatchObject({ state: "handed", since: 5_000, wrote: "unknown" })
  await restarted.unhand(key)
  expect(restarted.record(key)?.wrote).toBe("unknown")
  await restarted.handOver(key, 9_000)
  expect((await savedRecordOf(file, key))?.wrote).toBe("unknown")
})

// A write the mod answered with a failure after which it may have written stays so through a later
// refusal and hand-over, also after a restart, as a write a restart cut short does: no later write
// takes back the earlier one, which may still have run. Control: a hand-over that saves the write
// open over a failed one (`P2f-handover-opens-failed`).
test("a failed write stays failed through a later refusal and hand-over, also after a restart", async () => {
  const file = userTurnStateFile(commandState(), "failed-write")
  const key = "failed#1"
  await mkdir(dirname(file), { recursive: true })
  await writeFile(
    file,
    `${JSON.stringify({
      handled: [key],
      commands: [],
      rows: [],
      receipt_states: [[key, "reserved"]],
      attempts: [{ key, state: "handed", since: 5_000, wrote: "failed", rv: 1 }],
    })}\n`,
  )
  const state = userTurnState(file, await readUserTurnState(file))
  await state.unhand(key)
  expect(state.record(key)).toMatchObject({ state: "reserved", wrote: "failed" })
  await state.handOver(key, 9_000)
  expect(state.record(key)).toMatchObject({ state: "handed", wrote: "failed" })
  const restarted = userTurnState(file, await readUserTurnState(file))
  expect(restarted.record(key)).toMatchObject({ state: "handed", wrote: "failed" })
})

// A write that ended with no answer of its host may have written: its record stays handed and saves
// the write unknown, also across a restart, and a later refusal and hand-over keep it unknown. The
// hand-over after that refusal keeps the person's first wait start, so the Send's bound does not
// move with each offer. Controls: a turn file that keeps no write history (`wrote-unsaved`), and a
// hand-over that saves each offer's own wait start (`bound-moves-with-offer`).
test("a write that ended unanswered saves the write unknown across a restart, and a later refusal and hand-over keep it and the first wait start", async () => {
  const file = userTurnStateFile(commandState(), "unanswered-write")
  const key = "unanswered#1"
  const state = userTurnState(file, await readUserTurnState(file))
  await state.handle(key)
  await state.handOver(key, 5_000)
  await state.writeUnanswered(key)
  expect(await savedRecordOf(file, key)).toMatchObject({
    state: "handed",
    since: 5_000,
    wrote: "unknown",
  })
  const restarted = userTurnState(file, await readUserTurnState(file))
  expect(restarted.record(key)).toMatchObject({ state: "handed", since: 5_000, wrote: "unknown" })
  await restarted.unhand(key)
  await restarted.handOver(key, 9_000)
  expect(await savedRecordOf(file, key)).toMatchObject({
    state: "handed",
    since: 5_000,
    wrote: "unknown",
  })
})

// A write the mod answered with a failure after which it may have written stays failed where a
// later write of the same record then ends unanswered: the mod kept no write-once record of the
// failed write, so a later frame of its event id must not read it as covered. Control: an
// unanswered write saved over a failed one (`unanswered-over-failed`).
test("a write that ends unanswered after one the mod failed leaves the write failed", async () => {
  const file = userTurnStateFile(commandState(), "failed-then-unanswered")
  const key = "failed-unanswered#1"
  const state = userTurnState(file, await readUserTurnState(file))
  await state.handle(key)
  await state.handOver(key, 5_000)
  await state.writeFailed(key)
  await state.writeUnanswered(key)
  expect(await savedRecordOf(file, key)).toMatchObject({ state: "handed", wrote: "failed" })
})

// A Send its host answered taken keeps that take, with the report its taken status carries and
// whether that status posted, in its record, also after a restart and on a row of its words it then
// takes. Control: a save that drops the take (`take-not-saved`).
test("a host's take stays with the Send's record across a restart and onto a row of its words", async () => {
  const file = userTurnStateFile(commandState(), "host-take")
  const key = "taken#1"
  const state = userTurnState(file, await readUserTurnState(file))
  await state.handle(key)
  await state.handOver(key, 5_000)
  await state.takenByHost(key, { reason: "row_unsaved" })
  const owed = { report: { reason: "row_unsaved" }, posted: false }
  expect(state.record(key)).toMatchObject({ state: "prompt-taken", taken: owed })
  await state.takenStatusPosted(key)
  const restarted = userTurnState(file, await readUserTurnState(file))
  expect(restarted.record(key)).toMatchObject({
    state: "prompt-taken",
    taken: { ...owed, posted: true },
  })
  await restarted.delivered("row-words", "taken", "words", key)
  expect(await savedRecordOf(file, key)).toMatchObject({
    state: "row-by-words",
    row: "row-words",
    taken: { ...owed, posted: true },
  })
})

// A write that ends unanswered while a Stop covers it may have written: the mark the cover becomes
// saves the write unknown beside the person's wait start. Control: a cover's end that leaves the
// write open (`P2-cover-keeps-open`).
test("a write that ends unanswered under a Stop's cover leaves a mark whose write is unknown, beside its wait start", async () => {
  const file = userTurnStateFile(commandState(), "covered-unanswered")
  const key = "covered#1"
  const state = userTurnState(file, await readUserTurnState(file))
  await state.handle(key)
  await state.handOver(key, 5_000)
  await state.stopCovered([], [{ key, since: 5_000 }])
  await state.coverUnanswered(key)
  expect(await savedRecordOf(file, key)).toMatchObject({
    state: "cannot-tell",
    cause: "unknown",
    posted: false,
    since: 5_000,
    wrote: "unknown",
  })
})

// A record keeps the person's wait start and its write history while it may still become a
// cannot-tell answer a host may still hold, or is one still owed: taken as a prompt, resting on a
// row of its words, owed its cannot-tell answer. Once that answer posts, or once the Send rests on
// its own row, which shows it ran, the record keeps neither. Control: a record taken as a prompt
// that drops both (`P2-prompt-taken-drops-since`).
test("a record keeps its wait start and write history until its answer posts or its own row decides it", async () => {
  const file = userTurnStateFile(commandState(), "kept-since")
  const [prompt, own] = ["prompt#1", "own#1"]
  const state = userTurnState(file, await readUserTurnState(file))
  for (const key of [prompt, own]) {
    await state.handle(key)
    await state.handOver(key, 5_000)
  }
  const kept = { since: 5_000, wrote: "open" } as const
  await state.promptTaken(prompt)
  expect(state.record(prompt)).toEqual({ state: "prompt-taken", ...kept })
  await state.delivered("row-words", "prompt", "words", prompt)
  expect(state.record(prompt)).toEqual({
    state: "row-by-words",
    row: "row-words",
    named: "words",
    ...kept,
  })
  await state.oweCannotTell(prompt, "words")
  expect(await savedRecordOf(file, prompt)).toMatchObject({ state: "cannot-tell", ...kept })
  await state.answerPosted(prompt, { state: "cannot-tell", cause: "words" })
  expect(state.record(prompt)).toEqual({
    state: "cannot-tell",
    row: "row-words",
    named: "words",
    cause: "words",
    posted: true,
  })
  await state.delivered("row-own", "own", "identity", own)
  expect(state.record(own)).toEqual({ state: "row-by-identity", row: "row-own", named: "attempt" })
})

// A later build saves `failed` for a write the mod answered with a failure after which it may have
// written. This release restores it as it is, and reads a history it does not know as `failed` too,
// so such a file still restores. Control: a schema that refuses a history it does not know
// (`P2-unknown-history-refused`).
test("a saved write history of failed restores as it is, and one this release does not know reads as failed", async () => {
  const file = userTurnStateFile(commandState(), "failed-history")
  const keys = ["failed#1", "later#1"]
  await mkdir(dirname(file), { recursive: true })
  await writeFile(
    file,
    `${JSON.stringify({
      handled: keys,
      commands: [],
      rows: [],
      receipt_states: keys.map((key) => [key, "reserved"]),
      attempts: [
        { key: "failed#1", state: "handed", since: 5_000, wrote: "failed", rv: 1 },
        { key: "later#1", state: "handed", since: 5_000, wrote: "a-later-history", rv: 1 },
      ],
    })}\n`,
  )
  const state = userTurnState(file, await readUserTurnState(file))
  expect(keys.map((key) => state.record(key)?.wrote)).toEqual(["failed", "failed"])
})

// Beside a bridge that takes receipts the turn state keeps no record, so it keeps the person's wait
// start of each reservation this process hands over beside its receipt, saved, and a restarted
// process reads it while the reservation stays reserved; the file keeps none for one confirmed
// since. Controls: a save that leaves the wait start out (`P2-receipts-since-unsaved`), and one
// that keeps it for a confirmed reservation (`P2f-receipts-saves-confirmed-since`).
test("beside a bridge that takes receipts, a reservation this process hands over keeps its wait start across a restart while it stays reserved", async () => {
  const file = userTurnStateFile(commandState(), "receipts-handed-since")
  const [held, confirmed] = ["held#1", "confirmed#1"]
  const state = receiptState(file, await readUserTurnState(file))
  await state.handle(held)
  await state.handle(confirmed)
  await state.handOver(held, 5_000)
  await state.handOver(confirmed, 6_000)
  expect([state.handedSince(held), state.handedSince(confirmed)]).toEqual([5_000, 6_000])
  await state.confirmReceipt(confirmed)
  const saved = await readUserTurnState(file)
  expect(saved.handed_since).toEqual([[held, 5_000]])
  const restarted = receiptState(file, saved)
  expect([restarted.handedSince(held), restarted.handedSince(confirmed)]).toEqual([
    5_000,
    undefined,
  ])
})

// The wait start is saved before the line goes out, so a hand-over whose save fails rejects and
// keeps none: no line goes out of it. Control: a failed save that keeps the wait start in memory
// (`P2f-receipts-failed-save-kept`).
test("beside a bridge that takes receipts, a hand-over whose save fails rejects and keeps no wait start", async () => {
  const file = userTurnStateFile(commandState(), "receipts-handed-since-unsaved")
  const key = "unsaved#1"
  const state = receiptState(file, await readUserTurnState(file))
  await state.handle(key)
  await withBlockedStateFile(file, async () => {
    await expect(state.handOver(key, 5_000)).rejects.toThrow()
    expect(state.handedSince(key)).toBeUndefined()
  })
  await state.handle("other#1")
  expect(receiptState(file, await readUserTurnState(file)).handedSince(key)).toBeUndefined()
})
