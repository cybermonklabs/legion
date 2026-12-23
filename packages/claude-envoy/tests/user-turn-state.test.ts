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

const receiptState = (
  ...[file, restored, now, nativeRows, syncRow]: Parameters<typeof userTurnState>
): ReceiptTurnState =>
  userTurnState(file, restored, now, nativeRows, syncRow, { receiptBridge: true })

const FIRST_ATTEMPT_ROW = {
  "written-message": "42096398-d73f-55df-bf44-becc7e1cc379",
  "another-message": "39fcda3c-ab22-523b-b4eb-b33ea4b2e290",
  withdrawn: "fd60c459-d03b-56a8-a00f-5c72ca868c82",
  own: "5b397565-1c3c-5b92-9044-c096dc30a1c3",
} as const

// If this test fails because it is brittle, delete it.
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

const DELIVERED = {
  attempt: "5a8e2f1c-7d34-4b9a-a6e0-3c1f9b2d4e81",
  tag: "9d2c6a4e-1b7f-4e35-8c09-6f3a2e1d5b74",
  rehanded: "2e7b9f3d-4c1a-4d86-b5e2-8a0c6f9d1e37",
  words: "7c1e5b9a-3f2d-4a68-9e4b-1d7c3a5f8e02",
} as const
const REHANDED_ROW = "b4f81c2e-6a3d-4e97-a0c5-2d9e7f1b3a68"
const SAME_WORDS_ROW = "e3a7d1b5-9c2f-4b60-8d4e-6f0a2c8e1b95"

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

const LIVE_LATER = 2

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
  expect((await readUserTurnState(file)).receipt_states?.length).toBeLessThanOrEqual(
    HANDLED_ATTEMPTS_MAX,
  )
  await resumed.retireReservation("unconfirmed#1")
  expect(userTurnState(file, await readUserTurnState(file)).receiptAttempts()).toEqual([])
})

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

const failedSync: NativeRowSync = {
  sync: async () => "failed",
  held: async () => false,
  holds: async () => false,
  close: async () => undefined,
}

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

const reservedAttempt = (key: string) => ({
  handled: [key],
  commands: [],
  rows: [],
  receipt_states: [[key, "reserved"]] as [string, "reserved"][],
})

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
  await state.handle("other#1")
  expect((await readUserTurnState(file)).receipt_states).toContainEqual(["held#1", "reserved"])
})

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

const unreadTranscript = (rows: readonly string[] = []) => ({
  read: async (): Promise<ReadonlySet<string>> => new Set(rows),
})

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
    await state.handle("other#1")
    expect((await readUserTurnState(file)).unknown_writes).toEqual([unseen])
  })
}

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
  await writeFile(file, `${JSON.stringify({ handled: ["stopped#1"], commands: [], rows: [] })}\n`)
  expect(userTurnState(file, await readUserTurnState(file)).withdrawal("stopped#1")).toBeUndefined()
})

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
  await state.withdraw("newest#1", "withdrawn by a stop of turn t9")
  const saved = await readUserTurnState(file)
  expect(saved.withdrawn).toHaveLength(HANDLED_ATTEMPTS_MAX)
  const resumed = userTurnState(file, saved)
  expect(resumed.withdrawal("held#1")).toBe("")
  expect(resumed.withdrawal("later-0#1")).toBeUndefined()
  expect(resumed.withdrawal("later-1#1")).toBe("")
  expect(resumed.withdrawal("newest#1")).toBe("withdrawn by a stop of turn t9")
  await resumed.confirmReceipt("held#1")
  await resumed.withdraw("after-settling#1", "")
  const settled = userTurnState(file, await readUserTurnState(file))
  expect(settled.withdrawal("held#1")).toBeUndefined()
  expect(settled.withdrawal("after-settling#1")).toBe("")
})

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

async function refuseSaves(file: string): Promise<() => Promise<void>> {
  await rm(file, { force: true })
  await mkdir(file)
  return () => rm(file, { recursive: true })
}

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

for (const [cleared, slug] of [
  ["its refusal confirmed", "refusal"],
  ["its attempt handled with no reservation", "handled"],
] as const) {
  test(`a withdrawal whose Stop duty was cleared, ${cleared}, stays cleared through a thousand later outcomes and a restart`, async () => {
    const key = "cleared#1"
    const file = userTurnStateFile(commandState(), `withdrawn-cleared-${slug}`)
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
      replyHeld: false,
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

const recordAnswer = (state: RecordTurnState, key: string): string => {
  const decision = decide({
    ...state.attemptFacts(key),
    live: NOT_LIVE,
    command: NO_COMMAND,
    card: "none",
    unguardedPane: true,
    replyHeld: false,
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

const MainDeliveredRowSchema = z.object({ row: z.string(), message_id: z.string() })
const MainCommandReceiptSchema = z.enum(["queued", "started", "answered"])
const MainUserTurnStateSchema = z.object({
  handled: z.array(z.string()).default([]),
  commands: z.array(z.tuple([z.string(), MainCommandReceiptSchema])).default([]),
  rows: z.array(MainDeliveredRowSchema).default([]),
})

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

async function savedRecordOf(file: string, key: string) {
  return (await readUserTurnState(file)).attempts?.find((attempt) => attempt.key === key)
}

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

test("a Stop's cover whose Send's bound passes with the write open leaves a mark that keeps the cover and the write's history, and a write that ends unanswered under the cover leaves a mark whose write is unknown, beside its wait start", async () => {
  const file = userTurnStateFile(commandState(), "covered-unanswered")
  const [key, open] = ["covered#1", "open#1"]
  const state = userTurnState(file, await readUserTurnState(file))
  for (const each of [key, open]) {
    await state.handle(each)
    await state.handOver(each, 5_000)
  }
  await state.stopCovered(
    [],
    [key, open].map((each) => ({ key: each, since: 5_000 })),
  )
  await state.coverPastBound(open)
  expect(state.coveredByStop(open)).toBe(true)
  expect(await savedRecordOf(file, open)).toMatchObject({
    state: "cannot-tell",
    cause: "unknown",
    posted: false,
    since: 5_000,
    wrote: "open",
  })
  await state.coverUnanswered(key)
  expect(state.coveredByStop(key)).toBe(false)
  expect(await savedRecordOf(file, key)).toMatchObject({
    state: "cannot-tell",
    cause: "unknown",
    posted: false,
    since: 5_000,
    wrote: "unknown",
  })
})

test("a record keeps its wait start until its answer posts or its own row decides it, and its write history until then too, or for good once it is a cannot-tell answer", async () => {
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
    wrote: "open",
  })
  await state.delivered("row-own", "own", "identity", own)
  expect(state.record(own)).toEqual({ state: "row-by-identity", row: "row-own", named: "attempt" })
})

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
