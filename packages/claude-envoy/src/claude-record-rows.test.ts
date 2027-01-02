import { expect, spyOn, test } from "bun:test"
import { createHash } from "node:crypto"
import { existsSync } from "node:fs"
import * as fs from "node:fs/promises"
import {
  appendFile,
  type FileHandle,
  mkdir,
  open,
  readFile,
  realpath,
  rename,
  rm,
  utimes,
  writeFile,
} from "node:fs/promises"
import { join } from "node:path"
import { digestOfWords } from "@legion/envoy-client/host/identity"
import type { RowReference } from "@legion/envoy-client/host/records"
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories"
import { unreadRowPrompt } from "../hooks/mod-protocol"
import {
  QUOTING_VERSIONS,
  STORED_VERSIONS,
  type StoredKind,
  type StoredVersion,
  storedRow,
} from "../tests/claude-stored-rows"
import {
  type ClaudeRecordRows,
  createClaudeRecordRows,
  parseClaudeRecordRow,
} from "./claude-record-rows"

const temp = temporaryDirectories("claude-record-rows-")
const binding = { sessionId: "session-a", journalId: "journal-a" }
const card = "envoy:\n  id: retained-mail\n  from: sender\n  message: exact words"
const user = (uuid: string, content: unknown = card, extra: object = {}) => ({
  type: "user",
  sessionId: binding.sessionId,
  uuid,
  message: { role: "user", content },
  ...extra,
})
const line = (value: unknown) => JSON.stringify(value) + "\n"
const found = <T>(value: { kind: string; value?: T }): T => {
  if (value.kind !== "found") throw new Error(JSON.stringify(value))
  return value.value as T
}

test("queue-only and non-conversation rows never supply a card", () => {
  for (const row of [
    {
      type: "queue-operation",
      operation: "enqueue",
      sessionId: "session-a",
      uuid: "q",
      content: card,
    },
    user("tool", [
      { type: "tool_result", content: card },
      { type: "text", text: card },
    ]),
    user("summary", card, { isCompactSummary: true }),
    user("side", card, { isSidechain: true }),
    user("agent", card, { agentId: "child" }),
    user("other", card, { sessionId: "other" }),
    {
      type: "assistant",
      sessionId: "session-a",
      uuid: "a",
      message: { role: "assistant", content: card },
    },
    {
      type: "attachment",
      sessionId: "session-a",
      uuid: "a",
      attachment: { type: "queued_command", prompt: card, source_uuid: "input" },
    },
  ])
    expect(parseClaudeRecordRow(row, binding.sessionId)).toBeUndefined()
  expect(
    parseClaudeRecordRow(user("root", `quoted:\n${card}`), binding.sessionId)?.card,
  ).toBeUndefined()
})

const stored = (version: StoredVersion, kind: StoredKind, text: string) =>
  storedRow(version, kind, { sessionId: binding.sessionId, uuid: "row", text, at: 100 })
const MARK = "a".repeat(24)
const marked = card.replace("envoy:\n", `envoy:\n  mark: ${MARK}\n`)

test.each(STORED_VERSIONS)(
  "a line that Claude Code %s stored for this plugin gives its words, and another plugin's line that quotes them gives none",
  (version) => {
    const line = stored(version, "card", marked)
    expect(parseClaudeRecordRow(line, binding.sessionId)).toMatchObject({
      uuid: "row",
      text: marked,
      marks: [MARK],
      noteAt: 100,
    })
    const unmarked = parseClaudeRecordRow(stored(version, "card", card), binding.sessionId)
    expect(unmarked?.card?.identity.eventId).toBe("retained-mail")
    const other = JSON.stringify(line).replaceAll('"claude-envoy"', '"another-plugin"')
    expect(parseClaudeRecordRow(JSON.parse(other), binding.sessionId)).toBeUndefined()
  },
)

test.each([
  ["2.1.311", { noteAt: 100 }],
  ["2.1.332", { noteAt: 100, isPost: true }],
  ["2.1.358", { isPost: true }],
] as const)(
  "a person's message during a turn of Claude Code %s gives their own words",
  (version, kind) => {
    const row = parseClaudeRecordRow(stored(version, "post", "ship it"), binding.sessionId)
    const { noteAt, isPost, text } = row ?? {}
    expect({ noteAt, isPost, text }).toEqual({
      noteAt: undefined,
      isPost: undefined,
      text: "ship it",
      ...kind,
    })
  },
)

