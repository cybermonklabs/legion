import { expect, test } from "bun:test"
import { existsSync } from "node:fs"
import { appendFile, mkdir, readdir, rm, stat, utimes, writeFile } from "node:fs/promises"
import { join } from "node:path"
import type { SessionAnswer } from "@legion/contracts"
import { sessionDirectory } from "@legion/envoy-client/dispatch-session-directory"
import type { HandledIdentity } from "@legion/envoy-client/host/identity"
import {
  renderSessionAnswers,
  sessionAnswersAfterTakes,
} from "@legion/envoy-client/session-answers"
import { restoreEnvironment } from "@legion/test-fixtures/environment"
import { memoryRoot } from "@legion/test-fixtures/memory-root"
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories"
import { createClaudeHostRecords } from "../src/claude-host-records"
import { createClaudeRecordRuntime, type RecordedOutcome } from "../src/claude-record-delivery"
import { claudeHostRecordsFile } from "../src/claude-session"
import { readRecordedTakes } from "../src/recorded-takes"
import { STATE_FILE_MAX_AGE_MS } from "../src/session-state"
import {
  QUEUED_SUFFIX,
  readTakenMessages,
  recordTakenMessage,
  takenMessagesDirectory,
} from "../src/taken-messages"
import {
  pruneStaleSessionTurns,
  readUserTurnState,
  userTurnState,
  userTurnStateFile,
} from "../src/user-turn-state"
import { recordedTakes } from "./recorded-takes"

restoreEnvironment(["DISPATCH_STATE_DIR"])

const scratch = temporaryDirectories("taken-messages", { root: memoryRoot() })
const SESSION = "session-1"

function dispatchStateIn(directory: string): { readonly DISPATCH_STATE_DIR: string } {
  const env = { DISPATCH_STATE_DIR: join(directory, "dispatch") }
  process.env["DISPATCH_STATE_DIR"] = env.DISPATCH_STATE_DIR
  return env
}

function message(id: string, at: string): SessionAnswer {
  return {
    kind: "message",
    relation: "sent_you_a_message",
    id,
    at,
    author: { kind: "user", id: "person@example.com" },
    text: "same words",
    owner: null,
    ref: null,
    href: "/agents/session-1/live",
    targeted: true,
  }
}

function read(items: readonly SessionAnswer[], now: number, asOf?: string) {
  const options = { now, ...(asOf === undefined ? {} : { asOf }) }
  const rendered = renderSessionAnswers(items, options)
  return { ...rendered, snapshot: { items, options, shown: rendered.shown } }
}

test("takes use private, immutable files and encode both ids without path traversal", async () => {
  const directory = scratch()
  expect(await readTakenMessages(directory, "missing", new Set(["absent"]))).toEqual(new Set())
  const take = { sessionId: "../a", messageId: "../m" }
  const recorded = recordTakenMessage(directory, take)
  expect(existsSync(join(takenMessagesDirectory(directory, take.sessionId), "..%2Fm.taken"))).toBe(
    true,
  )
  await recorded
  await recordTakenMessage(directory, take)
  const markers = takenMessagesDirectory(directory, take.sessionId)
  expect(markers).toBe(join(directory, "turns", "..%2Fa.taken"))
  expect(await readdir(markers)).toEqual(["..%2Fm.taken"])
  expect((await stat(markers)).mode & 0o777).toBe(0o700)
  expect((await stat(join(markers, "..%2Fm.taken"))).mode & 0o777).toBe(0o600)
  expect(await recordedTakes(directory, take.sessionId)).toEqual(new Set([take.messageId]))
  await writeFile(join(markers, "broken.taken"), "not an empty marker")
  expect(
    await readTakenMessages(
      directory,
      take.sessionId,
      new Set([take.messageId, "broken", "absent"]),
    ),
  ).toEqual(new Set([take.messageId]))
  await mkdir(join(markers, "unread.taken"))
  await expect(
    readTakenMessages(directory, take.sessionId, new Set([take.messageId, "unread"])),
  ).rejects.toThrow()
})

