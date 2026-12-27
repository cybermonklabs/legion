import { expect, test } from "bun:test"
import { createHash } from "node:crypto"
import { appendFile, realpath, rename, writeFile } from "node:fs/promises"
import { join } from "node:path"
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories"
import { createClaudeRecordRows, parseClaudeRecordRow } from "./claude-record-rows"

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
    words: "exact words",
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
  const mutated = found(await rows.read())
  expect(mutated.journal.incarnation).not.toBe(initial.journal.incarnation)
  expect((await rows.confirm(reference)).kind).toBe("unavailable")
  const replacement = join(dir, "replacement.jsonl")
  await writeFile(replacement, line(user("one")))
  await rename(replacement, path)
  expect(found(await rows.read()).journal.incarnation).not.toBe(mutated.journal.incarnation)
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