test.each([...QUOTING_VERSIONS])(
  "a prompt that quotes an unread message in Claude Code %s names the message",
  (version) => {
    const quote = { messageId: "m1", attempt: 2, text: "ship it" }
    const line = stored(version, "prompt", unreadRowPrompt([{ kind: "person", ...quote }]))
    expect(parseClaudeRecordRow(line, binding.sessionId)?.quotes).toEqual([quote])
  },
)

test("a card that Claude Code holds back until the next request is read as held", () => {
  const line = stored("2.1.358", "held", marked)
  expect(JSON.stringify(line)).toContain(MARK)
  expect(parseClaudeRecordRow(line, binding.sessionId)).toMatchObject({
    uuid: "row",
    marks: [MARK],
    isHeld: true,
  })
})

test("completed queued command uses rendered words and source UUID", () => {
  const row = parseClaudeRecordRow(
    {
      type: "attachment",
      sessionId: "session-a",
      uuid: "attachment-id",
      attachment: {
        type: "queued_command",
        source_uuid: "input-id",
        prompt: "not the rendered words",
      },
      rendered: [
        {
          content: `<system-reminder>\nThe user sent a new message while you were working:\n${card}\nThis is how Claude Code surfaces messages the user sends mid-turn\n</system-reminder>`,
        },
      ],
    },
    binding.sessionId,
  )
  expect(row?.inputUuid).toBe("input-id")
  expect(row?.text).toBe(card)
  expect(row?.card?.identity).toEqual({
    sessionId: "session-a",
    source: "agent",
    sessionMail: true,
    eventId: "retained-mail",
    sender: "sender",
    wordsDigest: digestOfWords(JSON.stringify([null, "exact words"])),
  })
})

test("indexes complete whole history including rewound pre-compaction rows", async () => {
  const path = join(temp(), "transcript.jsonl")
  const first = line(user("old", card, { parentUuid: null }))
  await writeFile(
    path,
    first +
      line({
        type: "system",
        subtype: "compact_boundary",
        uuid: "compact",
        sessionId: "session-a",
      }) +
      line(user("new", "new branch", { parentUuid: null })) +
      JSON.stringify(user("torn")),
  )
  const rows = createClaudeRecordRows({ binding, path: async () => path })
  const snapshot = found(await rows.read())
  expect(snapshot.rows.map((row) => row.uuid)).toEqual(["old", "new"])
  expect(snapshot.rows[0]?.reference.location).toEqual({
    kind: "bytes",
    fileId: await realpath(path),
    startByte: 0,
    endByteExclusive: Buffer.byteLength(first),
    digest: createHash("sha256").update(first).digest("hex"),
  })
  await appendFile(path, "\n")
  const appended = found(await rows.read())
  expect(appended.rows.map((row) => row.uuid)).toEqual(["old", "new", "torn"])
  expect(appended.journal).toEqual(snapshot.journal)
})

test("suffix preserves incarnation but same-size mutation and replacement invalidate it", async () => {
  const dir = temp()
  const path = join(dir, "transcript.jsonl")
  await writeFile(path, line(user("one")))
  const rows = createClaudeRecordRows({ binding, path: async () => path })
  const initial = found(await rows.read())
  const firstRow = initial.rows[0]
  if (firstRow === undefined) throw new Error("expected initial row")
  const reference = firstRow.reference
  await appendFile(path, line(user("two")))
  expect(found(await rows.read()).journal).toEqual(initial.journal)
  await writeFile(path, line(user("one", card.replace("exact", "EXACT"))) + line(user("two")))
  const later = new Date(Date.now() + 1_000)
  await utimes(path, later, later)
  const mutated = found(await rows.read())
  expect(mutated.journal.incarnation).not.toBe(initial.journal.incarnation)
  expect(await rows.confirm([reference])).toEqual({ kind: "absent" })
  const replacement = join(dir, "replacement.jsonl")
  await writeFile(replacement, line(user("one")))
  await rename(replacement, path)
  expect(found(await rows.read()).journal.incarnation).not.toBe(mutated.journal.incarnation)
})

test.each([
  { times: 1, answer: "found" },
  { times: Infinity, answer: "unavailable" },
])("a transcript whose time changes during $times reads is $answer", async ({ times, answer }) => {
  const path = join(await temp(), "transcript.jsonl")
  await writeFile(path, line(user("first")))
  let changes = 0
  const rows = createClaudeRecordRows({
    binding,
    path: async () => path,
    journal: async () => {
      if (changes < times) {
        changes += 1
        await utimes(path, 0, changes)
      }
      return { kind: "found", value: { journalId: binding.journalId, incarnation: "one" } }
    },
  })
  expect((await rows.read()).kind).toBe(answer)
})