test("two processes writing different ids overlap an old turns JSON rewrite without losing any take", async () => {
  const directory = scratch()
  const stateFile = userTurnStateFile(directory, SESSION)
  const legacy = userTurnState(stateFile, await readUserTurnState(stateFile))
  const gate = join(directory, "go")
  const children = ["one", "two"].map((messageId) =>
    Bun.spawn(
      [
        process.execPath,
        "--eval",
        `import {existsSync} from 'node:fs'; import {recordTakenMessage} from ${JSON.stringify(join(import.meta.dir, "../src/taken-messages.ts"))}; while (!existsSync(${JSON.stringify(gate)})) await Bun.sleep(1); await recordTakenMessage(${JSON.stringify(directory)}, ${JSON.stringify({ sessionId: SESSION, messageId })});`,
      ],
      { stdout: "ignore", stderr: "pipe" },
    ),
  )
  try {
    await writeFile(gate, "")
    await legacy.handle("handled-only#1")
    await legacy.delivered("legacy-row", "legacy")
    expect(await Promise.all(children.map((child) => child.exited))).toEqual([0, 0])
    expect(await recordedTakes(directory, SESSION)).toEqual(new Set(["one", "two"]))
    expect((await readUserTurnState(stateFile)).rows).toEqual([
      { row: "legacy-row", message_id: "legacy" },
    ])
    const taken = await recordedTakes(directory, SESSION)
    const source = ["one", "two"].map((id) => message(id, new Date().toISOString()))
    expect(sessionAnswersAfterTakes(read(source, Date.now()), taken).snapshot.items).toEqual(source)
  } finally {
    for (const child of children) child.kill()
    await Promise.all(children.map((child) => child.exited))
  }
})

// If this test fails because it is brittle, delete it.
test("old takes remain valid for fresh and cached cut lists until the entire session is untouched for 30 days", async () => {
  const directory = scratch()
  const env = dispatchStateIn(directory)
  const dispatchState = sessionDirectory(env, SESSION)
  await mkdir(dispatchState, { recursive: true })
  const stateFile = userTurnStateFile(directory, SESSION)
  await userTurnState(stateFile, await readUserTurnState(stateFile)).handle("handled#1")
  await recordTakenMessage(directory, { sessionId: SESSION, messageId: "taken" })
  const markers = takenMessagesDirectory(directory, SESSION)
  const marker = join(markers, "taken.taken")
  const cut = Date.now() - 80 * 3_600_000
  const at = new Date(cut - 1_000).toISOString()
  const unrelated = { ...message("unrelated", at), targeted: false }
  const items = [message("taken", at), unrelated]
  const old = new Date(Date.now() - STATE_FILE_MAX_AGE_MS - 60_000)
  for (const file of [stateFile, marker, markers]) await utimes(file, old, old)
  await writeFile(
    join(dispatchState, "answers.json"),
    JSON.stringify({ as_of: new Date(cut).toISOString(), items }),
  )
  await writeFile(
    join(dispatchState, "answers-refresh.json"),
    JSON.stringify({ snapshot: { items } }),
  )
  await pruneStaleSessionTurns(directory)
  const taken = await recordedTakes(directory, SESSION)
  const fresh = read(items, cut, new Date(cut).toISOString())
  expect(sessionAnswersAfterTakes(fresh, taken).snapshot.items).toEqual(items)
  const cached = {
    ...fresh,
    snapshot: {
      ...fresh.snapshot,
      options: { ...fresh.snapshot.options, cached: { readAt: at, reason: "offline" } },
    },
  }
  expect(sessionAnswersAfterTakes(cached, taken).snapshot.items).toEqual(items)

  const expired = new Date(Date.now() - STATE_FILE_MAX_AGE_MS - 60_000)
  for (const file of [
    stateFile,
    marker,
    markers,
    join(dispatchState, "answers.json"),
    join(dispatchState, "answers-refresh.json"),
  ]) {
    await utimes(file, expired, expired)
  }
  await pruneStaleSessionTurns(directory)
  expect(await recordedTakes(directory, SESSION)).toEqual(new Set())
  expect((await readdir(dispatchState)).sort()).toEqual(["answers-refresh.json", "answers.json"])
  expect(sessionAnswersAfterTakes(fresh, new Set()).snapshot.items).toEqual([unrelated])
  const pastWindow = read(items, cut + 74 * 3_600_000)
  expect(sessionAnswersAfterTakes(pastWindow, new Set()).text).toBeUndefined()
})

