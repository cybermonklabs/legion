import { afterEach, expect, setSystemTime, spyOn, test } from "bun:test"
import { createHash } from "node:crypto"
import {
  appendFileSync,
  chmodSync,
  mkdirSync,
  readFileSync,
  realpathSync,
  renameSync,
  rmSync,
  symlinkSync,
  unlinkSync,
  utimesSync,
  writeFileSync,
} from "node:fs"
import * as fs from "node:fs/promises"
import { basename, dirname, join } from "node:path"
import { digestOfWords, type HandledIdentity } from "@legion/envoy-client/host/identity"
import type { HostRead, RowReference } from "@legion/envoy-client/host/records"
import { wallClock } from "@legion/envoy-client/native/clock"
import {
  recordsConformance,
  repeatLineConformance,
} from "@legion/envoy-client/test/host-records-conformance"
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories"
import { settled } from "@legion/test-fixtures/wait"
import { fitArgument } from "../src/codex/codex-cli"
import {
  type CodexHostRecords,
  codexHostRecordsFile,
  createCodexHostRecords,
} from "../src/codex/codex-host-records"
import {
  codexInboxDirectory,
  HOOK_CONTEXT_MAX_BYTES,
  inboxContext,
  putInbox,
  recordQueued,
  takeInbox,
} from "../src/codex/codex-inbox"
import { takeOverCodexRecords } from "../src/codex/codex-record-takeover"
import { ancestorRollout } from "../src/codex/codex-rollouts"
import { closeRecordStores } from "../src/codex/codex-server"
import { type CodexSourceReads, codexSourceReads } from "../src/codex/codex-source-reads"
import { findTranscripts } from "../src/codex/codex-transcript"
import { hostFileSteps, withHostFileLock } from "../src/host-file-records"
import { blockedPaths } from "./blocked-paths"
import {
  compacted,
  type HistoryBase,
  hookContextRow,
  inputRows,
  type Rollout,
  toolResultRow,
  typedRows,
  userRow,
  writeRollout,
} from "./codex-record-fixture"

const scratch = temporaryDirectories("codex-host-records")

const THREAD = "01a2b5d3-56bd-7681-b489-339810d0ce49"
const FORK = "01a2b5eb-c405-7902-98a7-2a8fe916f19d"
const BACK = "01a2b5db-0565-7460-a468-dcea635978fe"
const OTHER = "01a2b5e1-9773-7183-b963-f5d38c7c3d98"

const stores: CodexHostRecords[] = []
afterEach(async () => {
  for (const records of stores.splice(0)) await records.close()
})

function homes(now: () => number = () => 3) {
  const root = scratch()
  const home = join(root, "codex-home")
  const state = join(root, "plugin-data")
  for (const directory of [home, state]) mkdirSync(directory)
  const open = (
    thread: string,
    transcriptPath?: () => string | null,
    sourceReads?: CodexSourceReads,
  ): CodexHostRecords => {
    const records = createCodexHostRecords({
      binding: { sessionId: thread, journalId: thread },
      codexHome: home,
      stateDirectory: state,
      steps: hostFileSteps(),
      now,
      ...(transcriptPath === undefined ? {} : { transcriptPath }),
      ...(sourceReads === undefined ? {} : { sourceReads }),
    })
    stores.push(records)
    return records
  }
  return { root, home, state, open }
}

function mail(thread: string, words: string): HandledIdentity {
  return {
    sessionId: thread,
    source: "agent",
    sessionMail: true,
    eventId: "evt-mail",
    sender: "ses_peer",
    wordsDigest: digestOfWords(JSON.stringify([null, words])),
  }
}

const cardOf = (words: string): string =>
  `envoy:\n  id: evt-mail\n  from: ses_peer\n  message: ${words}`

function found<T>(read: HostRead<T>): T {
  if (read.kind !== "found") throw new Error(`expected a found answer, got ${JSON.stringify(read)}`)
  return read.value
}

test("a row names the exact rollout and bytes that hold it, also behind a go-back", async () => {
  const { home, open } = homes()
  const records = open(THREAD)
  const binding = { sessionId: THREAD, journalId: THREAD }
  const identity = mail(THREAD, "the build is green")
  const card = found(await records.prepareCard(identity, cardOf("the build is green")))
  const first = writeRollout(home, { thread: THREAD, made: 1 })
  first.append(...inputRows(card))
  const second = writeRollout(home, { thread: THREAD, made: 2, suffix: BACK, base: first.here() })
  second.append(...typedRows("later words"))

  const row = found(await records.findRow(binding, identity))
  if (row.location.kind !== "bytes") throw new Error("a Codex row is a byte range")
  const { fileId, startByte, endByteExclusive } = row.location
  expect(fileId).toBe(realpathSync(first.path))
  const line = readFileSync(fileId).subarray(startByte, endByteExclusive).toString("utf8")
  expect(line.indexOf("\n")).toBe(line.length - 1)
  expect(JSON.stringify(JSON.parse(line).payload)).toContain(JSON.stringify(card))
  expect(found(await records.confirmRow(binding, row)).row).toEqual(row)
})

test.each([1, 2])(
  "a close that %i of its rollout files refuse tries every file and ends with each refusal",
  async (refusals) => {
    const { home, open } = homes()
    const records = open(THREAD)
    const identity = mail(THREAD, "the build is green")
    const card = found(await records.prepareCard(identity, cardOf("the build is green")))
    const first = writeRollout(home, { thread: THREAD, made: 1 })
    first.append(...inputRows(card))
    const second = writeRollout(home, { thread: THREAD, made: 2, suffix: BACK, base: first.here() })
    second.append(...typedRows("later words"))
    found(await records.findRow({ sessionId: THREAD, journalId: THREAD }, identity))
    first.close()
    second.close()
    const probe = await fs.open(first.path)
    const handles: Pick<fs.FileHandle, "close"> = Object.getPrototypeOf(probe)
    await probe.close()
    const close = handles.close
    const refused = Array.from(
      { length: refusals },
      (_, index) => new Error(`refusal ${index + 1}`),
    )
    const left = [...refused]
    const closes = spyOn(handles, "close").mockImplementation(async function (this: fs.FileHandle) {
      await close.call(this)
      const refusal = left.shift()
      if (refusal !== undefined) throw refusal
    })
    try {
      const closing = records.close()
      if (refusals === 1) await expect(closing).rejects.toBe(refused[0])
      else await expect(closing).rejects.toMatchObject({ errors: refused })
      expect(closes).toHaveBeenCalledTimes(2)
    } finally {
      closes.mockRestore()
    }
  },
)

test("Codex stops waiting at the 250 ms rollout close bound even while a file is still closing", async () => {
  const pending = Promise.withResolvers<void>()
  const failure = Promise.withResolvers<void>()
  const warned: string[] = []
  const fired: number[] = []
  let closed = false
  let returned = false
  const setTimer = wallClock.setTimer
  const timer = spyOn(wallClock, "setTimer").mockImplementation((ms, callback, options) =>
    setTimer(
      ms,
      () => {
        fired.push(ms)
        callback()
      },
      options,
    ),
  )
  try {
    const closing = closeRecordStores(
      [
        { close: () => Promise.reject(new Error("the first file could not close")) },
        {
          close: async () => {
            await pending.promise
            closed = true
          },
        },
      ],
      (line) => {
        warned.push(line)
        failure.resolve()
      },
    ).then(() => {
      returned = true
    })
    await settled("the first close failure to be reported", failure.promise)
    expect(warned).toEqual([expect.stringContaining("the first file could not close")])
    expect(returned).toBe(false)
    expect(fired).toEqual([])
    await settled("the server to stop waiting for the second file", closing)
    expect(fired).toEqual([250])
    expect(closed).toBe(false)
  } finally {
    pending.resolve()
    await pending.promise
    timer.mockRestore()
  }
  expect(closed).toBe(true)
})

