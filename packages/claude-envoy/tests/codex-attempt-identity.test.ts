import { expect, test } from "bun:test"
import { createHash } from "node:crypto"
import {
  mkdirSync,
  readFileSync,
  renameSync,
  rmSync,
  statSync,
  utimesSync,
  writeFileSync,
} from "node:fs"
import { join } from "node:path"
import { decideDelivery } from "@legion/envoy-client/host/identity"
import type { HostRead } from "@legion/envoy-client/host/records"
import { savedFollows } from "@legion/envoy-client/host/saved-follows"
import { SHOWN_BEFORE_UPDATE_REFUSAL } from "@legion/pi-shared/dispatch-user-turn"
import { personIdentity, takeOverClaudeRecords } from "../src/claude-record-takeover"
import { codexHostRecordsFile, createCodexHostRecords } from "../src/codex/codex-host-records"
import { codexInboxDirectory, inboxContext } from "../src/codex/codex-inbox"
import { takeOverCodexRecords } from "../src/codex/codex-record-takeover"
import { hostFileSteps } from "../src/host-file-records"
import { replayStateFile } from "../src/replay-state"
import { recordTakenMessage, takenMarkerName, takenMessagesDirectory } from "../src/taken-messages"
import { userTurnStateFile } from "../src/user-turn-state"
import { codexConversations, hookContextRow, inputRows, turnStarted } from "./codex-record-fixture"
import { writeReplayState } from "./older-replay-state"

const open = codexConversations()
const THREAD = "01a2b5d3-56bd-7681-b489-339810d0ce49"
const MESSAGE = "019c0000-0000-7000-8000-000000000001"
const WORDS = "Please check the release."
const HOUR = 3_600_000
const binding = { sessionId: THREAD, journalId: THREAD }

function attempts(state: string, numbers: readonly number[], others = 0): void {
  mkdirSync(join(state, "turns"), { recursive: true })
  writeFileSync(
    userTurnStateFile(state, THREAD),
    JSON.stringify({
      handled: [
        ...Array.from({ length: others }, (_, n) => `other-${n}#1`),
        ...numbers.map((attempt) => `${MESSAGE}#${attempt}`),
      ],
      commands: [],
      rows: [],
    }),
  )
}

async function mark(state: string, at: number): Promise<void> {
  await recordTakenMessage(state, { sessionId: THREAD, messageId: MESSAGE })
  const file = join(takenMessagesDirectory(state, THREAD), takenMarkerName(MESSAGE))
  utimesSync(file, at / 1_000, at / 1_000)
}

function found<T>(answer: HostRead<T>): T {
  if (answer.kind !== "found") throw new Error(JSON.stringify(answer))
  return answer.value
}

test.each(["numbered hook", "legacy queue", "legacy queue past the list's 1,000"] as const)(
  "an old %s of attempt one does not hide an unshown attempt two after 72 hours",
  async (source) => {
    const run = open(THREAD)
    const journal = run.rollout({ made: 1 })
    const at = Date.now() - 73 * HOUR
    const original = run.person(MESSAGE, WORDS)
    run.dispatch.storesAccepted(original.payload)
    if (source === "legacy queue past the list's 1,000") attempts(run.state, [2], 999)
    else attempts(run.state, [1, 2])
    await mark(run.state, at)
    if (source === "numbered hook") {
      journal.append({
        ...hookContextRow(
          inboxContext([{ content: WORDS, dispatchMessageId: MESSAGE, dispatchAttempt: 1 }]),
        ),
        at,
      })
    } else {
      const digest = createHash("sha256").update(WORDS).digest("hex")
      const directory = join(codexInboxDirectory(run.state, THREAD), "sent")
      const clientId = Bun.randomUUIDv7("hex", at + 50)
      mkdirSync(directory, { recursive: true })
      writeFileSync(
        join(directory, `${digest}.json`),
        JSON.stringify({
          sent: [{ at, clientId, eventId: `event-${MESSAGE}`, dispatchMessageId: MESSAGE }],
        }),
      )
      journal.append(...inputRows(WORDS, clientId, at + 100))
    }
    await run.start(journal)
    const retry = run.person(MESSAGE, WORDS, { attempt: 2 })
    const sent = run.send(retry)
    const shown = await run.nextRun()
    expect(shown.message).toBe(WORDS)
    shown.end()
    journal.append(...inputRows(shown.message, shown.clientId))
    await run.until("the retry's answer", () => sent.isHandled())
    expect(await run.relay(retry)).toBe("done")
    await run.kill()
    await run.start(journal)
    expect(await run.relay(retry)).toBe("done")
    expect(run.queuedRuns()).toBe(1)
    expect(run.dispatch.replies).toEqual([])
  },
)

test("a legacy reader without an attempt index cannot give one take to every recorded attempt", async () => {
  const run = open(THREAD)
  const journal = run.rollout({ made: 1 })
  const at = Date.now() - 73 * HOUR
  attempts(run.state, [1, 2])
  await mark(run.state, at)
  const records = createCodexHostRecords({
    binding,
    codexHome: run.home,
    stateDirectory: run.state,
    transcriptPath: () => journal.path,
    steps: hostFileSteps(),
  })
  try {
    const view = found(
      await takeOverClaudeRecords({
        binding,
        stateDirectory: run.state,
        records: {
          ...records,
          listLegacyRows: async () => ({ kind: "found", value: [] }),
          takenLines: async () => ({
            kind: "found",
            value: { named: new Set([MESSAGE]), unnamed: [], unread: [] },
          }),
        },
      }),
    )
    expect(
      decideDelivery(view, personIdentity(binding, MESSAGE, 1, "steer"), undefined, Date.now())
        .kind,
    ).toBe("handled")
    expect(
      decideDelivery(view, personIdentity(binding, MESSAGE, 2, "aside"), undefined, Date.now())
        .kind,
    ).toBe("unseen")
  } finally {
    await records.close()
  }
})