for (const fresh of [
  "turns-json",
  "marker",
  "queue-attribution",
  "answers.json",
  "answers-refresh.json",
  "cached-read",
] as const) {
  test(`30-day cleanup keeps a session whose ${fresh} is current`, async () => {
    const directory = scratch()
    const env = dispatchStateIn(directory)
    const dispatchState = sessionDirectory(env, SESSION)
    const turns = userTurnStateFile(directory, SESSION)
    await userTurnState(turns, await readUserTurnState(turns)).handle("handled#1")
    await recordTakenMessage(directory, { sessionId: SESSION, messageId: "taken" })
    const markers = takenMessagesDirectory(directory, SESSION)
    const marker = join(markers, "taken.taken")
    const queued = join(directory, "turns", `${encodeURIComponent(SESSION)}${QUEUED_SUFFIX}`)
    await mkdir(queued)
    const attribution = join(queued, "pending.json")
    await writeFile(attribution, "{}")
    await mkdir(dispatchState, { recursive: true })
    const cache = join(dispatchState, "answers.json")
    const refresh = join(dispatchState, "answers-refresh.json")
    await writeFile(cache, "{}")
    await writeFile(refresh, "{}")
    const old = new Date(Date.now() - STATE_FILE_MAX_AGE_MS - 60_000)
    for (const file of [turns, marker, markers, queued, attribution, cache, refresh]) {
      await utimes(file, old, old)
    }
    const activity =
      fresh === "turns-json"
        ? turns
        : fresh === "marker"
          ? marker
          : fresh === "queue-attribution"
            ? attribution
            : fresh === "answers-refresh.json"
              ? refresh
              : cache
    const now = new Date()
    await utimes(activity, now, fresh === "cached-read" ? old : now)
    await pruneStaleSessionTurns(directory)
    expect(await recordedTakes(directory, SESSION)).toEqual(new Set(["taken"]))
  })
}

const RECORDED = "33333333-3333-4333-8333-333333333333"
const recordedBinding = { sessionId: RECORDED, journalId: RECORDED }

test("recorded takes are the messages the agent got and the commands with a final reply, never one accepted, withdrawn or stopped", async () => {
  const configDir = scratch()
  const transcriptPath = join(configDir, `${RECORDED}.jsonl`)
  await writeFile(transcriptPath, "")
  const runtime = createClaudeRecordRuntime({
    binding: recordedBinding,
    records: createClaudeHostRecords({ binding: recordedBinding, configDir, transcriptPath }),
    now: () => 100,
    storeRetryMs: 1,
    rowPollMs: 1,
  })
  const person = (id: string): HandledIdentity => ({
    sessionId: RECORDED,
    source: "dispatch",
    eventId: `evt-${id}`,
    person: {
      resource: "comment",
      direct: true,
      id,
      attempt: 1,
      mode: "steer",
      target: `session:${RECORDED}`,
    },
  })
  const answer = (id: string, commandOutcome?: "completed" | "not-known") => ({
    kind: "dispatch-answer" as const,
    resource: "comment" as const,
    id,
    attempt: 1,
    confirmedAt: 100,
    ...(commandOutcome === undefined ? {} : { commandOutcome }),
  })
  const imported = (kind: "take" | "command"): RecordedOutcome => ({
    kind: "legacy-unknown",
    shown: "unknown",
    evidence: { kind, source: "turns", fingerprint: "retained" },
  })
  try {
    await runtime.append([
      runtime.record("initialization", { firstUpgradedAt: 1, checkpoint: { sources: [] } }),
      runtime.record("acceptance-attempt", { identity: person("accepted"), acceptedAt: 90 }),
    ])
    const uuid = "55555555-5555-4555-8555-555555555555"
    await runtime.attribute(person("shown"), uuid)
    await appendFile(
      transcriptPath,
      `${JSON.stringify({ type: "user", sessionId: RECORDED, uuid, message: { role: "user", content: "words" } })}\n`,
    )
    const effect = await runtime.find(person("shown"))
    if (effect === undefined) throw new Error("the shown message's row was not found")
    const outcomes: Readonly<Record<string, RecordedOutcome>> = {
      shown: { kind: "conversation", shown: true, effect },
      "side-question": {
        kind: "answered-side-question",
        shown: true,
        answer: answer("side-question"),
      },
      "command-ran": {
        kind: "answered-command",
        shown: false,
        answer: answer("command-ran", "completed"),
      },
      "command-not-known": {
        kind: "answered-command",
        shown: false,
        answer: answer("command-not-known", "not-known"),
      },
      stopped: { kind: "stop-not-known", shown: false, answer: answer("stopped") },
      withdrawn: { kind: "withdrawn", shown: false, reason: "a Stop withdrew the message" },
      "imported-take": imported("take"),
      "imported-command": imported("command"),
    }
    await runtime.append(
      Object.entries(outcomes).map(([id, outcome]) =>
        runtime.record("completion", {
          identity: person(id),
          confirmation: "confirmed",
          outcome,
        }),
      ),
    )
  } finally {
    await runtime.close()
  }
  expect(await readRecordedTakes(configDir, RECORDED)).toEqual(
    new Set(["shown", "side-question", "command-ran", "command-not-known", "imported-take"]),
  )
})

