import { expect, spyOn, test } from "bun:test"
import { createHash } from "node:crypto"
import {
  appendFile,
  mkdir,
  readFile,
  realpath,
  rename,
  rm,
  unlink,
  writeFile,
} from "node:fs/promises"
import { join } from "node:path"
import { legacyAgentSubject } from "@legion/contracts"
import { renderInbound } from "@legion/envoy-client/delivery"
import { addCardMarks, personInputUuid } from "@legion/envoy-client/host/card-correlation"
import { frameIdentity } from "@legion/envoy-client/host/frame-identity"
import {
  decideDelivery,
  digestOfWords,
  type HandledIdentity,
  sayingRepeat,
} from "@legion/envoy-client/host/identity"
import { createDeliveryCoordinator } from "@legion/envoy-client/host/record-delivery"
import {
  type DurableReceipt,
  type HostRecord,
  type HostWrite,
  type RecordPrefixReference,
  type RowReference,
  receiptCoversRow,
} from "@legion/envoy-client/host/records"
import { savedFollows } from "@legion/envoy-client/host/saved-follows"
import {
  recordsConformance,
  repeatLineConformance,
} from "@legion/envoy-client/test/host-records-conformance"
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories"
import { unreadRowPrompt } from "../hooks/mod-protocol"
import { blockedPaths } from "../tests/blocked-paths"
import { storedRow } from "../tests/claude-stored-rows"
import { personSendFrame } from "../tests/dispatch-frames"
import { writeReplayState } from "../tests/older-replay-state"
import { type ClaudeHostRecords, createClaudeHostRecords } from "./claude-host-records"
import type { ClaudeKeeper, ClaudeKeeperSaved } from "./claude-keeper"
import { createClaudeRecordRuntime } from "./claude-record-delivery"
import { personIdentity, takeOverClaudeRecords } from "./claude-record-takeover"
import { withHostFileLock } from "./host-file-records"
import { replayStateFile } from "./replay-state"
import { recordTakenMessage, takenMarkerName, takenMessagesDirectory } from "./taken-messages"
import { userTurnStateFile } from "./user-turn-state"

const temp = temporaryDirectories("claude-host-records-")
const binding = { sessionId: "0c3b6f6e-0000-4000-8000-000000000001", journalId: "journal-a" }
const identity: HandledIdentity = {
  sessionId: binding.sessionId,
  source: "agent",
  eventId: "mail-a",
  sender: "sender",
  wordsDigest: digestOfWords(JSON.stringify([null, "exact words"])),
}
const card = "envoy:\n  id: mail-a\n  from: sender\n  message: exact words"
const olderIdentity: HandledIdentity = {
  ...identity,
  eventId: "mail-b",
  wordsDigest: digestOfWords(JSON.stringify([null, "older words"])),
}
const olderCard = "envoy:\n  id: mail-b\n  from: sender\n  message: older words"
const user = (uuid: string, content: string, extra: object = {}) =>
  JSON.stringify({
    type: "user",
    sessionId: binding.sessionId,
    uuid,
    message: { role: "user", content },
    ...extra,
  }) + "\n"
const modelRow = (uuid: string, extra: object = {}, model = "claude-opus-5-5") =>
  user(uuid, "", {
    type: "assistant",
    message: { role: "assistant", model, content: [{ type: "text", text: "done" }] },
    ...extra,
  })
function chained(...lines: readonly string[]): string {
  let parentUuid: string | null = null
  return lines
    .map((line) => {
      const row = JSON.parse(line) as { readonly uuid: string }
      const written = JSON.stringify({ ...row, parentUuid })
      parentUuid = row.uuid
      return `${written}\n`
    })
    .join("")
}
async function setup() {
  const configDir = temp()
  const project = join(configDir, "projects", "workspace")
  await mkdir(project, { recursive: true })
  const transcriptPath = join(project, `${binding.sessionId}.jsonl`)
  await writeFile(transcriptPath, "")
  return { configDir, transcriptPath }
}

function podKeeper(configDir: string, transcriptPath: string) {
  const saved: { rows: readonly RowReference[]; recordsThrough?: RecordPrefixReference }[] = []
  let outage = false
  let generation = "1"
  const keeper: ClaudeKeeper = {
    async capability() {
      return outage
        ? { kind: "unavailable", reason: "offline" }
        : {
            kind: "ready",
            sessionId: binding.sessionId,
            generation,
            owner: "owner",
            incarnation: "owner:0",
            transcriptFile: transcriptPath,
            recordsFile: join(configDir, `envoy-host-records-${binding.sessionId}.ndjson`),
            unfencedWrite: { id: "rollback", previousByteLen: 0, currentByteLen: 3 },
          }
    },
    async save(request) {
      if (outage) return { kind: "unavailable", reason: "offline" }
      const fileId = await realpath(transcriptPath)
      const bytes = await readFile(fileId)
      for (const row of request.rows) {
        if (row.location.kind !== "bytes") throw new Error("expected byte reference")
        expect(row.location.fileId).toBe(fileId)
        expect(
          createHash("sha256")
            .update(bytes.subarray(row.location.startByte, row.location.endByteExclusive))
            .digest("hex"),
        ).toBe(row.location.digest)
      }
      if (request.recordsThrough !== undefined) {
        const bytes = await readFile(
          join(configDir, `envoy-host-records-${binding.sessionId}.ndjson`),
        )
        expect(
          createHash("sha256")
            .update(bytes.subarray(0, request.recordsThrough.endByteExclusive))
            .digest("hex"),
        ).toBe(request.recordsThrough.digest)
      }
      saved.push(request)
      return {
        kind: "committed",
        ...request,
        generation,
        owner: "owner",
        receipts: request.rows.map((row) => ({
          binding: row.binding,
          journal: row.journal,
          frontier: row.location,
          fence: { kind: "keeper" as const, generation, owner: "owner" },
          ...(request.recordsThrough === undefined
            ? {}
            : { recordsThrough: request.recordsThrough }),
        })),
      }
    },
    async acknowledgeTakeover() {
      return { kind: "committed" }
    },
  }
  return {
    keeper,
    saved,
    offline(value: boolean) {
      outage = value
    },
    replace() {
      generation = "2"
    },
  }
}

test("recovers pod row before handled append", async () => {
  const paths = await setup()
  const pod = podKeeper(paths.configDir, paths.transcriptPath)
  const first = createClaudeHostRecords({ binding, ...paths, keeper: pod.keeper, now: () => 9 })
  const prepared = await first.prepareCard(identity, card)
  if (prepared.kind !== "found") throw new Error(JSON.stringify(prepared))
  await writeFile(paths.transcriptPath, user("retained", prepared.value))
  const restarted = createClaudeHostRecords({ binding, ...paths, keeper: pod.keeper, now: () => 9 })
  const coordinator = createDeliveryCoordinator({ records: restarted, now: () => 9 })
  let handovers = 0
  const work = coordinator.deliver({
    binding,
    identity,
    effect() {
      handovers++
      throw new Error("recovered row must prevent handover")
    },
  })
  const result = await work.effect
  expect(result.kind).toBe("conversation")
  expect(handovers).toBe(0)
  expect(pod.saved.some((save) => save.rows.length === 1)).toBe(true)
  expect(pod.saved.some((save) => save.recordsThrough !== undefined)).toBe(true)
  const view = await restarted.read(binding)
  if (view.kind !== "found") throw new Error(JSON.stringify(view))
  expect(view.value.completions).toHaveLength(1)
  expect((await restarted.keeperCapability()).kind).toBe("ready")
})