test("a found row that then changed is absent, and one whose rollout is gone is unavailable", async () => {
  const { home, open } = homes()
  const records = open(THREAD)
  const binding = { sessionId: THREAD, journalId: THREAD }
  const card = async (words: string) => {
    const identity = mail(THREAD, words)
    return { identity, text: found(await records.prepareCard(identity, cardOf(words))) }
  }
  const first = await card("the build is green")
  const second = await card("the tests are green")
  const rollout = writeRollout(home, { thread: THREAD, made: 1 })
  rollout.append(...inputRows(first.text), ...inputRows(second.text))
  const changed = found(await records.findRow(binding, first.identity))
  const whole = readFileSync(rollout.path, "utf8")
  writeFileSync(rollout.path, whole.replaceAll("the build is green", "the build is GREEN"))
  expect(await records.confirmRow(binding, changed)).toEqual({ kind: "absent" })

  const kept = found(await records.findRow(binding, second.identity))
  unlinkSync(rollout.path)
  expect((await records.confirmRow(binding, kept)).kind).toBe("unavailable")
})

test("a fork imports the marked card its source was shown, though the mark was made with another secret", async () => {
  const { home, open } = homes()
  const words = "the build is green"
  const card = found(await open(THREAD).prepareCard(mail(THREAD, words), cardOf(words)))
  const source = writeRollout(home, { thread: THREAD, made: 1 })
  source.append(...inputRows(card))
  writeRollout(home, { thread: FORK, made: 2, base: source.here(), forkedFrom: THREAD })

  const fork = open(FORK)
  expect(await fork.read({ sessionId: FORK, journalId: FORK })).toEqual({ kind: "absent" })
  const rows = found(await fork.listLegacyRows())
  expect(rows.map(({ identity }) => identity)).toEqual([mail(FORK, words)])
})

const PERSON = { sessionId: THREAD, journalId: THREAD }
const POST = { resource: "comment", direct: true } as const

const attemptOf = (
  number: number,
  eventId?: string,
  kind: { readonly resource: "message" | "comment"; readonly direct?: true } = {
    resource: "message",
  },
): HandledIdentity => ({
  sessionId: THREAD,
  source: "dispatch",
  ...(eventId === undefined ? {} : { eventId }),
  person: {
    ...kind,
    id: "message-1",
    target: `session:${THREAD}`,
    mode: "steer",
    attempt: number,
  },
})

async function accept(
  records: CodexHostRecords,
  accepted: readonly (readonly [identity: HandledIdentity, at: number])[],
): Promise<void> {
  const saved = await records.append(
    PERSON,
    accepted.map(([identity, acceptedAt]) => ({
      format: 1,
      required: true,
      ...PERSON,
      id: crypto.randomUUID(),
      recordedAt: acceptedAt,
      kind: "acceptance-attempt",
      payload: { identity, acceptedAt },
    })),
  )
  expect(saved.kind).toBe("committed")
}

test("a person's message is recorded for the attempt of its own event, also after a Retry of it", async () => {
  const records = homes().open(THREAD)
  const attempts = [attemptOf(1, "evt-first"), attemptOf(2, "evt-retry")] as const
  await accept(records, [
    [attempts[0], 0],
    [attempts[1], 1],
  ])
  expect(await records.acceptedIdentity("message-1", "evt-first")).toEqual(attempts[0])
  expect(await records.acceptedIdentity("message-1", "evt-retry")).toEqual(attempts[1])
  expect(await records.acceptedIdentity("message-1", undefined)).toEqual(attempts[1])
})

test("a kept attempt decides which accepted one a handoff is of, and a mention's comment is none", async () => {
  const records = homes().open(THREAD)
  const posts = [attemptOf(1, undefined, POST), attemptOf(2, undefined, POST)] as const
  await accept(records, [
    [posts[0], 0],
    [posts[1], 1],
    [attemptOf(1, "evt-mention", { resource: "comment" }), 2],
  ])
  expect(await records.acceptedIdentity("message-1", undefined, 1)).toEqual(posts[0])
  expect(await records.acceptedIdentity("message-1", undefined, 2)).toEqual(posts[1])
  expect(await records.acceptedIdentity("message-1", "evt-mention", 3)).toBeUndefined()
  expect(await records.acceptedIdentity("message-1", undefined)).toEqual(posts[1])
})

test.each(
  (["is lost", "names no identity, as an earlier release's"] as const).flatMap((context) =>
    (
      [
        ["message", { resource: "message" }],
        ["direct post", POST],
      ] as const
    ).flatMap(([kind, resource]) =>
      (
        [
          ["with its attempt", 2, 2],
          ["without one", undefined, 1],
        ] as const
      ).map(([form, label, shown]) => [kind, form, context, resource, label, shown] as const),
    ),
  ),
)(
  "a %s in a hook context is found by its label %s, where the hook's own record %s",
  async (_kind, _form, context, resource, label, shown) => {
    const { home, state, open } = homes()
    const records = open(THREAD)
    const now = Date.now()
    const attempts = [attemptOf(1, undefined, resource), attemptOf(2, undefined, resource)] as const
    await accept(records, [
      [attempts[0], now - 60_000],
      [attempts[1], now + 60_000],
    ])
    const item = {
      content: "Ship it.",
      dispatchMessageId: "message-1",
      ...(label === undefined ? {} : { dispatchAttempt: label }),
    }
    if (context !== "is lost") {
      const inbox = codexInboxDirectory(state, THREAD)
      await putInbox(inbox, item)
      expect(await takeInbox(inbox, "hook", HOOK_CONTEXT_MAX_BYTES)).toHaveLength(1)
    }
    writeRollout(home, { thread: THREAD, made: 1 }).append(hookContextRow(inboxContext([item])))
    for (const [index, identity] of attempts.entries()) {
      const row = await records.findRow(PERSON, identity)
      expect(row.kind).toBe(index + 1 === shown ? "found" : "absent")
    }
  },
)

test.each(["a hook", "codex queue"] as const)(
  "the line of a card that the release before this one gave to %s is found by the plugin's own record of it, for its own source, sender and words",
  async (way) => {
    const { home, state, open } = homes()
    const records = open(THREAD)
    const words = "the build is green"
    const item = { content: cardOf(words), eventId: "evt-mail" }
    const at = Date.now()
    writeRollout(home, { thread: THREAD, made: 1 }).append(
      ...(way === "a hook"
        ? [hookContextRow(inboxContext([item]))]
        : inputRows(item.content, Bun.randomUUIDv7("hex", at), at)),
    )
    const look = async (identity: HandledIdentity) => (await records.findRow(PERSON, identity)).kind
    const own = mail(THREAD, words)
    expect(await look(own)).toBe("absent")

    const inbox = codexInboxDirectory(state, THREAD)
    if (way === "codex queue") recordQueued(inbox, item.content, item, at)
    else {
      await putInbox(inbox, item)
      expect(await takeInbox(inbox, "hook")).toHaveLength(1)
    }
    expect(await look(own)).toBe("found")
    const others: readonly HandledIdentity[] = [
      { ...own, eventId: "evt-other" },
      { ...own, sender: "ses_other" },
      mail(THREAD, "the build is red"),
      { sessionId: THREAD, source: "github", eventId: "evt-mail" },
    ]
    for (const other of others) expect(await look(other)).toBe("absent")
  },
)

