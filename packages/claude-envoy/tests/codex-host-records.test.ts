import { afterEach, expect, test } from "bun:test"
import {
  appendFileSync,
  mkdirSync,
  readFileSync,
  realpathSync,
  renameSync,
  rmSync,
  symlinkSync,
  unlinkSync,
} from "node:fs"
import { join } from "node:path"
import type { HandledIdentity } from "@legion/envoy-client/host/identity"
import type { ConfirmedHostRecords, HostRead } from "@legion/envoy-client/host/records"
import { recordsConformance } from "@legion/envoy-client/test/host-records-conformance"
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories"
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
  takeInbox,
} from "../src/codex/codex-inbox"
import { findTranscripts } from "../src/codex/codex-transcript"
import { hostFileSteps, withHostFileLock } from "../src/host-file-records"
import {
  compacted,
  type HistoryBase,
  hookContextRow,
  inputRows,
  typedRows,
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

function homes() {
  const root = scratch()
  const home = join(root, "codex-home")
  const state = join(root, "plugin-data")
  for (const directory of [home, state]) mkdirSync(directory)
  const open = (thread: string): CodexHostRecords => {
    const records = createCodexHostRecords({
      binding: { sessionId: thread, journalId: thread },
      codexHome: home,
      stateDirectory: state,
      steps: hostFileSteps(),
      now: () => 3,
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
    words,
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

test("an attempt that an earlier release left as a message and as a comment is taken for a message", async () => {
  const records = homes().open(THREAD)
  const imported = [attemptOf(1), attemptOf(1, undefined, POST)] as const
  await accept(records, [
    [imported[0], 0],
    [imported[1], 0],
  ])
  expect(await records.acceptedIdentity("message-1", "evt-first", 1)).toEqual(imported[0])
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
  expect(rows.map(({ identity }) => identity.words)).toEqual([words])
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
    let outage: "read" | "findRow" | "confirmRow" | "append" | undefined
    let rowSaved = true
    let rebound = false
    let hidden = false
    let shown: HandledIdentity | undefined
    const wrap = (records: CodexHostRecords, activeOnly = false): ConfirmedHostRecords => {
      const fault = (operation: NonNullable<typeof outage>) =>
        rebound || outage === operation
          ? { kind: "unavailable" as const, reason: `isolated ${operation} fault` }
          : undefined
      return {
        capability: "confirmed",
        read: async (address) => fault("read") ?? records.read(address),
        findRow: async (address, identity) =>
          fault("findRow") ??
          (activeOnly && hidden ? { kind: "absent" } : records.findRow(address, identity)),
        confirmRow: async (address, row) =>
          fault("confirmRow") ??
          (rowSaved
            ? records.confirmRow(address, row)
            : { kind: "unavailable", reason: "isolated save boundary" }),
        append: async (address, batch) => fault("append") ?? records.append(address, batch),
      }
    }
    return {
      binding,
      open: () => wrap(open(THREAD)),
      activeSlice: () => wrap(open(THREAD), true),
      async show(identity, saved) {
        const records = open(THREAD)
        found(await records.recordRun(identity, words))
        first.append(...inputRows(words))
        const row = found(await records.findRow(binding, identity))
        shown = identity
        rowSaved = saved
        return { row }
      },
      async saveRows() {
        rowSaved = true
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
        outage = operation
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
      async close() {},
    }
  },
})