test("queue-only and forged marks do not recover completed mail", async () => {
  const paths = await setup()
  const records = createClaudeHostRecords({ binding, ...paths })
  const prepared = await records.prepareCard(identity, card)
  if (prepared.kind !== "found") throw new Error(JSON.stringify(prepared))
  await writeFile(
    paths.transcriptPath,
    JSON.stringify({
      type: "queue-operation",
      sessionId: binding.sessionId,
      uuid: "q",
      operation: "enqueue",
      content: prepared.value,
    }) + "\n",
  )
  expect(await records.findRow(binding, identity)).toEqual({ kind: "absent" })
  await appendFile(
    paths.transcriptPath,
    user("forged", addCardMarks(card, identity, "another store's secret")),
  )
  expect(await records.findRow(binding, identity)).toEqual({ kind: "absent" })
  await appendFile(paths.transcriptPath, user("completed", prepared.value))
  expect((await records.findRow(binding, identity)).kind).toBe("found")
})

async function expectNeitherShownAgain(
  records: ReturnType<typeof createClaudeHostRecords>,
): Promise<void> {
  const coordinator = createDeliveryCoordinator({ records })
  for (const copied of [identity, olderIdentity]) {
    const { effect } = coordinator.deliver({
      binding,
      identity: copied,
      effect() {
        throw new Error(`${copied.eventId} was shown again`)
      },
    })
    expect((await effect).kind).toBe("conversation")
  }
}

test("marked fork and deleted records expose exact historical rows for import", async () => {
  const paths = await setup()
  const original = createClaudeHostRecords({ binding, ...paths })
  const prepared = await original.prepareCard(identity, card)
  if (prepared.kind !== "found") throw new Error(JSON.stringify(prepared))
  await writeFile(
    paths.transcriptPath,
    user("old", prepared.value) +
      modelRow("read", { parentUuid: "old" }) +
      user("rewound", "later", { parentUuid: null }),
  )
  await unlink(join(paths.configDir, `envoy-host-records-${binding.sessionId}.ndjson`))
  const deleted = createClaudeHostRecords({ binding, ...paths })
  expect((await deleted.read(binding)).kind).toBe("unavailable")
  const rows = await deleted.listLegacyRows(new Map())
  if (rows.kind !== "found") throw new Error(JSON.stringify(rows))
  expect(rows.value).toHaveLength(1)
  expect(rows.value[0]?.identity.eventId).toBe("mail-a")
  const fork = await setup()
  await writeFile(
    fork.transcriptPath,
    chained(user("old", prepared.value), user("older", olderCard)),
  )
  const forked = createClaudeHostRecords({ binding, ...fork })
  const imported = await forked.listLegacyRows(new Map())
  if (imported.kind !== "found") throw new Error(JSON.stringify(imported))
  expect(imported.value).toHaveLength(2)
  expect((await forked.read(binding)).kind).toBe("absent")
  const stateDirectory = join(fork.configDir, "state")
  const takeover = await takeOverClaudeRecords({ binding, records: forked, stateDirectory })
  expect(takeover.kind).toBe("found")
  await expectNeitherShownAgain(forked)
})

test("a card that a fork brings after its records began counts while it is in the conversation, and one written later or left by a rewind does not", async () => {
  const sourceBinding = {
    sessionId: "0c3b6f6e-0000-4000-8000-000000000002",
    journalId: "journal-b",
  }
  const { sessionId } = sourceBinding
  const source = createClaudeHostRecords({
    binding: sourceBinding,
    ...(await setup()),
    now: () => 5,
  })
  const marked = await source.prepareCard({ ...identity, sessionId }, card)
  if (marked.kind !== "found") throw new Error(JSON.stringify(marked))
  const paths = await setup()
  await unlink(paths.transcriptPath)
  const fork = createClaudeHostRecords({ binding, ...paths })
  const startedAt = Date.now()
  expect((await fork.append(binding, [])).kind).toBe("committed")
  const at = (ms: number) => ({ timestamp: new Date(startedAt + ms).toISOString() })

  await writeFile(paths.transcriptPath, user("own-prompt", marked.value, at(5_000)))
  expect((await fork.findRow(binding, identity)).kind).toBe("absent")

  await writeFile(
    paths.transcriptPath,
    chained(
      user("start", "Begin.", at(-3_000)),
      user("inherited", marked.value, at(-2_000)),
      user("inherited-older", olderCard, at(-1_000)),
      user("own-prompt", "Go on.", at(5_000)),
    ),
  )
  const copies = () =>
    Promise.all(
      [identity, olderIdentity].map(async (each) => (await fork.findRow(binding, each)).kind),
    )
  expect(await copies()).toEqual(["found", "found"])
  const other = { ...identity, wordsDigest: digestOfWords("other words") }
  expect((await fork.findRow(binding, other)).kind).toBe("absent")

  await appendFile(
    paths.transcriptPath,
    user("rewound", "Go another way.", { ...at(6_000), parentUuid: "start" }),
  )
  expect(await copies()).toEqual(["absent", "absent"])

  await appendFile(
    paths.transcriptPath,
    user("back", "Go on after all.", { ...at(7_000), parentUuid: "own-prompt" }),
  )
  await expectNeitherShownAgain(fork)
})

test("person attribution persists before bytes and matches UUID rather than words", async () => {
  const paths = await setup()
  const person: HandledIdentity = {
    sessionId: binding.sessionId,
    source: "dispatch",
    eventId: "event",
    person: {
      resource: "message",
      id: "019c0000-0000-7000-8000-000000000002",
      target: `session:${binding.sessionId}`,
      mode: "aside",
      attempt: 1,
    },
  }
  const records = createClaudeHostRecords({ binding, ...paths })
  expect((await records.recordPersonAttribution(person, "attributed")).kind).toBe("committed")
  expect(await records.findRow(binding, person)).toEqual({ kind: "absent" })
  await writeFile(paths.transcriptPath, user("wrong", "same words"))
  expect(await records.findRow(binding, person)).toEqual({ kind: "absent" })
  await appendFile(paths.transcriptPath, user("attributed", "same words"))
  const restarted = createClaudeHostRecords({ binding, ...paths })
  const row = await restarted.findRow(binding, person)
  if (row.kind !== "found") throw new Error(JSON.stringify(row))
  expect(row.value.person?.uuid).toBe("attributed")
  expect((await restarted.confirmRow(binding, row.value)).kind).toBe("found")
  if (person.person === undefined) throw new Error("expected person identity")
  const retry = { ...person, eventId: "retry", person: { ...person.person, attempt: 2 } }
  expect(await restarted.findRow(binding, retry)).toEqual({ kind: "absent" })
  const view = await restarted.read(binding)
  if (view.kind !== "found") throw new Error(JSON.stringify(view))
  expect(view.value.personRows.size).toBe(0)
  expect(view.value.completions).toHaveLength(0)
})

