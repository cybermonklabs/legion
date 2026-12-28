import { expect, test } from "bun:test"
import { appendFile, writeFile } from "node:fs/promises"
import { join } from "node:path"
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories"
import { conversationHolds, rowReachesDisk } from "../src/claude-conversation"

const directory = temporaryDirectories("claude-conversation")

const row = (uuid: string, parentUuid: string | null, extra: object = {}) => ({
  type: "user",
  uuid,
  parentUuid,
  ...extra,
})

test.each([
  {
    name: "a row that the newest row follows is in the conversation",
    rows: [row("first", null), row("waiting", "first"), row("newest", "waiting")],
    holds: true,
  },
  {
    name: "a row that Claude Code took back stays in the file and is not in the conversation",
    rows: [row("first", null), row("waiting", "first"), row("newest", "first")],
    holds: false,
  },
  {
    name: "a row before a compaction is in the conversation",
    rows: [
      row("waiting", null),
      row("boundary", null, { type: "system", logicalParentUuid: "waiting" }),
      row("newest", "boundary"),
    ],
    holds: true,
  },
  {
    name: "a row that Claude Code saved while it waited is known by the id it was given then",
    rows: [
      row("first", null),
      row("saved", "first", {
        type: "attachment",
        attachment: { type: "plugin_note", content: [], rowUuid: "waiting" },
      }),
      row("newest", "saved"),
    ],
    holds: true,
  },
  {
    name: "a row whose chain of parents is cut is not in the conversation",
    rows: [row("waiting", null), row("newest", "gone")],
    holds: false,
  },
  {
    name: "a subagent's row leads nowhere",
    rows: [
      row("first", null),
      row("newest", "first"),
      row("waiting", "newest", { isSidechain: true }),
    ],
    holds: false,
  },
  { name: "a row that is not in the file is not in the conversation", rows: [row("a", null)], holds: false },
])("$name", async ({ rows, holds }) => {
  const path = join(directory(), "session.jsonl")
  await writeFile(path, `${rows.map((each) => JSON.stringify(each)).join("\n")}\nnot json\n`)

  expect(await conversationHolds(path, new Set(["waiting", "another"]))).toBe(holds)
})

test("a session with no transcript holds nothing", async () => {
  expect(await conversationHolds(join(directory(), "none.jsonl"), new Set(["waiting"]))).toBe(false)
})

test("a row that Claude Code writes later is waited for, in the file that the session has by then", async () => {
  const path = join(directory(), "session.jsonl")
  const waiting = "0c1d8a52-6a0e-4f0b-9d0e-3d1b7f1f7a11"
  const line = `${JSON.stringify(row(waiting, "first"))}\n`
  const steps = [
    async () => await writeFile(path, `${JSON.stringify(row("first", null))}\n`),
    async () => await appendFile(path, line.slice(0, 40)),
    async () => await appendFile(path, line.slice(40)),
  ]
  let finds = 0
  const find = async () => {
    finds += 1
    if (finds === 1) return undefined
    await steps.shift()?.()
    return path
  }

  expect(await rowReachesDisk(find, ["another", waiting], 60_000)).toBe(true)
  expect({ finds, left: steps.length }).toEqual({ finds: 4, left: 0 })
})

test("the wait for a row ends at its bound, and at once where no row is known", async () => {
  const path = join(directory(), "session.jsonl")
  await writeFile(path, `${JSON.stringify(row("first", null))}\n`)
  let finds = 0
  const find = async () => {
    finds += 1
    return path
  }

  expect(await rowReachesDisk(find, ["waiting"], 120)).toBe(false)
  expect(finds).toBeGreaterThan(1)
  finds = 0
  expect(await rowReachesDisk(find, [], 60_000)).toBe(false)
  expect(finds).toBe(0)
})
