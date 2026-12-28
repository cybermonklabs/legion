import { expect, test } from "bun:test"
import { writeFile } from "node:fs/promises"
import { join } from "node:path"
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories"
import { conversationHolds } from "../src/claude-conversation"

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