test("word-bound person attribution rejects changed words in find, confirm and legacy import, and names the changed row", async () => {
  const paths = await setup()
  const person: HandledIdentity = {
    sessionId: binding.sessionId,
    source: "dispatch",
    eventId: "event-words",
    person: {
      resource: "message",
      id: "019c0000-0000-7000-8000-000000000003",
      target: `session:${binding.sessionId}`,
      mode: "steer",
      attempt: 1,
    },
  }
  const records = createClaudeHostRecords({ binding, ...paths })
  expect(
    (
      await records.recordPersonAttribution(
        person,
        "attributed",
        "ship the release\n![shot](dispatch://INFRA-1/artifact/shot@v1)",
      )
    ).kind,
  ).toBe("committed")
  await writeFile(paths.transcriptPath, user("attributed", "do not ship the release"))
  expect(await records.findRow(binding, person)).toEqual({ kind: "absent" })
  expect((await records.findChangedRow(person)).kind).toBe("found")
  const legacyChanged = await records.listLegacyRows(new Map())
  if (legacyChanged.kind !== "found") throw new Error(JSON.stringify(legacyChanged))
  expect(legacyChanged.value).toEqual([])
  const changed = await records.findChangedRow(person)
  if (changed.kind !== "found") throw new Error(JSON.stringify(changed))
  const view = await records.read(binding)
  if (view.kind !== "found") throw new Error(JSON.stringify(view))
  const saved = [...view.value.personAttributions.values()][0]
  if (saved === undefined) throw new Error("expected saved attribution")
  expect(await records.confirmRow(binding, { ...changed.value, person: saved })).toEqual({
    kind: "absent",
  })

  await writeFile(
    paths.transcriptPath,
    JSON.stringify({
      type: "user",
      sessionId: binding.sessionId,
      uuid: "attributed",
      message: {
        role: "user",
        content: [{ type: "text", text: "ship the release" }, { type: "image" }],
      },
    }) + "\n",
  )
  const matched = await records.findRow(binding, person)
  if (matched.kind !== "found") throw new Error(JSON.stringify(matched))
  expect((await records.confirmRow(binding, matched.value)).kind).toBe("found")
  expect(await records.findChangedRow(person)).toEqual({ kind: "absent" })
  const legacyMatched = await records.listLegacyRows(new Map())
  if (legacyMatched.kind !== "found") throw new Error(JSON.stringify(legacyMatched))
  expect(legacyMatched.value).toHaveLength(1)
})

const sayingRepeatEarlier = (words: string): string =>
  `${words}\nThis may be a repeat: the session ended before it could tell whether you had this message.`

test.each([
  ["with the", "without it", (words: string) => words, sayingRepeat],
  ["without the", "with it", sayingRepeat, (words: string) => words],
  ["with today's", "with an earlier release's", sayingRepeatEarlier, sayingRepeat],
  ["with an earlier release's", "without it", (words: string) => words, sayingRepeatEarlier],
] as const)(
  "a row %s line of a possible repeat is the row of words saved %s",
  async (_, __, saved, stored) => {
    const paths = await setup()
    const records = createClaudeHostRecords({ binding, ...paths })
    const words = "ship the release"
    await records.recordPersonAttribution(personMessage("repeated"), "attributed", saved(words))
    await writeFile(paths.transcriptPath, user("attributed", stored(words)))
    expect((await records.findRow(binding, personMessage("repeated"))).kind).toBe("found")
    expect(await records.findChangedRow(personMessage("repeated"))).toEqual({ kind: "absent" })
  },
)

const SAVED_AT = 1_760_000_000_000
const personMessage = (id: string, attempt = 1): HandledIdentity => ({
  sessionId: binding.sessionId,
  source: "dispatch",
  eventId: `event-${id}-${attempt}`,
  person: {
    resource: "message",
    id,
    target: `session:${binding.sessionId}`,
    mode: "steer",
    attempt,
  },
})
const note = (uuid: string, content: string, at: number, extra: object = {}) =>
  user(uuid, content, {
    isMeta: true,
    origin: { kind: "plugin", name: "claude-envoy" },
    timestamp: new Date(at).toISOString(),
    ...extra,
  })

async function savedNotes(messages: Readonly<Record<string, { words: string; at: number }>>) {
  const paths = await setup()
  let clock = 0
  const records = createClaudeHostRecords({ binding, ...paths, now: () => clock })
  for (const [id, { words, at }] of Object.entries(messages)) {
    clock = at
    expect((await records.recordPersonAttempt(personMessage(id), words)).kind).toBe("committed")
  }
  const uuidOf = async (id: string): Promise<string | undefined> => {
    const row = await records.findRow(binding, personMessage(id))
    if (row.kind === "unavailable") throw new Error(row.reason)
    return row.kind === "found" ? row.value.person?.uuid : undefined
  }
  return { ...paths, records, uuidOf }
}

test("a note whose row has no saved UUID is found by its words, and is saved under its row before it is answered", async () => {
  const f = await savedNotes({ a: { words: "ship it  \r\n\n  today ", at: SAVED_AT } })
  expect(await f.uuidOf("a")).toBeUndefined()
  await writeFile(f.transcriptPath, note("row-a", "ship it  \r\n\n  today ", SAVED_AT))
  const row = await f.records.findRow(binding, personMessage("a"))
  if (row.kind !== "found") throw new Error(JSON.stringify(row))
  expect(row.value.person?.uuid).toBe("row-a")
  expect((await f.records.confirmRow(binding, row.value)).kind).toBe("found")
  const view = await f.records.read(binding)
  if (view.kind !== "found") throw new Error(JSON.stringify(view))
  expect(new Set([...view.value.personAttributions.values()].map(({ uuid }) => uuid))).toEqual(
    new Set(["row-a"]),
  )
})

const later = { timestamp: new Date(SAVED_AT + 1).toISOString() }
test.each([
  ["typed at the terminal", user("row", "ship it", later)],
  [
    "submitted as a prompt of this plugin",
    user("row", "ship it", { ...later, origin: { kind: "plugin", name: "claude-envoy" } }),
  ],
  [
    "of another plugin",
    note("row", "ship it", SAVED_AT + 1, { origin: { kind: "plugin", name: "other" } }),
  ],
  ["older than the save", note("row", "ship it", SAVED_AT - 1)],
  ["with no time", note("row", "ship it", SAVED_AT, { timestamp: undefined })],
  ["with other words", note("row", "ship it now", SAVED_AT + 1)],
])("a row %s is not the row of a saved note", async (_, row) => {
  const f = await savedNotes({ a: { words: "ship it", at: SAVED_AT } })
  await writeFile(f.transcriptPath, row)
  expect(await f.uuidOf("a")).toBeUndefined()
})

test("a card is not the row of a saved note, also where the person's words quote it", async () => {
  const paths = await setup()
  const records = createClaudeHostRecords({ binding, ...paths, now: () => SAVED_AT })
  const prepared = await records.prepareCard(identity, card)
  if (prepared.kind !== "found") throw new Error(JSON.stringify(prepared))
  await records.recordPersonAttempt(personMessage("a"), prepared.value)
  await writeFile(paths.transcriptPath, note("row", prepared.value, SAVED_AT + 1))
  expect(await records.findRow(binding, personMessage("a"))).toEqual({ kind: "absent" })
})

test("equal notes take their rows in order, each row once", async () => {
  const same = "ship it"
  const f = await savedNotes({
    a: { words: same, at: SAVED_AT },
    b: { words: same, at: SAVED_AT + 10 },
    c: { words: same, at: SAVED_AT + 20 },
  })
  await writeFile(
    f.transcriptPath,
    chained(note("row-a", same, SAVED_AT + 5), note("row-c", same, SAVED_AT + 25)),
  )
  expect(await f.uuidOf("c")).toBe("row-c")
  expect(await f.uuidOf("b")).toBeUndefined()
  expect(await f.uuidOf("a")).toBe("row-a")
})

test.each([10, 0])(
  "a row of the millisecond in which the second of two equal notes was saved, %i ms after the first, is the second's",
  async (later) => {
    const words = "ship it"
    const f = await savedNotes({
      a: { words, at: SAVED_AT },
      b: { words, at: SAVED_AT + later },
    })
    await writeFile(f.transcriptPath, note("row", words, SAVED_AT + later))
    expect(await f.uuidOf("a")).toBeUndefined()
    expect(await f.uuidOf("b")).toBe("row")
  },
)