test("new absence differs from disappearance of an indexed transcript", async () => {
  const path = join(temp(), "transcript.jsonl")
  const rows = createClaudeRecordRows({ binding, path: async () => path })
  expect(await rows.read()).toEqual({ kind: "absent" })
  await writeFile(path, line(user("one")))
  expect((await rows.read()).kind).toBe("found")
  await rename(path, path + ".moved")
  expect((await rows.read()).kind).toBe("unavailable")
})

test("a transcript that another start notes between this start's look for it and its lock is found", async () => {
  const dir = temp()
  const path = join(dir, "transcript.jsonl")
  const metadataFile = join(dir, "journal")
  const seen = async () => (existsSync(path) ? path : undefined)
  const running = createClaudeRecordRows({ binding, path: seen, metadataFile })
  expect(await running.read()).toEqual({ kind: "absent" })
  const lookedFor = Promise.withResolvers<void>()
  const noted = Promise.withResolvers<void>()
  let looks = 0
  const next = createClaudeRecordRows({
    binding,
    metadataFile,
    path: async () => {
      const transcript = await seen()
      looks += 1
      if (looks === 1) {
        lookedFor.resolve()
        await noted.promise
      }
      return transcript
    },
  })
  const reading = next.read()
  try {
    await lookedFor.promise
    await writeFile(path, line(user("one")))
    expect(found(await running.read()).rows.map(({ uuid }) => uuid)).toEqual(["one"])
    expect(await readFile(metadataFile, "utf8")).toContain('"fileId"')
  } finally {
    noted.resolve()
  }
  expect(found(await reading).rows.map(({ uuid }) => uuid)).toEqual(["one"])
})

test("a scanner that has read its transcript never makes a removed directory again, and a new one makes its own", async () => {
  const directory = join(temp(), "workspace")
  const path = join(directory, "transcript.jsonl")
  const scanner = () => createClaudeRecordRows({ binding, path: async () => path })
  const rows = scanner()
  expect(await rows.read()).toEqual({ kind: "absent" })
  await rm(directory, { recursive: true })
  expect((await rows.read()).kind).toBe("unavailable")
  expect(existsSync(directory)).toBe(false)
  expect(await scanner().read()).toEqual({ kind: "absent" })
  expect(existsSync(directory)).toBe(true)
  expect(await rows.read()).toEqual({ kind: "absent" })
})

test("a cut first checkpoint is made again at the start, and later starts keep the new one", async () => {
  const dir = temp()
  const path = join(dir, "transcript.jsonl")
  const metadataFile = join(dir, "journal")
  await writeFile(path, line(user("one")))
  const start = () => createClaudeRecordRows({ binding, path: async () => path, metadataFile })
  for (const cut of ["", '{"incarnation":"cut","si']) {
    await writeFile(metadataFile, cut)
    const { journal } = found(await start().read())
    expect(await readFile(metadataFile, "utf8")).toMatch(/^\{[^\n]*\}\n$/)
    expect(found(await start().read()).journal).toEqual(journal)
  }
})

test("a first checkpoint is written beside the journal file, which appears only whole", async () => {
  const dir = temp()
  const path = join(dir, "transcript.jsonl")
  const metadataFile = join(dir, "journal")
  await writeFile(path, line(user("one")))
  const start = () => createClaudeRecordRows({ binding, path: async () => path, metadataFile })
  await mkdir(`${metadataFile}.first`)
  expect((await start().read()).kind).toBe("unavailable")
  await expect(readFile(metadataFile)).rejects.toThrow("ENOENT")

  await rm(`${metadataFile}.first`, { recursive: true })
  await writeFile(`${metadataFile}.first`, '{"incarnation":"a kill cut this","size":0,"digest":')
  expect((await start().read()).kind).toBe("found")
  expect(await readFile(metadataFile, "utf8")).toMatch(/^\{[^\n]*\}\n$/)
})

test("a committed checkpoint is never replaced", async () => {
  const dir = temp()
  const path = join(dir, "transcript.jsonl")
  const metadataFile = join(dir, "journal")
  await writeFile(path, line(user("one")))
  const start = () => createClaudeRecordRows({ binding, path: async () => path, metadataFile })
  const running = start()
  const { journal } = found(await running.read())
  const committed = await readFile(metadataFile, "utf8")

  await appendFile(metadataFile, '{"incarnation":"a later write that a kill cut')
  await appendFile(path, line(user("two")))
  expect(found(await start().read()).journal).toEqual(journal)
  expect(await readFile(metadataFile, "utf8")).toStartWith(committed)

  for (const damaged of [
    "damaged\n",
    `${committed}damaged\n`,
    `damaged\n${committed.slice(0, 20)}`,
  ]) {
    await writeFile(metadataFile, damaged)
    expect((await start().read()).kind).toBe("unavailable")
    expect(await readFile(metadataFile, "utf8")).toBe(damaged)
  }

  await writeFile(metadataFile, "")
  expect((await running.read()).kind).toBe("unavailable")
  expect(await readFile(metadataFile, "utf8")).toBe("")
})

