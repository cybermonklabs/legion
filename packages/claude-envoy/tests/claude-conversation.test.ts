import { expect, spyOn, test } from "bun:test"
import { appendFile, writeFile } from "node:fs/promises"
import { join } from "node:path"
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories"
import { claudeConversation, conversationHolds, rowReachesDisk } from "../src/claude-conversation"

const directory = temporaryDirectories("claude-conversation")

const SESSION = "session"
const row = (uuid: string, parentUuid: string | null, extra: object = {}) => ({
  type: "user",
  sessionId: SESSION,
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
  {
    name: "a row that the newest one only names as its parent is not in the file",
    rows: [row("newest", "waiting")],
    holds: false,
  },
  {
    name: "a last line of a subagent or of another session is not the newest row",
    rows: [
      row("waiting", null),
      row("newest", "waiting"),
      row("agent", null, { agentId: "a1" }),
      row("other", null, { sessionId: "another" }),
    ],
    holds: true,
  },
  {
    name: "a row that the live view does not know still links the chain",
    rows: [
      row("waiting", null),
      row("between", "waiting", { type: "progress" }),
      row("newest", "between"),
    ],
    holds: true,
  },
  {
    name: "a row that is not in the file is not in the conversation",
    rows: [row("a", null)],
    holds: false,
  },
])("$name", async ({ rows, holds }) => {
  const path = join(directory(), "session.jsonl")
  await writeFile(path, `${rows.map((each) => JSON.stringify(each)).join("\n")}\nnot json\n`)

  expect(await conversationHolds(path, SESSION, new Set(["waiting", "another"]))).toBe(holds)
})

test("a session with no transcript holds nothing", async () => {
  expect(
    await conversationHolds(join(directory(), "none.jsonl"), SESSION, new Set(["waiting"])),
  ).toBe(false)
})

function longConversation() {
  const conversation = claudeConversation(SESSION)
  conversation.add(row("0", null))
  conversation.add(row("left", "0"))
  for (let at = 1; at < 1_000; at += 1) conversation.add(row(`${at}`, `${at - 1}`))
  return conversation
}

test("a question about one more row does not read the conversation again", () => {
  const conversation = longConversation()
  expect(conversation.holds("0")).toBe(true)

  using reads = spyOn(Map.prototype, "get")
  const held = ["1", "left"].map((uuid) => conversation.holds(uuid))
  const asked = reads.mock.calls.length

  expect(held).toEqual([true, false])
  expect(asked).toBeLessThan(10)
})

test("a rewind after a question leaves the rows of the branch that it left", () => {
  const conversation = longConversation()
  expect(conversation.holds("999")).toBe(true)

  conversation.add(row("rewound", "5"))

  expect(["rewound", "5", "6", "999"].map((uuid) => conversation.holds(uuid))).toEqual([
    true,
    true,
    false,
    false,
  ])
})

test("a row that Claude Code writes later is waited for, in the file that the session has by then", async () => {
  const path = join(directory(), "session.jsonl")
  const waiting = "0c1d8a52-6a0e-4f0b-9d0e-3d1b7f1f7a11"
  const line = `${JSON.stringify(row(waiting, "first"))}\n`
  const mentions = [
    row("first", null),
    { type: "file-history-snapshot", messageId: waiting },
    { type: "last-prompt", leafUuid: waiting },
  ]
  const steps = [
    async () => await writeFile(path, mentions.map((each) => `${JSON.stringify(each)}\n`).join("")),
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

test("a row that Claude Code saved under another id is known by its own", async () => {
  const path = join(directory(), "session.jsonl")
  const saved = row("saved", null, { type: "attachment", attachment: { rowUuid: "waiting" } })
  await writeFile(path, `${JSON.stringify(saved)}\n`)

  expect(await rowReachesDisk(async () => path, ["waiting"], 60_000)).toBe(true)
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

const answer = (uuid: string, parentUuid: string) => row(uuid, parentUuid, { type: "assistant" })

test.each([
  { after: "nothing", rows: [], isUnread: true },
  { after: "another note", rows: [row("note", "line", { type: "attachment" })], isUnread: true },
  { after: "an answer of the model", rows: [answer("answer", "line")], isUnread: false },
  { after: "a prompt, which a request may carry", rows: [row("next", "line")], isUnread: false },
  { after: "an answer on a branch without it", rows: [answer("aside", "first")], isUnread: false },
])("a line that $after follows counts as unread: $isUnread", ({ rows, isUnread }) => {
  const conversation = claudeConversation(SESSION)
  const line = row("line", "first", { type: "attachment" })
  for (const each of [row("first", null), line, ...rows]) conversation.add(each)
  expect(conversation.isUnread("line")).toBe(isUnread)
})