test.each([
  [
    "names the second attempt, saved after the row's own time",
    { messageId: "a", attempt: 2 },
    10,
    "a#2",
  ],
  ["names no attempt, as an earlier release's does", { messageId: "a" }, 10, "a#1"],
  ["names no attempt, in the millisecond of another's note", { messageId: "a" }, 0, "a#2"],
  ["names another message and no attempt", { messageId: "b" }, 0, "b#1"],
  ["is typed by hand", undefined, 10, "a#1"],
] as const)(
  "the one row of equal notes goes to the message of the label that quotes it, and else by its time: a label that %s",
  async (_, label, apart, owner) => {
    const words = "ship it\n\nDispatch message a, attempt 1, the person's own words:"
    const paths = await setup()
    let clock = SAVED_AT
    const records = createClaudeHostRecords({ binding, ...paths, now: () => clock })
    const saved = [
      ["a#1", personMessage("a"), SAVED_AT],
      ["a#2", personMessage("a", 2), SAVED_AT + apart],
      ["b#1", personMessage("b"), SAVED_AT + 2 * apart],
    ] as const
    for (const [, identity, at] of saved) {
      clock = at
      expect((await records.recordPersonAttempt(identity, words)).kind).toBe("committed")
    }
    const quoted = label ?? { messageId: "a", attempt: 2 }
    const prompt = unreadRowPrompt([{ kind: "person", text: words, ...quoted }])
    await writeFile(
      paths.transcriptPath,
      chained(
        note("row", words, SAVED_AT + apart / 2),
        user("pointer", `The claude-envoy plugin sent a message:\n${prompt}`, {
          timestamp: new Date(SAVED_AT + 6).toISOString(),
          ...(label === undefined ? {} : { origin: { kind: "plugin", name: "claude-envoy" } }),
        }),
      ),
    )
    const holders: string[] = []
    for (const [name, identity] of [...saved].reverse()) {
      const row = await records.findRow(binding, identity)
      if (row.kind === "unavailable") throw new Error(row.reason)
      if (row.kind === "found") holders.push(`${name} ${row.value.person?.uuid}`)
    }
    expect(holders).toEqual([`${owner} row`])
  },
)

test("two attempts of one message that one prompt quotes each take their own row", async () => {
  const words = "ship it"
  const paths = await setup()
  const records = createClaudeHostRecords({ binding, ...paths, now: () => SAVED_AT })
  await records.recordPersonAttempt(personMessage("a", 2), words)
  await records.recordPersonAttempt(personMessage("a"), words)
  const quoted = [1, 2].map((attempt) => ({
    kind: "person" as const,
    text: words,
    messageId: "a",
    attempt,
  }))
  const pointer = (uuid: string) =>
    user(uuid, `The claude-envoy plugin sent a message:\n${unreadRowPrompt(quoted)}`, {
      origin: { kind: "plugin", name: "claude-envoy" },
    })
  await writeFile(
    paths.transcriptPath,
    chained(
      note("read-before", words, SAVED_AT - 10),
      note("row-1", words, SAVED_AT),
      note("row-2", words, SAVED_AT),
      pointer("pointer-1"),
      pointer("pointer-2"),
    ),
  )
  for (const attempt of [1, 2]) {
    const row = await records.findRow(binding, personMessage("a", attempt))
    if (row.kind !== "found") throw new Error(JSON.stringify(row))
    expect(row.value.person?.uuid).toBe(`row-${attempt}`)
  }
})

test("two equal notes whose lines follow the prompt that quotes them each take their own row", async () => {
  const words = "ship it"
  const paths = await setup()
  const records = createClaudeHostRecords({ binding, ...paths, now: () => SAVED_AT })
  for (const attempt of [1, 2]) {
    await records.recordPersonAttempt(personMessage("a", attempt), words)
  }
  const { sessionId } = binding
  const attempts = [2, 1]
  const prompt = unreadRowPrompt(
    attempts.map((attempt) => ({ kind: "person", text: words, messageId: "a", attempt })),
  )
  const lines = [
    storedRow("2.1.358", "prompt", { sessionId, uuid: "pointer", text: prompt, at: SAVED_AT }),
    ...attempts.map((attempt) =>
      storedRow("2.1.332", "post", {
        sessionId,
        uuid: `row-${attempt}`,
        text: words,
        at: SAVED_AT + 1,
      }),
    ),
  ]
  await writeFile(paths.transcriptPath, chained(...lines.map((line) => JSON.stringify(line))))
  for (const attempt of attempts) {
    const row = await records.findRow(binding, personMessage("a", attempt))
    if (row.kind !== "found") throw new Error(JSON.stringify(row))
    expect(row.value.person?.uuid).toBe(`row-${attempt}`)
  }
})

test.each([
  ["carried by a request is a row", "carried", { findRow: "found", findHeldRow: "absent" }],
  [
    "left out of the next answer is nowhere",
    "left out",
    { findRow: "absent", findHeldRow: "absent" },
  ],
] as const)("a card that Claude Code held back and %s", async (_, end, after) => {
  const paths = await setup()
  const records = createClaudeHostRecords({ binding, ...paths, now: () => SAVED_AT })
  await records.recordPersonAttempt(personMessage("a", 1), "other words")
  const looks = async () => ({
    findRow: (await records.findRow(binding, identity)).kind,
    findHeldRow: (await records.findHeldRow(identity)).kind,
  })
  const { sessionId } = binding
  const start = user("start", "begin")
  const line = { sessionId, uuid: "row", text: card, at: SAVED_AT }
  const held = JSON.stringify(storedRow("2.1.358", "held", line))
  await writeFile(paths.transcriptPath, chained(start, held))
  expect(await looks()).toEqual({ findRow: "absent", findHeldRow: "found" })

  const next =
    end === "carried"
      ? JSON.stringify(storedRow("2.1.358", "card", line))
      : JSON.stringify({
          type: "assistant",
          sessionId,
          uuid: "answer",
          message: { role: "assistant", content: [{ type: "text", text: "done" }] },
        })
  await writeFile(paths.transcriptPath, chained(start, held, next))
  expect(await looks()).toEqual(after)
})

test("a note that a Stop withdrew takes no row, and one whose Stop left it not known still does", async () => {
  const f = await savedNotes({
    a: { words: "ship it", at: SAVED_AT },
    b: { words: "tell me", at: SAVED_AT + 10 },
  })
  const answer = {
    kind: "dispatch-answer",
    resource: "message",
    id: "b",
    attempt: 1,
    confirmedAt: SAVED_AT,
  } as const
  for (const [id, outcome] of [
    ["a", { kind: "withdrawn", shown: false, reason: "a Stop" }],
    ["b", { kind: "stop-not-known", shown: false, answer }],
  ] as const) {
    const saved = await f.records.append(binding, [
      {
        format: 1,
        required: true,
        ...binding,
        id: `completion-${id}`,
        recordedAt: SAVED_AT,
        kind: "completion",
        payload: { identity: personMessage(id), confirmation: "confirmed", outcome },
      },
    ])
    expect(saved.kind).toBe("committed")
  }
  await writeFile(
    f.transcriptPath,
    note("row-a", "ship it", SAVED_AT + 1) + note("row-b", "tell me", SAVED_AT + 11),
  )
  expect(await f.uuidOf("a")).toBeUndefined()
  expect(await f.uuidOf("b")).toBe("row-b")
})