const MIB = 1024 * 1024

async function listed(...lines: readonly string[]) {
  const path = join(temp(), "transcript.jsonl")
  await writeFile(path, lines.join(""))
  const rows = createClaudeRecordRows({ binding, path: async () => path })
  const references = found(await rows.read()).rows.map(({ reference }) => reference)
  return { path: await realpath(path), rows, references }
}

const farApart = () =>
  listed(
    line(user("first")),
    line({ type: "assistant", uuid: "answer", message: { content: "x".repeat(12 * MIB) } }),
    line(user("last")),
  )

async function withTranscript<T>(
  path: string,
  change: (file: FileHandle) => void,
  work: () => Promise<T>,
): Promise<T> {
  const { open } = fs
  const opens = spyOn(fs, "open").mockImplementation(async (...args) => {
    const file = await open(...args)
    if (args[0] === path) change(file)
    return file
  })
  try {
    return await work()
  } finally {
    opens.mockRestore()
  }
}

async function readLengths(
  path: string,
  rows: ClaudeRecordRows,
  references: readonly RowReference[],
): Promise<readonly number[]> {
  const reads: { readonly mock: { readonly calls: readonly (readonly unknown[])[] } }[] = []
  const answer = await withTranscript(
    path,
    (file) => reads.push(spyOn(file, "read")),
    () => rows.confirm(references),
  )
  expect(answer.kind).toBe("found")
  return reads.flatMap(({ mock }) => mock.calls.map(([, , length]) => Number(length)))
}

test("two rows far apart are confirmed without a read of what stands between them", async () => {
  const { path, rows, references } = await farApart()
  expect(references).toHaveLength(2)
  const lengths = await readLengths(path, rows, references)
  expect(lengths.length).toBeGreaterThan(0)
  expect(lengths.reduce((sum, length) => sum + length, 0)).toBeLessThan(MIB)
})

test("rows of many MiB are confirmed in pieces, and one larger than a piece on its own", async () => {
  const { path, rows, references } = await listed(
    ...[3, 3, 6, 1].map((size, index) => line(user(`row-${index}`, "x".repeat(size * MIB)))),
  )
  expect(references).toHaveLength(4)
  const lengths = await readLengths(path, rows, references.toReversed())
  expect(Math.max(...lengths)).toBeLessThan(6.5 * MIB)
})

const bytesOf = (row: RowReference | undefined) => {
  if (row?.location.kind !== "bytes") throw new Error("a Claude row is a byte range")
  return row.location
}

test.each([
  ["first", 0],
  ["last", 1],
] as const)(
  "a changed byte in the %s of two rows far apart refuses both, also where it changes during the sync",
  async (_, changed) => {
    const { path, rows, references } = await farApart()
    const other = references.map((row, index) =>
      index === changed ? { ...row, location: { ...bytesOf(row), digest: "0".repeat(64) } } : row,
    )
    expect(await rows.confirm(other)).toEqual({ kind: "absent" })
    const answer = await withTranscript(
      path,
      (file) => {
        spyOn(file, "sync").mockImplementation(async () => {
          const writer = await open(path, "r+")
          await writer.write("X", bytesOf(references[changed]).endByteExclusive - 10)
          await writer.close()
        })
      },
      () => rows.confirm(references),
    )
    expect(answer).toEqual({ kind: "absent" })
  },
)

test.each([
  ["starts inside its line", 1, 0],
  ["ends before its line does", 0, -1],
] as const)("a range that %s is no row, though its digest is right", async (_, start, end) => {
  const { path, rows, references } = await listed(line(user("one")), line(user("two")))
  const [whole, second] = references
  if (whole === undefined || second === undefined) throw new Error("expected two rows")
  const location = bytesOf(second)
  const startByte = location.startByte + start
  const endByteExclusive = location.endByteExclusive + end
  const digest = createHash("sha256")
    .update((await readFile(path)).subarray(startByte, endByteExclusive))
    .digest("hex")
  const part = { ...second, location: { ...location, startByte, endByteExclusive, digest } }
  expect(await rows.confirm([whole, part])).toEqual({ kind: "absent" })
  expect((await rows.confirm([whole, second])).kind).toBe("found")
})