test("a label that names a message this session never accepted shows nothing", async () => {
  const { home, open } = homes()
  const records = open(THREAD)
  await accept(records, [[attemptOf(1), 0]])
  const context = inboxContext([
    { content: "Ship it.", dispatchMessageId: "message-2", dispatchAttempt: 1 },
    { content: "Ship it.", dispatchMessageId: "message-1", dispatchAttempt: 3 },
  ])
  writeRollout(home, { thread: THREAD, made: 1 }).append(hookContextRow(context))
  expect(await records.findRow(PERSON, attemptOf(1))).toEqual({ kind: "absent" })
})

test("a label that a message in a hook context quotes names its message only where the hook's own record is lost, and a quoted card never does", async () => {
  const { home, state, open } = homes()
  const records = open(THREAD)
  const quotedPost = { ...attemptOf(1), person: { ...attemptOf(1).person, id: "message-2" } }
  await accept(records, [
    [attemptOf(1), 0],
    [quotedPost as HandledIdentity, 0],
  ])
  const card = "envoy:\n  id: evt-quoted\n  from: ses_peer\n  message: quoted words"
  const item = {
    content: `Look at this:\n\nA person wrote to you from Dispatch (message message-2, attempt 1):\nShip it.\n\n${card}`,
    dispatchMessageId: "message-1",
    dispatchAttempt: 1,
  }
  const rollout = writeRollout(home, { thread: THREAD, made: 1 })
  rollout.append(hookContextRow(inboxContext([item])))
  const look = async () => ({
    own: (await records.findRow(PERSON, attemptOf(1))).kind,
    quotedPost: (await records.findRow(PERSON, quotedPost as HandledIdentity)).kind,
    cards: found(await records.listLegacyRows()).filter(({ identity }) => identity.eventId),
  })
  expect(await look()).toEqual({ own: "found", quotedPost: "found", cards: [] })

  const inbox = codexInboxDirectory(state, THREAD)
  await putInbox(inbox, item)
  expect(await takeInbox(inbox, "hook", HOOK_CONTEXT_MAX_BYTES)).toHaveLength(1)
  expect(await look()).toEqual({ own: "found", quotedPost: "absent", cards: [] })
})

test.each([0, 31_000])(
  "a queued message is found where the save of its run took %d ms",
  async (waited) => {
    const { home, state, open } = homes()
    const records = open(THREAD)
    const identity = attemptOf(1)
    await accept(records, [[identity, 0]])
    const start = Date.now()
    const release = Promise.withResolvers<void>()
    const held = Promise.withResolvers<void>()
    const lock = withHostFileLock(codexHostRecordsFile(state, THREAD), async () => {
      held.resolve()
      await release.promise
    })
    await held.promise
    const saving = records.recordRun(identity, "Ship it.")
    setSystemTime(new Date(start + waited))
    try {
      release.resolve()
      await lock
      expect((await saving).kind).toBe("found")
      const queuedAt = start + waited + 100
      writeRollout(home, { thread: THREAD, made: 1 }).append(
        ...inputRows("Ship it.", Bun.randomUUIDv7("hex", queuedAt), queuedAt),
      )
      expect((await records.findRow(PERSON, identity)).kind).toBe("found")
    } finally {
      setSystemTime()
    }
  },
)

test("a card that a person pasted into a later post does not make the 72 hours of its message start again", async () => {
  const hour = 3_600_000
  const start = Date.now() - 100 * hour
  const pastedAt = start + 70 * hour
  const { home, open } = homes(Date.now)
  const records = open(THREAD)
  const card = found(await records.prepareCard(attemptOf(1, "evt-first"), cardOf("Ship it.")))
  const rollout = writeRollout(home, { thread: THREAD, made: 1 })
  rollout.append(...inputRows(card, Bun.randomUUIDv7("hex", start), start))
  const { person } = attemptOf(1)
  const post = { ...attemptOf(1, "evt-post"), person: { ...person, id: "message-2" } }
  setSystemTime(new Date(pastedAt))
  try {
    found(await records.recordRun(post as HandledIdentity, card))
  } finally {
    setSystemTime()
  }
  rollout.append(...inputRows(card, Bun.randomUUIDv7("hex", pastedAt + 100), pastedAt + 100))

  const retryAt = async (hours: number) =>
    (await records.findRepeat(PERSON, attemptOf(2, "evt-retry"), start + hours * hour)).kind
  expect({ at71: await retryAt(71), at80: await retryAt(80) }).toEqual({
    at71: "found",
    at80: "absent",
  })
  expect((await records.findRow(PERSON, post as HandledIdentity)).kind).toBe("found")
})

test("a queue run whose message a later card showed does not take the next message's row", async () => {
  const { home, open } = homes(Date.now)
  const records = open(THREAD)
  const first = attemptOf(1)
  const second = {
    ...first,
    person: { ...attemptOf(1).person, id: "message-2" },
  } as HandledIdentity
  const at = Date.now() - 5_000
  await accept(records, [
    [first, at],
    [second, at],
  ])
  const digest = createHash("sha256").update("Ship it.").digest("hex")
  await records.importRuns([
    { identities: [first], runId: "run-1", at, digest, outcome: "not-known" },
    { identities: [second], runId: "run-2", at: at + 2_000, digest, outcome: "queued" },
  ])
  const card = found(await records.prepareCard(first, "envoy:\n  id: evt-1\n  from: dispatch"))
  writeRollout(home, { thread: THREAD, made: 1 }).append(
    ...inputRows(card, Bun.randomUUIDv7("hex", at + 1_000), at + 1_000),
    userRow("Ship it.", at + 3_000),
  )
  const row = found(await records.findRow(PERSON, second))
  expect(row.person?.runId).toBe("run-2")
})

test("a run that an earlier release queued in either mode hides a Retry in both, for 72 hours from its row", async () => {
  const { home, open } = homes(Date.now)
  const records = open(THREAD)
  const inMode = (mode: "aside" | "steer", attempt: number): HandledIdentity => ({
    sessionId: THREAD,
    source: "dispatch",
    dedupeKey: `agent.${THREAD}.message-1:${mode}`,
    person: { resource: "message", id: "message-1", target: `session:${THREAD}`, mode, attempt },
  })
  const at = Date.now() - 5_000
  const digest = createHash("sha256").update("Ship it.").digest("hex")
  const identities = [inMode("aside", 1), inMode("steer", 1)]
  await records.importRuns([{ identities, runId: "legacy", at, digest, outcome: "not-known" }])
  writeRollout(home, { thread: THREAD, made: 1 }).append(
    ...inputRows("Ship it.", Bun.randomUUIDv7("hex", at + 50), at + 100),
  )
  for (const mode of ["aside", "steer"] as const) {
    const retry = { ...inMode(mode, 2), eventId: `evt-retry-${mode}` }
    const answers = [71, 73].map(async (hours) => {
      const row = await records.findRepeat(PERSON, retry, at + hours * 3_600_000)
      return row.kind
    })
    expect(await Promise.all(answers)).toEqual(["found", "absent"])
  }
})