test("a note that Claude Code refused takes no row", async () => {
  const f = await savedNotes({ a: { words: "ship it", at: SAVED_AT } })
  await f.records.refusePersonAttempt(personMessage("a"))
  await writeFile(f.transcriptPath, note("row", "ship it", SAVED_AT + 1))
  expect(await f.uuidOf("a")).toBeUndefined()
})

test("a person's attempt, refusal and row are each saved once where the store kept them and the answer was lost", async () => {
  const records = createClaudeHostRecords({ binding, ...(await setup()) })
  let saves = 0
  const losing =
    <Input extends unknown[]>(save: (...input: Input) => Promise<HostWrite>) =>
    async (...input: Input): Promise<HostWrite> => {
      const saved = await save(...input)
      saves += 1
      return saves % 2 === 0 ? saved : { kind: "unavailable", reason: "the answer was lost" }
    }
  const runtime = createClaudeRecordRuntime({
    binding,
    records: {
      ...records,
      recordPersonAttempt: losing(records.recordPersonAttempt),
      refusePersonAttempt: losing(records.refusePersonAttempt),
      recordPersonAttribution: losing(records.recordPersonAttribution),
    },
    storeRetryMs: 1,
  })
  try {
    await runtime.attempt(personMessage("a"), "ship it")
    await runtime.attemptRefused(personMessage("a"))
    await runtime.attempt(personMessage("b"), "ship it")
    await runtime.attribute(personMessage("b"), "row", "ship it")
  } finally {
    await runtime.close()
  }
  expect(saves).toBe(8)
  const view = await records.read(binding)
  if (view.kind !== "found") throw new Error(JSON.stringify(view))
  const attributions = view.value.records.flatMap(({ record }) =>
    record?.kind === "person-row" && "attribution" in record.payload
      ? [record.payload.attribution]
      : [],
  )
  expect(attributions.map(({ id, queueOutcome }) => [id, queueOutcome])).toEqual([
    ["a", "not-known"],
    ["a", "refused"],
    ["b", "not-known"],
    ["b", "queued"],
  ])
})

test("a note whose UUID cannot be saved is unavailable, never absent", async () => {
  const paths = await setup()
  const pod = podKeeper(paths.configDir, paths.transcriptPath)
  const records = createClaudeHostRecords({ binding, ...paths, keeper: pod.keeper, now: () => 1 })
  await records.recordPersonAttempt(personMessage("a"), "ship it")
  await writeFile(paths.transcriptPath, note("row", "ship it", 2))
  let looks = 0
  const failing: ClaudeKeeper = {
    ...pod.keeper,
    save: async (request) =>
      request.recordsThrough === undefined || looks === 0
        ? await pod.keeper.save(request)
        : { kind: "unavailable", reason: "offline" },
  }
  const restarted = createClaudeHostRecords({ binding, ...paths, keeper: failing, now: () => 1 })
  expect((await restarted.read(binding)).kind).toBe("found")
  looks += 1
  expect((await restarted.findRow(binding, personMessage("a"))).kind).toBe("unavailable")
})

test("pod outage and replacement never fall back to local confirmation", async () => {
  const paths = await setup()
  const pod = podKeeper(paths.configDir, paths.transcriptPath)
  const records = createClaudeHostRecords({ binding, ...paths, keeper: pod.keeper })
  const prepared = await records.prepareCard(identity, card)
  if (prepared.kind !== "found") throw new Error(JSON.stringify(prepared))
  await writeFile(paths.transcriptPath, user("row", prepared.value))
  const row = await records.findRow(binding, identity)
  if (row.kind !== "found") throw new Error(JSON.stringify(row))
  pod.offline(true)
  expect((await records.confirmRow(binding, row.value)).kind).toBe("unavailable")
  const checkpoint: HostRecord = {
    format: 1,
    required: true,
    ...binding,
    id: "r",
    kind: "relay-position",
    recordedAt: 1,
    payload: { consumer: "c", sequence: 1 },
  }
  expect((await records.append(binding, [checkpoint])).kind).toBe("unavailable")
  pod.offline(false)
  pod.replace()
  expect((await records.confirmRow(binding, row.value)).kind).toBe("unavailable")
})

test.each([
  ["on a person's machine", false],
  ["in a pod", true],
] as const)(
  "%s, a found row that then changed is absent, and one whose transcript is gone is unavailable",
  async (_where, isPod) => {
    const paths = await setup()
    const { keeper } = podKeeper(paths.configDir, paths.transcriptPath)
    const records = createClaudeHostRecords({ binding, ...paths, ...(isPod ? { keeper } : {}) })
    const prepared = await records.prepareCard(identity, card)
    if (prepared.kind !== "found") throw new Error(JSON.stringify(prepared))
    await writeFile(paths.transcriptPath, user("row", prepared.value))
    const row = await records.findRow(binding, identity)
    if (row.kind !== "found") throw new Error(JSON.stringify(row))
    await writeFile(paths.transcriptPath, user("wor", prepared.value))
    expect(await records.confirmRow(binding, row.value)).toEqual({ kind: "absent" })
    await rename(paths.transcriptPath, `${paths.transcriptPath}.away`)
    expect((await records.confirmRow(binding, row.value)).kind).toBe("unavailable")
  },
)

const PLUGIN_ROW = { origin: { kind: "plugin", name: "claude-envoy" }, entrypoint: "cli" }
const midTurnRow = (uuid: string, content: string, extra: object) =>
  JSON.stringify({
    type: "attachment",
    sessionId: binding.sessionId,
    uuid: `${uuid}-attachment`,
    attachment: { type: "queued_command", source_uuid: uuid },
    rendered: [
      {
        content: `<system-reminder>\nThe user sent a new message while you were working:\n${content}\nThis is how Claude Code surfaces messages the user sends mid-turn\n</system-reminder>`,
      },
    ],
    ...extra,
  }) + "\n"

for (const [name, line, row] of [
  ["a card that the mod wrote", "card", user],
  ["a card that a pane took during a turn", "card", midTurnRow],
  ["a person's words", "typed", user],
] as const) {
  repeatLineConformance({
    name: `Claude Code, ${name}`,
    line,
    async create() {
      const paths = await setup()
      return {
        binding,
        open: () => createClaudeHostRecords({ binding, ...paths }),
        async leave(identity, printed, at) {
          const records = createClaudeHostRecords({ binding, ...paths, now: () => at - 1 })
          let content = "the person's words"
          if (line === "card") {
            const prepared = await records.prepareCard(identity, printed)
            if (prepared.kind !== "found") throw new Error(JSON.stringify(prepared))
            content = prepared.value
          } else {
            const saved = await records.recordPersonAttribution(identity, "line", content)
            expect(saved.kind).toBe("committed")
          }
          const extra = {
            timestamp: new Date(at).toISOString(),
            ...(row === midTurnRow ? { entrypoint: "sdk-cli" } : PLUGIN_ROW),
          }
          await appendFile(paths.transcriptPath, row("line", content, extra))
        },
      }
    },
  })
}

test("a mark in a tool's output is not the row of its message", async () => {
  const paths = await setup()
  const records = createClaudeHostRecords({ binding, ...paths })
  const prepared = await records.prepareCard(identity, card)
  if (prepared.kind !== "found") throw new Error(JSON.stringify(prepared))
  const output = [{ type: "tool_result", tool_use_id: "read", content: prepared.value }]
  await writeFile(
    paths.transcriptPath,
    user("tool", "", { message: { role: "user", content: output } }),
  )
  expect(await records.findRow(binding, identity)).toEqual({ kind: "absent" })
})