test("the shown card of a comment is a take, for a direct post and for a mention of the session, also beside a missing or empty lock", async () => {
  const configDir = scratch()
  const transcriptPath = join(configDir, `${RECORDED}.jsonl`)
  await writeFile(transcriptPath, "")
  const records = createClaudeHostRecords({ binding: recordedBinding, configDir, transcriptPath })
  const runtime = createClaudeRecordRuntime({ binding: recordedBinding, records, now: () => 100 })
  try {
    for (const [id, direct] of [
      ["post", { direct: true }],
      ["mention", {}],
      ["withdrawn", { direct: true }],
    ] as const) {
      const identity: HandledIdentity = {
        sessionId: RECORDED,
        source: "dispatch",
        eventId: `event-${id}`,
        person: {
          resource: "comment",
          id,
          attempt: 1,
          mode: "aside",
          target: `session:${RECORDED}`,
          ...direct,
        },
      }
      if (id === "withdrawn") {
        await runtime.complete(identity, { kind: "withdrawn", shown: false, reason: "a Stop" })
        continue
      }
      const content = await runtime.card(identity, `envoy:\n  id: event-${id}\n  from: dispatch`)
      const row = {
        type: "user",
        sessionId: RECORDED,
        uuid: id,
        message: { role: "user", content },
      }
      await appendFile(transcriptPath, `${JSON.stringify(row)}\n`)
      const effect = await runtime.find(identity)
      if (effect === undefined) throw new Error("the card's row was not found")
      await runtime.complete(identity, { kind: "conversation", shown: true, effect })
    }
  } finally {
    await runtime.close()
  }
  expect(await readRecordedTakes(configDir, RECORDED)).toEqual(new Set(["post", "mention"]))
  const lock = `${claudeHostRecordsFile(configDir, RECORDED)}.lock`
  await rm(lock)
  expect(await readRecordedTakes(configDir, RECORDED)).toEqual(new Set(["post", "mention"]))
  await writeFile(lock, "")
  expect(await readRecordedTakes(configDir, RECORDED)).toEqual(new Set(["post", "mention"]))
})

test("a session without records has no recorded take, and a lost or damaged store is an error", async () => {
  const configDir = scratch()
  const transcriptPath = join(configDir, `${RECORDED}.jsonl`)
  const file = join(configDir, `envoy-host-records-${RECORDED}.ndjson`)
  await writeFile(transcriptPath, "")
  expect(await readRecordedTakes(configDir, RECORDED)).toEqual(new Set())
  await writeFile(`${file}.lock`, "")
  expect(await readRecordedTakes(configDir, RECORDED)).toEqual(new Set())
  await writeFile(file, "\n")
  expect(await readRecordedTakes(configDir, RECORDED)).toEqual(new Set())
  const records = createClaudeHostRecords({ binding: recordedBinding, configDir, transcriptPath })
  expect((await records.ensureMetadata()).kind).toBe("found")
  await appendFile(file, '{"a record cut short')
  expect(await readRecordedTakes(configDir, RECORDED)).toEqual(new Set())
  await appendFile(file, "\n")
  await expect(readRecordedTakes(configDir, RECORDED)).rejects.toThrow()
  await writeFile(file, "")
  await expect(readRecordedTakes(configDir, RECORDED)).rejects.toThrow(
    "the host records are missing",
  )
  await rm(file)
  await expect(readRecordedTakes(configDir, RECORDED)).rejects.toThrow(
    "the host records are missing",
  )
})