test("a deleted record file is unavailable, and the rollouts still list its marked card", async () => {
  const { home, state, open } = homes()
  const words = "the build is green"
  const card = found(await open(THREAD).prepareCard(mail(THREAD, words), cardOf(words)))
  writeRollout(home, { thread: THREAD, made: 1 }).append(...inputRows(card))
  unlinkSync(codexHostRecordsFile(state, THREAD))

  const reopened = open(THREAD)
  expect((await reopened.read({ sessionId: THREAD, journalId: THREAD })).kind).toBe("unavailable")
  const rows = found(await reopened.listLegacyRows())
  expect(rows.map(({ identity }) => identity)).toEqual([mail(THREAD, words)])
})

test("a card too long for one argument is found by its mark and imported with its whole words", async () => {
  const { home, state, open } = homes()
  const records = open(THREAD)
  const words = `${"word ".repeat(30_000)}end`
  const card = found(await records.prepareCard(mail(THREAD, words), cardOf(words)))
  const argument = fitArgument(card, join(state, "codex-long-messages"))
  expect(argument.length).toBeLessThan(card.length)
  writeRollout(home, { thread: THREAD, made: 1 }).append(...inputRows(argument))

  const binding = { sessionId: THREAD, journalId: THREAD }
  expect((await records.findRow(binding, mail(THREAD, words))).kind).toBe("found")
  const rows = found(await records.listLegacyRows())
  expect(rows.map(({ identity }) => identity)).toEqual([mail(THREAD, words)])
})

test("a card is found in the line that also holds another hook's context", async () => {
  const { home, open } = homes()
  const records = open(THREAD)
  const words = "the build is green"
  const card = found(await records.prepareCard(mail(THREAD, words), cardOf(words)))
  writeRollout(home, { thread: THREAD, made: 1 }).append({
    type: "response_item",
    payload: {
      type: "message",
      id: "msg_two-hooks",
      role: "developer",
      content: ["Another hook's words.", inboxContext([{ content: card }])].map((text) => ({
        type: "input_text",
        text,
      })),
      internal_chat_message_metadata_passthrough: {
        content_item_kinds: ["hooks.additional_context", "hooks.additional_context"],
      },
    },
  })

  const binding = { sessionId: THREAD, journalId: THREAD }
  expect((await records.findRow(binding, mail(THREAD, words))).kind).toBe("found")
})

const BAD_ANCESTORS: Readonly<Record<string, (home: string, root: string) => HistoryBase>> = {
  "is not there": () => ({ thread_id: THREAD, end_ordinal_exclusive: 1, end_byte_offset: 1 }),
  "leads back to itself": (home) => {
    const loop = (end_byte_offset: number) => {
      const base = { end_ordinal_exclusive: 1, end_byte_offset }
      return [
        writeRollout(home, { thread: THREAD, made: 1, base: { thread_id: OTHER, ...base } }),
        writeRollout(home, { thread: OTHER, made: 2, base: { thread_id: THREAD, ...base } }),
      ] as const
    }
    const [draft, other] = loop(100)
    const { end_byte_offset } = draft.here()
    rmSync(draft.path)
    rmSync(other.path)
    const [thread] = loop(end_byte_offset)
    expect(thread.here().end_byte_offset).toBe(end_byte_offset)
    return thread.here()
  },
  "is a link out of the Codex home": (home, root) => {
    const thread = writeRollout(home, { thread: THREAD, made: 1 })
    const base = thread.here()
    renameSync(thread.path, join(root, "outside.jsonl"))
    symlinkSync(join(root, "outside.jsonl"), thread.path)
    return base
  },
  "is named by a path": () => ({
    thread_id: `../../${THREAD}`,
    end_ordinal_exclusive: 1,
    end_byte_offset: 1,
  }),
}

test.each(Object.keys(BAD_ANCESTORS))(
  "history is unavailable, never absent, where a fork's ancestor %s",
  async (fault) => {
    const { root, home, open } = homes()
    const base = BAD_ANCESTORS[fault]?.(home, root)
    if (base === undefined) throw new Error(`no ancestor for ${fault}`)
    writeRollout(home, { thread: FORK, made: 3, base, forkedFrom: THREAD })
    const binding = { sessionId: FORK, journalId: FORK }
    const row = await open(FORK).findRow(binding, mail(FORK, "the build is green"))
    expect(row.kind).toBe("unavailable")
  },
)

test("a fork waits for a rollout behind it that cannot be read, goes on without it after the limit, and says so once", async () => {
  const { home, open } = homes()
  const source = writeRollout(home, { thread: THREAD, made: 1 })
  writeRollout(home, { thread: FORK, made: 2, base: source.here(), forkedFrom: THREAD })
  rmSync(source.path)
  mkdirSync(source.path)
  const binding = { sessionId: FORK, journalId: FORK }
  const look = async (limitMs: number) => {
    const told: string[] = []
    const reads = codexSourceReads(limitMs, (text) => told.push(text))
    const records = open(FORK, undefined, reads)
    const row = async () => (await records.findRow(binding, mail(FORK, "the build is green"))).kind
    const sources = await records.sourceThreads().catch(() => "unavailable")
    const lines = await records.takenLines()
    const unread = lines.kind === "found" ? lines.value.unread : lines.kind
    return { rows: [await row(), await row()], sources, unread, told }
  }
  expect(await look(Infinity)).toEqual({
    rows: ["unavailable", "unavailable"],
    sources: "unavailable",
    unread: "unavailable",
    told: [],
  })
  expect(await look(0)).toEqual({
    rows: ["absent", "absent"],
    sources: [THREAD],
    unread: [Infinity],
    told: [expect.stringContaining(THREAD), expect.stringContaining(THREAD)],
  })
})

test.each(["the source is deleted", "the first row of the source is damaged"] as const)(
  "a fork whose record names a card behind it takes mail again after the limit where %s",
  async (loss) => {
    const { home, state, open } = homes()
    const isDeleted = loss === "the source is deleted"
    const root = writeRollout(home, { thread: OTHER, made: 1 })
    root.append(userRow(cardOf("the build is green")))
    const source = writeRollout(home, {
      thread: THREAD,
      made: 2,
      base: root.here(),
      forkedFrom: OTHER,
    })
    source.append(...typedRows("later words"))
    writeRollout(home, { thread: FORK, made: 3, base: source.here(), forkedFrom: THREAD })
    const binding = { sessionId: FORK, journalId: FORK }
    const opens = async (records: CodexHostRecords) =>
      await takeOverCodexRecords({
        binding,
        records,
        stateDirectory: state,
        listenerTopics: async () => [],
      })
    const before = open(FORK)
    expect(found(await opens(before)).completions).toHaveLength(1)
    await before.close()

    if (isDeleted) rmSync(source.path)
    else writeFileSync(source.path, readFileSync(source.path, "utf8").replace("{", "x"))
    const next = { ...mail(FORK, "a new one"), eventId: "evt-new" }
    const looks = async (limitMs: number) => {
      const records = open(FORK, undefined, codexSourceReads(limitMs))
      const opened = (await opens(records)).kind
      const row = (await records.findRow(binding, next)).kind
      await records.close()
      return [opened, row]
    }
    expect(await looks(Infinity)).toEqual(["found", isDeleted ? "unavailable" : "absent"])
    expect(await looks(0)).toEqual(["found", "absent"])
  },
)