const oldCards = (count: number): string =>
  Array.from({ length: count }, (_, index) =>
    user(
      `row-${index}`,
      `envoy:\n  id: mail-${index}\n  from: sender\n  message: words number ${index}`,
      { parentUuid: index === 0 ? null : `row-${index - 1}` },
    ),
  ).join("")

const podTakeover = (
  paths: { readonly configDir: string; readonly transcriptPath: string },
  keeper: ClaudeKeeper,
) =>
  takeOverClaudeRecords({
    binding,
    records: createClaudeHostRecords({ binding, ...paths, keeper }),
    stateDirectory: join(paths.configDir, "state"),
    keeper,
    listenerTopics: async () => [],
    now: () => 9,
  })

test("a takeover of 400 old cards in a pod asks its keeper four times, and never for more rows than it can read back well within its limit for one save", async () => {
  const asks = async (count: number) => {
    const paths = await setup()
    await writeFile(paths.transcriptPath, oldCards(count))
    const pod = podKeeper(paths.configDir, paths.transcriptPath)
    const capability = spyOn(pod.keeper, "capability")
    const taken = await podTakeover(paths, pod.keeper)
    if (taken.kind !== "found") throw new Error(JSON.stringify(taken))
    expect(taken.value.completions).toHaveLength(count)
    return {
      capabilities: capability.mock.calls.length,
      rows: pod.saved.map(({ rows }) => rows.length).filter((rows) => rows !== 0),
    }
  }
  const few = await asks(100)
  const many = await asks(400)
  expect(many.capabilities).toBe(few.capabilities)
  expect(many.rows).toEqual([128, 128, 128, 16])
})

test("a takeover with long paths sends its rows in requests far below the 4 MiB that a keeper reads, and each card has its own receipt", async () => {
  const configDir = temp()
  const long = Array.from({ length: 12 }, () => "é".repeat(120))
  const project = join(configDir, "projects", ...long)
  await mkdir(project, { recursive: true })
  const transcriptPath = join(project, `${binding.sessionId}.jsonl`)
  const count = 500
  await writeFile(transcriptPath, oldCards(count))
  const pod = podKeeper(configDir, transcriptPath)
  const taken = await podTakeover({ configDir, transcriptPath }, pod.keeper)
  if (taken.kind !== "found") throw new Error(JSON.stringify(taken))

  const requests = pod.saved.filter(({ rows }) => rows.length !== 0)
  const sizes = requests.map((request) => Buffer.byteLength(JSON.stringify(request)))
  expect(Math.max(...sizes)).toBeLessThan(1024 * 1024)
  expect(sizes.length).toBeGreaterThan(1)
  expect(sizes.length).toBeLessThan(count / 5)

  const covered = taken.value.completions.map(({ identity, outcome }) => {
    if (outcome.kind !== "conversation" || !("effect" in outcome)) throw new Error(outcome.kind)
    const { receipt, row } = outcome.effect
    expect(receiptCoversRow(receipt, row)).toBe(true)
    expect(receipt.fence).toEqual({ kind: "keeper", generation: "1", owner: "owner" })
    return [identity.eventId, row] as const
  })
  expect(covered.map(([eventId]) => eventId)).toEqual(
    Array.from({ length: count }, (_, index) => `mail-${index}`),
  )
  expect(requests.flatMap(({ rows }) => rows)).toEqual(covered.map(([, row]) => row))
})

const HOUR = 3_600_000
const SHOWN_AT = Date.parse("2026-12-24T00:00:00Z")
const SAME = "44444444-4444-4444-8444-444444444444"
const OTHER = "55555555-5555-4555-8555-555555555555"
const inbound = (eventId: string, source: string, fields: object): string =>
  JSON.stringify({
    event_id: eventId,
    source,
    topic: legacyAgentSubject(binding.sessionId),
    issued_at: SHOWN_AT,
    payload_summary: "CI passed on the head",
    ...fields,
  })
const OLDER_SENDERS: Readonly<Record<string, (eventId: string, name: string) => string>> = {
  GitHub: (eventId, name) =>
    inbound(eventId, "github", { source_event_id: name, dedupe_key: `github.${name}` }),
  Slack: (eventId, name) =>
    inbound(eventId, "slack", { source_event_id: name, dedupe_key: `slack.${name}` }),
  "another agent": (eventId, name) =>
    inbound(eventId, "agent", { source_session: "ses_peer", dedupe_key: `publish.${name}` }),
  "a person on Dispatch": (eventId, name) =>
    personSendFrame({
      session: binding.sessionId,
      eventId,
      messageId: name,
      body: "Look at the tests.",
      attempt: eventId === "first-envelope" ? 1 : 2,
    }),
}

test.each([
  ["GitHub", "handled"],
  ["Slack", "handled"],
  ["another agent", "handled"],
  ["a person on Dispatch", "unseen"],
] as const)(
  "a card of %s that an earlier release showed hides its event under another envelope id for 72 hours after its line, and then it is %s",
  async (sender, later) => {
    const raw = OLDER_SENDERS[sender]
    if (raw === undefined) throw new Error(`no frame of ${sender}`)
    const { sessionId } = binding
    const rendered = (eventId: string, name: string) =>
      renderInbound(raw(eventId, name), sessionId, legacyAgentSubject(sessionId))
    const { content, envelope } = rendered("first-envelope", SAME)
    const key = envelope?.dedupe_key
    if (key === undefined) throw new Error("the older envelope has no key")
    const paths = await setup()
    const timestamp = new Date(SHOWN_AT).toISOString()
    await writeFile(paths.transcriptPath, user("older", content, { timestamp }))
    const stateDirectory = join(paths.configDir, "state")
    await writeReplayState(replayStateFile(stateDirectory, sessionId), {
      ledger: [{ event_id: "first-envelope", dedupe_key: key, at: SHOWN_AT }],
    })
    const taken = await takeOverClaudeRecords({
      binding,
      records: createClaudeHostRecords({ binding, ...paths }),
      stateDirectory,
      now: () => SHOWN_AT + 2 * HOUR,
    })
    if (taken.kind !== "found") throw new Error(JSON.stringify(taken))

    const decided = (eventId: string, name: string, at: number) =>
      decideDelivery(
        taken.value,
        frameIdentity(sessionId, rendered(eventId, name), "mail:1"),
        undefined,
        at,
      ).kind
    expect({
      again: decided("second-envelope", SAME, SHOWN_AT + 71 * HOUR),
      later: decided("second-envelope", SAME, SHOWN_AT + 73 * HOUR),
      other: decided("third-envelope", OTHER, SHOWN_AT + 71 * HOUR),
    }).toEqual({ again: "handled", later, other: "unseen" })
  },
)

const OLDER_TOPIC = "notifications.team.old.all"
const WHOLE_STATE = { topics: [OLDER_TOPIC], noted: "handled", isMarkKnown: true }
const OLDER_FILES = {
  "list of deliveries": {
    path: (state: string) => replayStateFile(state, binding.sessionId),
    without: { ...WHOLE_STATE, topics: undefined },
  },
  "list of attempts": {
    path: (state: string) => userTurnStateFile(state, binding.sessionId),
    without: { ...WHOLE_STATE, noted: "unseen", isMarkKnown: false },
  },
  "mark of a taken message": {
    path: (state: string) =>
      join(takenMessagesDirectory(state, binding.sessionId), takenMarkerName(SAME)),
    without: { ...WHOLE_STATE, isMarkKnown: false },
  },
} as const