test("a Retry hidden by an imported line without a take mark tells its sender once across restarts", async () => {
  const run = open(THREAD)
  const journal = run.rollout({ made: 1 })
  attempts(run.state, [1])
  journal.append({
    ...hookContextRow(
      inboxContext([{ content: WORDS, dispatchMessageId: MESSAGE, dispatchAttempt: 1 }]),
    ),
    at: Date.now() - HOUR,
  })
  await run.start(journal)
  await run.kill()
  await run.start(journal)
  const retry = run.person(MESSAGE, WORDS, { attempt: 2, mode: "aside" })
  expect(await run.relay(retry)).toBe("done")
  await run.until("the refusal of the retry", () => run.dispatch.replies.length > 0)
  expect(run.dispatch.replies.map(({ body }) => body.error)).toEqual([SHOWN_BEFORE_UPDATE_REFUSAL])
  expect(await run.relay(retry)).toBe("done")
  expect(run.dispatch.replies).toHaveLength(1)
  await run.kill()
  await run.start(journal)
  expect(await run.relay(retry)).toBe("done")
  expect(run.dispatch.replies).toHaveLength(1)
  expect(run.queuedRuns()).toBe(0)
})

test.each(["queue", "hook"] as const)(
  "a Retry of this build's recovered %s line is hidden without an old-plugin refusal",
  async (source) => {
    const run = open(THREAD)
    const journal = run.rollout({ made: 1 })
    if (source === "hook") journal.append(turnStarted)
    const original = run.person(MESSAGE, WORDS)
    await run.start(journal)
    const sent = run.send(original)
    if (source === "hook") journal.append(hookContextRow(await run.postToolUse()))
    else {
      const shown = await run.nextRun()
      shown.end()
      journal.append(...inputRows(shown.message, shown.clientId))
    }
    await run.until("the original message's saved row", () => sent.isHandled())
    await run.kill()
    rmSync(codexHostRecordsFile(run.state, THREAD))
    await run.start(journal)
    const retry = run.person(MESSAGE, WORDS, { attempt: 2 })
    expect(await run.relay(retry)).toBe("done")
    expect(run.dispatch.replies).toEqual([])
    await run.kill()
    await run.start(journal)
    expect(await run.relay(retry)).toBe("done")
    expect(run.dispatch.replies).toEqual([])
    expect(run.queuedRuns()).toBe(source === "queue" ? 1 : 0)
  },
)

test("unchanged legacy replay bytes on a new inode preserve newer follows and relay position", async () => {
  const run = open(THREAD)
  const journal = run.rollout({ made: 1 })
  const file = replayStateFile(run.state, THREAD)
  const oldTopic = "notifications.team.old.all"
  const newTopic = "notifications.team.new.all"
  const nextTopic = "notifications.team.next.all"
  await writeReplayState(file, {
    ledger: [],
    state: { topics: [oldTopic] },
    consumer: { follows: { [oldTopic]: 1 }, resume: { stream_id: "stream-1", seq: 7 } },
  })
  const store = () =>
    createCodexHostRecords({
      binding,
      codexHome: run.home,
      stateDirectory: run.state,
      transcriptPath: () => journal.path,
      steps: hostFileSteps(),
    })
  let records = store()
  const takeover = () =>
    takeOverCodexRecords({
      binding,
      records,
      stateDirectory: run.state,
      listenerTopics: async () => [],
    })
  try {
    found(await takeover())
    const now = Date.now()
    expect(
      (
        await records.append(binding, [
          {
            ...binding,
            id: crypto.randomUUID(),
            format: 1,
            required: true,
            recordedAt: now,
            kind: "follow-change",
            payload: {
              operation: "change",
              added: { topics: [newTopic], unfollowed: [oldTopic] },
              removed: { topics: [oldTopic] },
            },
          },
          {
            ...binding,
            id: crypto.randomUUID(),
            format: 1,
            required: true,
            recordedAt: now,
            kind: "relay-position",
            payload: {
              consumer: "stream-1",
              sequence: 99,
              follows: { [newTopic]: 10 },
              ended: { [oldTopic]: 11 },
            },
          },
        ])
      ).kind,
    ).toBe("committed")
    const inode = statSync(file).ino
    writeFileSync(`${file}.replacement`, readFileSync(file))
    renameSync(`${file}.replacement`, file)
    expect(statSync(file).ino).not.toBe(inode)
    await records.close()
    records = store()
    const restored = savedFollows(found(await takeover()))
    expect(restored.state).toEqual({ topics: [newTopic], unfollowed: [oldTopic] })
    expect(restored.position).toEqual({
      follows: { [newTopic]: 10 },
      ended: { [oldTopic]: 11 },
      resume: { stream_id: "stream-1", seq: 99 },
    })
    await writeReplayState(file, { ledger: [], state: { topics: [nextTopic] } })
    expect(savedFollows(found(await takeover())).state?.topics).toEqual([nextTopic])
  } finally {
    await records.close()
  }
})