test("a first row that is put right in place, at its old length, counts at the next look", async () => {
  const { home, open } = homes()
  const binding = { sessionId: FORK, journalId: FORK }
  const identity = mail(FORK, "the build is green")
  const records = open(FORK)
  const card = found(await records.prepareCard(identity, cardOf("the build is green")))
  const root = writeRollout(home, { thread: OTHER, made: 1 })
  root.append(...inputRows(card))
  const source = writeRollout(home, {
    thread: THREAD,
    made: 2,
    base: root.here(),
    forkedFrom: OTHER,
  })
  source.append(...typedRows("a long story ".repeat(1_000)))
  writeRollout(home, { thread: FORK, made: 3, base: source.here(), forkedFrom: THREAD })
  const whole = readFileSync(source.path, "utf8")
  writeFileSync(source.path, whole.replace(OTHER, `!${OTHER.slice(1)}`))
  expect((await records.findRow(binding, identity)).kind).toBe("absent")

  writeFileSync(source.path, whole)
  utimesSync(source.path, new Date(), new Date(Date.now() + 5_000))
  expect((await records.findRow(binding, identity)).kind).toBe("found")
})

test("while the session's record cannot be read, no answer comes from its rollouts alone", async () => {
  const { home, state, open } = homes()
  const records = open(THREAD)
  const words = "the build is green"
  const card = found(await records.prepareCard(mail(THREAD, words), cardOf(words)))
  writeRollout(home, { thread: THREAD, made: 1 }).append(...inputRows(card))
  const kinds = async () => [
    (await records.takenLines()).kind,
    (await records.listLegacyRows()).kind,
  ]
  const disk = blockedPaths()
  disk.block(codexHostRecordsFile(state, THREAD))
  expect(await kinds()).toEqual(["unavailable", "unavailable"])
  disk.release()
  expect(await kinds()).toEqual(["found", "found"])
})

test("a stray file beside the inboxes keeps no hook's row from being read", async () => {
  const { home, state, open } = homes()
  const records = open(THREAD)
  const words = "the build is green"
  const card = found(await records.prepareCard(mail(THREAD, words), cardOf(words)))
  const context = inboxContext([
    { content: card },
    { content: "Ship it.", dispatchMessageId: "019c0000-0000-7000-8000-000000000001" },
  ])
  writeRollout(home, { thread: THREAD, made: 1 }).append(hookContextRow(context))
  const inboxes = dirname(codexInboxDirectory(state, THREAD))
  mkdirSync(inboxes)
  writeFileSync(join(inboxes, "stray"), "")
  const binding = { sessionId: THREAD, journalId: THREAD }
  expect((await records.findRow(binding, mail(THREAD, words))).kind).toBe("found")
})

test("the cards of a copied context wait for an inbox that cannot be read, and go without it after the limit", async () => {
  const { home, state, open } = homes()
  const words = "the build is green"
  const card = found(await open(THREAD).prepareCard(mail(THREAD, words), cardOf(words)))
  const context = inboxContext([
    { content: card },
    { content: "Ship it.", dispatchMessageId: "019c0000-0000-7000-8000-000000000001" },
  ])
  writeRollout(home, { thread: THREAD, made: 1 }).append(hookContextRow(context))
  const unreadable = codexInboxDirectory(state, OTHER)
  mkdirSync(unreadable, { recursive: true })
  symlinkSync("contexts", join(unreadable, "contexts"))
  const binding = { sessionId: THREAD, journalId: THREAD }
  const look = async (limitMs: number) => {
    const records = open(THREAD, undefined, codexSourceReads(limitMs))
    return (await records.findRow(binding, mail(THREAD, words))).kind
  }
  expect([await look(Infinity), await look(0)]).toEqual(["unavailable", "found"])
})

test("every rollout of a thread is found, oldest first, with one made after an earlier look", async () => {
  const { home } = homes()
  const first = writeRollout(home, { thread: THREAD, made: 1 })
  const second = writeRollout(home, { thread: THREAD, made: 2, suffix: BACK, base: first.here() })
  const foreign = writeRollout(home, { thread: OTHER, made: 3 })
  renameSync(foreign.path, foreign.path.replace(OTHER, THREAD))
  expect(await findTranscripts(home, THREAD)).toEqual([first.path, second.path])

  const third = writeRollout(home, { thread: THREAD, made: 4, suffix: OTHER, base: second.here() })
  expect(await findTranscripts(home, THREAD)).toEqual([first.path, second.path, third.path])
})

const QUEUED = "The person's words."

for (const [name, line, rowsOf] of [
  [
    "a card that a queue run gave it",
    "card",
    (card: string, _: HandledIdentity, at: number) =>
      inputRows(card, Bun.randomUUIDv7("hex", at), at),
  ],
  [
    "a card in its hook's row",
    "card",
    (card: string, _: HandledIdentity, at: number) => [
      { ...hookContextRow(inboxContext([{ content: card }])), at },
    ],
  ],
  [
    "a person's words that a queue run gave it",
    "typed",
    (_card: string, _: HandledIdentity, at: number) =>
      inputRows(QUEUED, Bun.randomUUIDv7("hex", at), at),
  ],
  [
    "a person's words in its hook's row",
    "typed",
    (_card: string, { person }: HandledIdentity, at: number) => {
      if (person === undefined) throw new Error("a hook labels a person's message alone")
      const item = {
        content: QUEUED,
        dispatchMessageId: person.id,
        dispatchAttempt: person.attempt,
      }
      return [{ ...hookContextRow(inboxContext([item])), at }]
    },
  ],
] as const) {
  repeatLineConformance({
    name: `Codex, ${name}`,
    line,
    async create() {
      const { home, open } = homes(Date.now)
      const rollout = writeRollout(home, { thread: THREAD, made: 1 })
      return {
        binding: PERSON,
        open: () => open(THREAD),
        async leave(identity, printed, at) {
          const records = open(THREAD)
          let card = printed
          if (line === "card") card = found(await records.prepareCard(identity, printed))
          else {
            await accept(records, [[identity, at - 1]])
            const digest = createHash("sha256").update(QUEUED).digest("hex")
            await records.importRuns([
              { identities: [identity], runId: "run", at: at - 1, digest, outcome: "queued" },
            ])
          }
          rollout.append(...rowsOf(card, identity, at))
        },
      }
    },
  })
}

test("a mark in a tool's output is not the row of its message", async () => {
  const { home, open } = homes()
  const records = open(THREAD)
  const words = "the build is green"
  const card = found(await records.prepareCard(mail(THREAD, words), cardOf(words)))
  writeRollout(home, { thread: THREAD, made: 1 }).append({
    type: "response_item",
    payload: { type: "function_call_output", call_id: "read", output: card },
  })
  expect(await records.findRow(PERSON, mail(THREAD, words))).toEqual({ kind: "absent" })
})

function oldCards(home: string, count: number): readonly [Rollout, Rollout] {
  const cards = Array.from({ length: count }, (_, index) =>
    userRow(`envoy:\n  id: evt-${index}\n  from: ses_peer\n  message: words number ${index}`),
  )
  const first = writeRollout(home, { thread: THREAD, made: 1 })
  first.append(...cards.slice(0, count / 2))
  const second = writeRollout(home, { thread: THREAD, made: 2, suffix: BACK, base: first.here() })
  second.append(...cards.slice(count / 2))
  return [first, second]
}