for (const older of Object.keys(OLDER_FILES) as (keyof typeof OLDER_FILES)[]) {
  test.each(["is gone", "is damaged", "cannot be read once"] as const)(
    `the first start where the earlier release's ${older} %s`,
    async (state) => {
      const { path, without } = OLDER_FILES[older]
      const paths = await setup()
      const { sessionId } = binding
      const stateDirectory = join(paths.configDir, "state")
      await writeFile(paths.transcriptPath, user("noted-row", "Look at the tests."))
      await writeReplayState(replayStateFile(stateDirectory, sessionId), {
        ledger: [],
        state: { topics: [OLDER_TOPIC] },
      })
      await recordTakenMessage(stateDirectory, { sessionId, messageId: SAME })
      await writeFile(
        userTurnStateFile(stateDirectory, sessionId),
        JSON.stringify({
          handled: [`${OTHER}#1`, `${SAME}#1`],
          commands: [],
          rows: [{ row: "noted-row", message_id: OTHER }],
        }),
      )
      const start = () =>
        takeOverClaudeRecords({
          binding,
          records: createClaudeHostRecords({ binding, ...paths }),
          stateDirectory,
          now: () => SHOWN_AT,
        })
      const file = path(stateDirectory)
      if (state === "is gone") await rm(file)
      else if (state === "is damaged") await writeFile(file, "{")
      else {
        const disk = blockedPaths()
        disk.block(file)
        expect((await start()).kind).toBe("unavailable")
        disk.release()
      }

      const opened = await start()
      expect(opened.kind).toBe("found")
      if (opened.kind !== "found") return
      const noted = personIdentity(binding, OTHER, 1, "steer")
      expect<unknown>({
        topics: savedFollows(opened.value).state?.topics,
        noted: decideDelivery(opened.value, noted, undefined, SHOWN_AT).kind,
        isMarkKnown: [...opened.value.attempts.values()].some(
          ({ payload }) => payload.takenAt !== undefined,
        ),
      }).toEqual(state === "cannot be read once" ? WHOLE_STATE : without)
    },
  )
}

const lastReceipt = (
  saved: ClaudeKeeperSaved,
  change: (receipt: DurableReceipt) => DurableReceipt,
): ClaudeKeeperSaved => ({
  ...saved,
  receipts: saved.receipts.map((receipt, index) =>
    index === saved.receipts.length - 1 ? change(receipt) : receipt,
  ),
})

const WRONG_ANSWERS: Readonly<Record<string, (saved: ClaudeKeeperSaved) => ClaudeKeeperSaved>> = {
  "another generation": (saved) => ({ ...saved, generation: "2" }),
  "another owner": (saved) => ({ ...saved, owner: "other" }),
  "one row less": (saved) => ({ ...saved, rows: saved.rows.slice(1) }),
  "no receipt for its last row": (saved) => ({ ...saved, receipts: saved.receipts.slice(0, -1) }),
  "a receipt of other bytes": (saved) =>
    lastReceipt(saved, (receipt) => ({
      ...receipt,
      frontier: { ...receipt.frontier, digest: "0".repeat(64) } as DurableReceipt["frontier"],
    })),
  "a receipt of another generation": (saved) =>
    lastReceipt(saved, (receipt) => ({
      ...receipt,
      fence: { kind: "keeper", generation: "2", owner: "owner" },
    })),
  "a receipt of another owner": (saved) =>
    lastReceipt(saved, (receipt) => ({
      ...receipt,
      fence: { kind: "keeper", generation: "1", owner: "other" },
    })),
}

test.each(Object.keys(WRONG_ANSWERS))(
  "a takeover imports nothing where the keeper's answer about its last rows names %s",
  async (fault) => {
    const wrong = WRONG_ANSWERS[fault]
    if (wrong === undefined) throw new Error(`no answer for ${fault}`)
    const paths = await setup()
    const count = 200
    const cards = oldCards(count)
    await writeFile(paths.transcriptPath, cards)
    const pod = podKeeper(paths.configDir, paths.transcriptPath)
    const taken = await podTakeover(paths, {
      ...pod.keeper,
      async save(request) {
        const answer = await pod.keeper.save(request)
        const last = request.rows.at(-1)?.location
        return answer.kind === "committed" &&
          last?.kind === "bytes" &&
          last.endByteExclusive === Buffer.byteLength(cards)
          ? wrong(answer)
          : answer
      },
    })
    expect(taken).toEqual({
      kind: "unavailable",
      reason: "Claude keeper returned a different conversation receipt",
    })
    expect(pod.saved.flatMap(({ rows }) => rows)).toHaveLength(count)
    const reopened = createClaudeHostRecords({ binding, ...paths, keeper: pod.keeper })
    expect(await reopened.read(binding)).toEqual({ kind: "absent" })
  },
)