test("a takeover looks for the thread's rollouts and syncs them no more often for 300 old cards than for 30", async () => {
  const calls = async (count: number) => {
    const { home, state, open } = homes()
    const paths = oldCards(home, count).map(({ path }) => realpathSync(path))
    let looks = 0
    const records = open(THREAD, () => {
      looks += 1
      return null
    })
    const syncs: { mock: { calls: unknown[] } }[] = []
    const { open: openFile } = fs
    const opens = spyOn(fs, "open").mockImplementation(async (...args) => {
      const file = await openFile(...args)
      if (paths.includes(String(args[0]))) syncs.push(spyOn(file, "sync"))
      return file
    })
    try {
      const taken = found(
        await takeOverCodexRecords({
          binding: PERSON,
          records,
          stateDirectory: state,
          listenerTopics: async () => [],
        }),
      )
      expect(taken.completions).toHaveLength(count)
    } finally {
      opens.mockRestore()
    }
    return { looks, syncs: syncs.reduce((sum, { mock }) => sum + mock.calls.length, 0) }
  }
  const few = await calls(30)
  expect(few.syncs).toBe(2)
  expect(await calls(300)).toEqual(few)
})

const BAD_ROWS: Readonly<
  Record<
    string,
    {
      readonly reason: RegExp
      readonly change: (row: RowReference, rollouts: readonly [Rollout, Rollout]) => RowReference
    }
  >
> = {
  "is written over after it was listed": {
    reason: /^Legacy conversation row changed before confirmation$/,
    change: (row, [first]) => {
      const before = readFileSync(first.path, "utf8")
      expect(before).toContain('words number 3"')
      writeFileSync(first.path, before.replace('words number 3"', 'WORDS NUMBER 3"'))
      return row
    },
  },
  "names bytes that no rollout shows": {
    reason: /^Legacy conversation row changed before confirmation$/,
    change: (row) => {
      if (row.location.kind !== "bytes") throw new Error("a Codex row is a byte range")
      return { ...row, location: { ...row.location, digest: "0".repeat(64) } }
    },
  },
  "is in a rollout that is deleted after the listing": {
    reason: /^the Codex rollout .* is gone, so its rows cannot be confirmed$/,
    change: (row, [, second]) => {
      rmSync(second.path)
      return row
    },
  },
}

test.each(Object.keys(BAD_ROWS))(
  "a takeover imports nothing where one of many old cards %s",
  async (fault) => {
    const bad = BAD_ROWS[fault]
    if (bad === undefined) throw new Error(`no row for ${fault}`)
    const { home, state, open } = homes()
    const rollouts = oldCards(home, 60)
    const opened = open(THREAD)
    const records = {
      ...opened,
      async listLegacyRows() {
        const listed = found(await opened.listLegacyRows())
        const card = listed[3]
        if (card === undefined) throw new Error("the rollouts show no fourth card")
        const row = bad.change(card.row, rollouts)
        return { kind: "found" as const, value: listed.with(3, { ...card, row }) }
      },
    }
    const taken = await takeOverCodexRecords({
      binding: PERSON,
      records,
      stateDirectory: state,
      listenerTopics: async () => [],
    })
    expect(taken).toEqual({ kind: "unavailable", reason: expect.stringMatching(bad.reason) })
    expect(await open(THREAD).read(PERSON)).toEqual({ kind: "absent" })
  },
)

const MIB = 1024 * 1024

async function farApart(home: string, records: CodexHostRecords) {
  const rollout = writeRollout(home, { thread: THREAD, made: 1 })
  rollout.append(
    userRow("envoy:\n  id: evt-first\n  from: ses_peer\n  message: first words"),
    toolResultRow("x".repeat(12 * MIB)),
    userRow("envoy:\n  id: evt-last\n  from: ses_peer\n  message: last words"),
    toolResultRow("x".repeat(MIB)),
  )
  const rows = found(await records.listLegacyRows()).map(({ row }) => row)
  expect(rows).toHaveLength(2)
  return { rollout, rows }
}

test("two rows far apart in a rollout are confirmed without a read of what stands between them", async () => {
  const { home, open } = homes()
  const reads: { readonly mock: { readonly calls: readonly (readonly unknown[])[] } }[] = []
  const lengths = () =>
    reads.flatMap(({ mock }) => mock.calls.map(([, , length]) => Number(length)))
  const { open: openFile } = fs
  const opens = spyOn(fs, "open").mockImplementation(async (...args) => {
    const file = await openFile(...args)
    if (String(args[0]).includes("rollout-")) reads.push(spyOn(file, "read"))
    return file
  })
  try {
    const records = open(THREAD)
    const { rows } = await farApart(home, records)
    const listing = lengths().length
    expect(found(await records.confirmRows(PERSON, rows))).toHaveLength(2)
    const confirming = lengths().slice(listing)
    expect(confirming.length).toBeGreaterThan(0)
    expect(confirming.reduce((sum, length) => sum + length, 0)).toBeLessThan(MIB)
  } finally {
    opens.mockRestore()
  }
})

test.each(["first", "last"])(
  "a changed byte in the %s of two rows far apart in a rollout refuses both",
  async (changed) => {
    const { home, open } = homes()
    const records = open(THREAD)
    const { rollout, rows } = await farApart(home, records)
    const before = readFileSync(rollout.path, "utf8")
    writeFileSync(rollout.path, before.replace(`${changed} words`, `${changed} WORDS`))
    expect(await records.confirmRows(PERSON, rows)).toEqual({ kind: "absent" })
  },
)

recordsConformance({
  name: "Codex rollouts and locked file records",
  implementation: "real-adapter",
  family: "files",
  async create() {
    const { home, state, open } = homes()
    const binding = { sessionId: THREAD, journalId: THREAD }
    const recordFile = codexHostRecordsFile(state, THREAD)
    const words = "conformance person words"
    const first = writeRollout(home, { thread: THREAD, made: 1 })
    const beforeRow = first.here()
    const files = {
      read: recordFile,
      append: `${recordFile}.lock`,
      findRow: first.path,
      confirmRow: first.path,
    }
    const disk = blockedPaths()
    let rebound = false
    let hidden = false
    let shown: HandledIdentity | undefined
    return {
      get binding() {
        return rebound ? { sessionId: OTHER, journalId: OTHER } : binding
      },
      open: () => open(THREAD),
      activeSlice() {
        const records = open(THREAD)
        return {
          ...records,
          findRepeat: async (address, identity, at) =>
            hidden ? { kind: "absent" } : records.findRepeat(address, identity, at),
        }
      },
      async show(identity, saved) {
        const records = open(THREAD)
        found(await records.recordRun(identity, words))
        first.append(...inputRows(words))
        const row = found(await records.findRow(binding, identity))
        shown = identity
        if (!saved) disk.block(files.confirmRow)
        return { row }
      },
      async saveRows() {
        disk.release()
      },
      async hideRows() {
        hidden = true
        writeRollout(home, { thread: THREAD, made: 2, suffix: BACK, base: beforeRow }).append(
          compacted,
          ...typedRows("the words after the go-back"),
        )
      },
      async loseRecords() {
        if (shown === undefined) throw new Error("no row was shown before the records were lost")
        const row = found(await open(THREAD).findRow(binding, shown))
        rmSync(recordFile)
        const recovered = await open(THREAD).recoverLegacyRecords([
          {
            format: 1,
            required: true,
            ...binding,
            id: "retained-attribution",
            kind: "person-row",
            recordedAt: 3,
            payload: { identity: shown, row },
          },
          {
            format: 1,
            required: true,
            ...binding,
            id: "recovery-checkpoint",
            kind: "initialization",
            recordedAt: 3,
            payload: {
              firstUpgradedAt: 3,
              checkpoint: {
                sources: [
                  { source: "codex-rollouts", incarnation: row.journal.incarnation, position: 1 },
                ],
              },
            },
          },
        ])
        expect(recovered.kind).toBe("committed")
      },
      outage(operation) {
        disk.release()
        if (operation !== undefined) disk.block(files[operation])
      },
      async injectRaw(line) {
        found(await open(THREAD).ensureMetadata())
        await withHostFileLock(recordFile, async () => appendFileSync(recordFile, line))
      },
      async appendTornTail(fragment) {
        await withHostFileLock(recordFile, async () => appendFileSync(recordFile, fragment))
      },
      async killMutationOwner(fragment) {
        const store = join(import.meta.dir, "..", "src", "host-file-records.ts")
        const owner = Bun.spawn(
          [
            process.execPath,
            "-e",
            `
              import { appendFileSync } from "node:fs"
              import { withHostFileLock } from ${JSON.stringify(store)}
              await withHostFileLock(${JSON.stringify(recordFile)}, async () => {
                appendFileSync(${JSON.stringify(recordFile)}, ${JSON.stringify(fragment)})
                console.log("mutation-held")
                await new Promise(() => {})
              })
            `,
          ],
          { stdout: "pipe", stderr: "inherit" },
        )
        const reader = owner.stdout.getReader()
        try {
          expect(new TextDecoder().decode((await reader.read()).value)).toContain("mutation-held")
        } finally {
          reader.releaseLock()
          owner.kill("SIGKILL")
          await owner.exited
        }
      },
      async rebind() {
        rebound = true
      },
      async close() {
        disk.release()
      },
    }
  },
})

const POD_SESSION = "019c0000-1234-7000-8000-000000000001"
const POD = { sessionId: POD_SESSION, journalId: POD_SESSION }

type Site = Pick<ReturnType<typeof homes>, "home" | "state">

function podRecords({ home, state }: Site, thread: string): CodexHostRecords {
  const records = createCodexHostRecords({
    binding: POD,
    thread,
    codexHome: home,
    stateDirectory: state,
    steps: hostFileSteps(),
  })
  stores.push(records)
  return records
}

async function openPod(site: Site, thread: string): Promise<CodexHostRecords> {
  const records = podRecords(site, thread)
  const options = { binding: POD, records, stateDirectory: site.state }
  found(await takeOverCodexRecords({ ...options, listenerTopics: async () => undefined }))
  return records
}

test("a pod's session finds and confirms its card in the rollout of an older thread", async () => {
  const site = homes()
  const identity = mail(POD_SESSION, "the build is green")
  const first = await openPod(site, THREAD)
  const card = found(await first.prepareCard(identity, cardOf("the build is green")))
  const rollout = writeRollout(site.home, { thread: THREAD, made: 1 })
  rollout.append(...inputRows(card))

  const next = await openPod(site, OTHER)
  const row = found(await next.findRow(POD, identity))
  expect(row.location).toMatchObject({ fileId: realpathSync(rollout.path) })
  expect(found(await next.confirmRow(POD, row)).row).toEqual(row)
})

test("a pod's session finds each person's message of one hook context by the inbox of the thread that showed it", async () => {
  const site = homes()
  await openPod(site, THREAD)
  const identities = ["message-1", "message-2"].map((id): HandledIdentity => {
    const target = `session:${POD_SESSION}`
    const person = { resource: "message", id, attempt: 1, mode: "steer", target } as const
    return { sessionId: POD_SESSION, source: "dispatch", person }
  })
  const items = identities.map((identity) => ({
    content: "Ship it.",
    dispatchMessageId: identity.person?.id ?? "",
    dispatchAttempt: 1,
    identity,
  }))
  const inbox = codexInboxDirectory(site.state, THREAD)
  for (const item of items) await putInbox(inbox, item)
  expect(await takeInbox(inbox, "hook", HOOK_CONTEXT_MAX_BYTES)).toHaveLength(2)
  const context = hookContextRow(inboxContext(items))
  writeRollout(site.home, { thread: THREAD, made: 1 }).append(context)

  const next = await openPod(site, OTHER)
  const kinds = []
  for (const identity of identities) kinds.push((await next.findRow(POD, identity)).kind)
  expect(kinds).toEqual(["found", "found"])
})

async function recordShown(records: CodexHostRecords, identity: HandledIdentity): Promise<void> {
  const effect = found(await records.confirmRow(POD, found(await records.findRow(POD, identity))))
  const saved = await records.append(POD, [
    {
      format: 1,
      required: true,
      ...POD,
      id: crypto.randomUUID(),
      recordedAt: 0,
      kind: "completion",
      payload: {
        identity,
        confirmation: "confirmed",
        outcome: { kind: "conversation", shown: true, effect },
      },
    },
  ])
  expect(saved.kind).toBe("committed")
}

const OLDER_DAMAGE: Readonly<
  Record<
    string,
    readonly [
      damage: (path: string, goesOn: string) => void,
      answer: "absent" | "unavailable",
      named?: string,
    ]
  >
> = {
  "is deleted": [(path) => rmSync(path), "absent"],
  "that the record does not name is deleted": [(path) => rmSync(path), "absent", FORK],
  "that the record does not name cannot be read, and nothing goes on from it": [
    (path, goesOn) => {
      rmSync(goesOn)
      rmSync(path)
      mkdirSync(path)
    },
    "unavailable",
    FORK,
  ],
  "is compressed": [(path) => renameSync(path, `${path}.zst`), "unavailable"],
  "is there without its recorded row": [
    (path) => {
      const whole = readFileSync(path, "utf8")
      writeFileSync(path, whole.slice(0, whole.indexOf("\n") + 1))
    },
    "unavailable",
  ],
  "cannot be read as a file": [
    (path) => {
      rmSync(path)
      mkdirSync(path)
    },
    "unavailable",
  ],
  "names a history that nothing can go on from": [
    (path) => {
      const mode = '"history_mode":"paginated"'
      const damaged = '"history_base":{}'.padEnd(mode.length)
      writeFileSync(path, readFileSync(path, "utf8").replace(mode, damaged))
    },
    "absent",
  ],
}

test.each(Object.keys(OLDER_DAMAGE))(
  "what a pod's session answers about new mail while the rollout of an older thread %s",
  async (name) => {
    const [damage, answer, named = THREAD] = OLDER_DAMAGE[name] ?? []
    if (damage === undefined || answer === undefined) throw new Error(`no damage named ${name}`)
    const site = homes()
    const identity = mail(POD_SESSION, "the build is green")
    const first = await openPod(site, named)
    const card = found(await first.prepareCard(identity, cardOf("the build is green")))
    const source = writeRollout(site.home, { thread: THREAD, made: 1 })
    source.append(...inputRows(card))
    const goesOn = writeRollout(site.home, {
      thread: FORK,
      made: 2,
      base: source.here(),
      forkedFrom: THREAD,
    })
    await recordShown(first, identity)
    await openPod(site, FORK)
    const next = await openPod(site, OTHER)
    const newer = { ...mail(POD_SESSION, "the tests are green"), eventId: "evt-newer" }
    expect((await next.findRow(POD, newer)).kind).toBe("absent")

    damage(source.path, goesOn.path)
    expect((await next.findRow(POD, newer)).kind).toBe(answer)
  },
)