recordsConformance({
  name: "Claude transcript and locked file records",
  implementation: "real-adapter",
  family: "files",
  async create() {
    const paths = await setup()
    const recordFile = join(paths.configDir, `envoy-host-records-${binding.sessionId}.ndjson`)
    const files = {
      read: recordFile,
      append: `${recordFile}.lock`,
      findRow: paths.transcriptPath,
      confirmRow: paths.transcriptPath,
    }
    const disk = blockedPaths()
    let rebound = false
    let hidden = false
    let lastIdentity: HandledIdentity | undefined
    const open = () => createClaudeHostRecords({ binding, ...paths, now: () => 3 })
    return {
      get binding() {
        return rebound ? { sessionId: "after-a-clear", journalId: "after-a-clear" } : binding
      },
      open,
      async show(incoming, saved) {
        const records = open()
        const uuid = personInputUuid(incoming)
        const attribution = await records.recordPersonAttribution(incoming, uuid)
        if (attribution.kind !== "committed") throw new Error(JSON.stringify(attribution))
        await appendFile(paths.transcriptPath, user(uuid, "conformance person words"))
        const row = await records.findRow(binding, incoming)
        if (row.kind !== "found") throw new Error(JSON.stringify(row))
        lastIdentity = incoming
        if (saved) {
          const effect = await records.confirmRow(binding, row.value)
          if (effect.kind !== "found") throw new Error(JSON.stringify(effect))
        } else disk.block(files.confirmRow)
        return { row: row.value }
      },
      async saveRows() {
        disk.release()
      },
      async hideRows() {
        hidden = true
        const written = (await readFile(paths.transcriptPath, "utf8")).trimEnd().split("\n")
        const { uuid: logicalParentUuid } = JSON.parse(written.at(-1) ?? "") as { uuid: string }
        const boundary = JSON.stringify({
          type: "system",
          subtype: "compact_boundary",
          uuid: "compaction",
          sessionId: binding.sessionId,
          logicalParentUuid,
        })
        await appendFile(
          paths.transcriptPath,
          chained(boundary, user("summary", "what was said before", { isCompactSummary: true })),
        )
      },
      async loseRecords() {
        if (lastIdentity === undefined)
          throw new Error("conformance requires attributed row before record loss")
        const previous = open()
        const row = await previous.findRow(binding, lastIdentity)
        if (row.kind !== "found") throw new Error(JSON.stringify(row))
        const effect = await previous.confirmRow(binding, row.value)
        if (effect.kind !== "found") throw new Error(JSON.stringify(effect))
        await unlink(recordFile)
        const recovered = open()
        const result = await recovered.recoverLegacyRecords([
          {
            format: 1,
            required: true,
            ...binding,
            id: "retained-attribution",
            kind: "person-row",
            recordedAt: 3,
            payload: { identity: lastIdentity, row: effect.value.row },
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
                  {
                    source: "claude-transcript",
                    incarnation: effect.value.row.journal.incarnation,
                    position:
                      effect.value.row.location.kind === "bytes"
                        ? effect.value.row.location.endByteExclusive
                        : 0,
                  },
                ],
              },
            },
          },
        ])
        if (result.kind !== "committed") throw new Error(JSON.stringify(result))
      },
      activeSlice() {
        const records = open()
        return {
          ...records,
          findRepeat: async (address, incoming, at) =>
            hidden ? { kind: "absent" } : records.findRepeat(address, incoming, at),
        }
      },
      outage(operation) {
        disk.release()
        if (operation !== undefined) disk.block(files[operation])
      },
      async injectRaw(line) {
        const metadata = await open().ensureMetadata()
        if (metadata.kind !== "found") throw new Error(JSON.stringify(metadata))
        await withHostFileLock(recordFile, async () => {
          await appendFile(recordFile, line)
        })
      },
      async appendTornTail(fragment) {
        await withHostFileLock(recordFile, async () => {
          await appendFile(recordFile, fragment)
        })
      },
      async killMutationOwner(fragment) {
        const child = Bun.spawn(
          [
            process.execPath,
            "-e",
            `
          import { withHostFileLock } from ${JSON.stringify(join(import.meta.dir, "host-file-records.ts"))};
          import { appendFile } from "node:fs/promises";
          await withHostFileLock(${JSON.stringify(recordFile)}, async () => {
            await appendFile(${JSON.stringify(recordFile)}, ${JSON.stringify(fragment)});
            console.log("mutation-held");
            await new Promise(() => {});
          });
        `,
          ],
          { stdout: "pipe", stderr: "pipe" },
        )
        const reader = child.stdout.getReader()
        try {
          expect(new TextDecoder().decode((await reader.read()).value)).toContain("mutation-held")
        } finally {
          reader.releaseLock()
          child.kill("SIGKILL")
          await child.exited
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

test("person marked card recovers without a plain input attribution", async () => {
  const paths = await setup()
  const incoming: HandledIdentity = {
    sessionId: binding.sessionId,
    source: "dispatch",
    eventId: "comment-event",
    person: {
      resource: "comment",
      id: "019c0000-0000-7000-8000-000000000003",
      target: `session:${binding.sessionId}`,
      mode: "btw",
      attempt: 1,
    },
  }
  const first = createClaudeHostRecords({ binding, ...paths })
  const prepared = await first.prepareCard(
    incoming,
    "envoy:\n  id: comment-event\n  from: dispatch\n  dispatch:\n    type: comment.created",
  )
  if (prepared.kind !== "found") throw new Error(JSON.stringify(prepared))
  await writeFile(paths.transcriptPath, user("comment-card", prepared.value))
  const reopened = createClaudeHostRecords({ binding, ...paths })
  const found = await reopened.findRow(binding, incoming)
  if (found.kind !== "found") throw new Error(JSON.stringify(found))
  expect((await reopened.confirmRow(binding, found.value)).kind).toBe("found")
  if (incoming.person === undefined) throw new Error("expected person identity")
  const retry = { ...incoming, eventId: "retry", person: { ...incoming.person, attempt: 2 } }
  expect(await reopened.findRow(binding, retry)).toEqual({ kind: "absent" })
})

const cardLine = async (records: ClaudeHostRecords, kind: "prompt" | "card") => {
  const prepared = await records.prepareCard(identity, card)
  if (prepared.kind !== "found") throw new Error(JSON.stringify(prepared))
  const row = { sessionId: binding.sessionId, uuid: "row", text: prepared.value }
  return { message: identity, line: JSON.stringify(storedRow("2.1.358", kind, row)) }
}
const LINES = {
  "an agent's prompt": (records: ClaudeHostRecords) => cardLine(records, "prompt"),
  "an agent's note": (records: ClaudeHostRecords) => cardLine(records, "card"),
  "a person's prompt": async (records: ClaudeHostRecords) => {
    const message = personMessage("019c0000-0000-7000-8000-000000000004")
    const saved = await records.recordPersonAttribution(message, "row", "ship it")
    expect(saved.kind).toBe("committed")
    const origin = { kind: "plugin", name: "claude-envoy", asUser: true }
    return { message, line: user("row", "ship it", { origin }) }
  },
}

test.each([
  ["an agent's prompt", "on a branch that a rewind left does not count", "start", "absent"],
  ["an agent's prompt", "taken back below an answer does not count", "answer", "absent"],
  ["an agent's prompt", "in the conversation counts", "row", "found"],
  ["an agent's note", "beside an answer counts", "answer", "found"],
  ["a person's prompt", "taken back below an answer does not count", "answer", "absent"],
  ["a person's prompt", "in the conversation counts", "row", "found"],
] as const)(
  "after a restart, %s %s, and any line does that a request has carried",
  async (kind, _, parentUuid, expected) => {
    const paths = await setup()
    const records = createClaudeHostRecords({ binding, ...paths })
    const { line, message } = await LINES[kind](records)
    await writeFile(
      paths.transcriptPath,
      chained(user("start", "begin"), modelRow("answer"), line) +
        user("next", "go on", { parentUuid }),
    )
    const found = await createClaudeHostRecords({ binding, ...paths }).findRow(binding, message)
    expect(found.kind).toBe(expected)
    records.carried(message)
    expect((await records.findRow(binding, message)).kind).toBe("found")
  },
)

test.each([
  "<bash-input>ls</bash-input> is what I typed",
  "<local-command-stdout>no output</local-command-stdout> is what I saw",
  "<command-name>/config</command-name> does nothing here",
])("a line %s is the message that its saved UUID and words name", async (words) => {
  const paths = await setup()
  const records = createClaudeHostRecords({ binding, ...paths })
  const message = personMessage("019c0000-0000-7000-8000-000000000005")
  expect((await records.recordPersonAttribution(message, "row", words)).kind).toBe("committed")
  await writeFile(paths.transcriptPath, chained(user("row", words), user("typed", words)))
  expect((await records.findRow(binding, message)).kind).toBe("found")
  expect(await records.takenLines()).toMatchObject({ kind: "found", value: { unnamed: [] } })
})

const NEXT = user("next", "go on", { parentUuid: "answer" })
test.each([
  ["takes over", "the model answered", modelRow("read", { parentUuid: "row" }) + NEXT, true],
  ["does not take over", "nothing answered", NEXT, false],
  [
    "does not take over",
    "only Claude Code closed",
    modelRow("closed", { parentUuid: "row" }, "<synthetic>") + NEXT,
    false,
  ],
  [
    "does not take over",
    "nothing answered before the model answered the next one",
    NEXT + modelRow("read", { parentUuid: "next" }),
    false,
  ],
] as const)(
  "a takeover %s a prompt on a branch that a rewind left, which %s",
  async (_, __, after, isTaken) => {
    for (const kind of ["an agent's prompt", "a person's prompt"] as const) {
      const paths = await setup()
      const records = createClaudeHostRecords({ binding, ...paths })
      const { line, message } = await LINES[kind](records)
      await writeFile(
        paths.transcriptPath,
        chained(user("start", "begin"), modelRow("answer"), line) + after,
      )
      const rows = await records.listLegacyRows(new Map())
      if (rows.kind !== "found") throw new Error(JSON.stringify(rows))
      expect(rows.value.map(({ identity }) => identity.eventId)).toEqual(
        isTaken ? [message.eventId] : [],
      )
    }
  },
)