test("a pod's session holds its mail where an older thread has lost a recorded row, though the history of its running thread is broken", async () => {
  const site = homes()
  const identity = mail(POD_SESSION, "the build is green")
  const first = await openPod(site, THREAD)
  const card = found(await first.prepareCard(identity, cardOf("the build is green")))
  const older = writeRollout(site.home, { thread: THREAD, made: 1 })
  older.append(...inputRows(card))
  await recordShown(first, identity)
  const source = writeRollout(site.home, { thread: FORK, made: 2 })
  source.append(...inputRows("asked before the fork"))
  writeRollout(site.home, { thread: OTHER, made: 3, base: source.here(), forkedFrom: FORK })
  writeFileSync(source.path, readFileSync(source.path, "utf8").replace("{", "x"))
  const next = await openPod(site, OTHER)
  const newer = { ...mail(POD_SESSION, "the tests are green"), eventId: "evt-newer" }
  expect((await next.findRow(POD, newer)).kind).toBe("absent")

  const whole = readFileSync(older.path, "utf8")
  writeFileSync(older.path, whole.slice(0, whole.indexOf("\n") + 1))
  expect((await next.findRow(POD, newer)).kind).toBe("unavailable")
})

test("a pod's session holds its mail after a restart where the recorded rollout of its running thread is deleted", async () => {
  const site = homes()
  const identity = mail(POD_SESSION, "the build is green")
  const first = await openPod(site, THREAD)
  const card = found(await first.prepareCard(identity, cardOf("the build is green")))
  const rollout = writeRollout(site.home, { thread: THREAD, made: 1 })
  rollout.append(...inputRows(card))
  await recordShown(first, identity)
  rmSync(rollout.path)

  const restarted = podRecords(site, THREAD)
  await restarted.nameThread()
  const newer = { ...mail(POD_SESSION, "the tests are green"), eventId: "evt-newer" }
  expect((await restarted.findRow(POD, newer)).kind).toBe("unavailable")
})

test.each([
  ["its older thread's rollout, which holds a recorded row", OTHER, undefined],
  ["the rollout that its running thread goes on from", FORK, THREAD],
] as const)(
  "a pod's session holds its mail and names the file where Codex has compressed %s",
  async (_, running, base) => {
    const site = homes()
    const identity = mail(POD_SESSION, "the build is green")
    const first = await openPod(site, THREAD)
    const card = found(await first.prepareCard(identity, cardOf("the build is green")))
    const source = writeRollout(site.home, { thread: THREAD, made: 1 })
    source.append(...inputRows(card))
    if (base !== undefined) {
      writeRollout(site.home, { thread: running, made: 2, base: source.here(), forkedFrom: base })
    }
    await recordShown(first, identity)
    renameSync(source.path, `${source.path}.zst`)

    const next = podRecords(site, running)
    await next.nameThread()
    const newer = { ...mail(POD_SESSION, "the tests are green"), eventId: "evt-newer" }
    expect(await next.findRow(POD, newer)).toMatchObject({
      kind: "unavailable",
      reason: `Codex has compressed the rollout ${source.path}.zst, and this plugin does not read it`,
    })
  },
)

test.each([
  ["compressed", false, "unavailable"],
  ["compressed, with the file that it is made from still there", true, "found"],
] as const)(
  "a pod's session asks about a card that no record names while the older thread that showed it is %s",
  async (_, isBoth, answer) => {
    const site = homes()
    const identity = mail(POD_SESSION, "the build is green")
    const first = await openPod(site, THREAD)
    const card = found(await first.prepareCard(identity, cardOf("the build is green")))
    const source = writeRollout(site.home, { thread: THREAD, made: 1 })
    source.append(...inputRows(card))
    if (isBoth) writeFileSync(`${source.path}.zst`, "")
    else renameSync(source.path, `${source.path}.zst`)

    const next = podRecords(site, OTHER)
    await next.nameThread()
    const row = await next.findRow(POD, identity)
    expect(row.kind).toBe(answer)
    if (row.kind === "unavailable") {
      expect(row.reason).toBe(
        `Codex has compressed the rollout ${source.path}.zst, and this plugin does not read it`,
      )
    }
  },
)

test("a session id that Dispatch allows names a record file", () => {
  expect(codexHostRecordsFile("/state", "pod_1.a")).toBe("/state/codex-host-records/pod_1.a.jsonl")
  expect(() => codexHostRecordsFile("/state", "../pod")).toThrow("valid session id")
})

const SOURCE_DAMAGE: Readonly<
  Record<string, readonly [damage: (path: string) => void, answers: readonly string[]]>
> = {
  "is deleted": [rmSync, ["absent", "absent"]],
  "is compressed": [(path) => renameSync(path, `${path}.zst`), ["unavailable", "unavailable"]],
  "cannot be read": [(path) => chmodSync(path, 0), ["unavailable", "unavailable"]],
  "is archived": [
    (path) => {
      const archive = join(path.slice(0, path.indexOf("/sessions/")), "archived_sessions")
      mkdirSync(archive)
      renameSync(path, join(archive, basename(path)))
    },
    ["found", "absent"],
  ],
}

test.each(Object.keys(SOURCE_DAMAGE))(
  "a pod's session answers alike before and after a restart where the rollout that an older thread goes on from %s",
  async (name) => {
    const site = homes()
    const identity = mail(POD_SESSION, "the build is green")
    const newer = { ...mail(POD_SESSION, "the tests are green"), eventId: "evt-newer" }
    const older = await openPod(site, FORK)
    const card = found(await older.prepareCard(identity, cardOf("the build is green")))
    const source = writeRollout(site.home, { thread: THREAD, made: 1 })
    source.append(...inputRows(card))
    writeRollout(site.home, { thread: FORK, made: 2, base: source.here(), forkedFrom: THREAD })
    const look = async (records: CodexHostRecords): Promise<readonly string[]> => [
      (await records.findRow(POD, identity)).kind,
      (await records.findRow(POD, newer)).kind,
    ]
    const running = await openPod(site, OTHER)
    expect(await look(running)).toEqual(["found", "absent"])

    const [damage, answers] = SOURCE_DAMAGE[name] ?? []
    if (damage === undefined || answers === undefined) throw new Error(`no damage named ${name}`)
    damage(source.path)
    expect(await look(running)).toEqual(answers)
    const restarted = podRecords(site, OTHER)
    await restarted.nameThread()
    expect(await look(restarted)).toEqual(answers)
  },
)

test("a rollout behind another is missing only where both places can be listed", async () => {
  const { home } = homes()
  const { path } = writeRollout(home, { thread: THREAD, made: 1 })
  expect(await ancestorRollout(home, THREAD)).toBe(path)
  expect(await ancestorRollout(home, OTHER)).toBeUndefined()
  chmodSync(dirname(path), 0)
  try {
    await expect(ancestorRollout(home, OTHER)).rejects.toThrow("EACCES")
  } finally {
    chmodSync(dirname(path), 0o700)
  }
})
