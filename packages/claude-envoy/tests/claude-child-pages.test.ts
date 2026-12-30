import { expect, test } from "bun:test"
import { appendFile, mkdir, rm, writeFile } from "node:fs/promises"
import { join } from "node:path"
import {
  AGENT_STREAM_LIMITS,
  type AgentStreamFrame,
  type AgentStreamHistoryPage,
  UNKNOWN_TRANSCRIPT_SOURCES,
} from "@legion/contracts"
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories"
import { until } from "@legion/test-fixtures/wait"
import { followClaudeChild } from "../src/claude-child-transcripts"
import { CHILD_RECORD_READ_FAILED, TRANSCRIPT_READ_FAILED } from "../src/claude-transcript"
import {
  historyRequest,
  type Running,
  replayRequest,
  running,
  settle,
  watchRequest,
} from "./agent-stream-harness"

const temp = temporaryDirectories("claude-child-pages-")

const FIXTURES = join(import.meta.dir, "fixtures", "claude")
const SESSION = "6c87e9eb-71fd-4d2e-a0e2-299edbd550f3"
const AGENT = "af439b32268b713ea"
const ESCAPING_AGENT = "/../../../escape"
const STARTED = Date.parse("2026-12-29T05:29:00.000Z")

type Row = Record<string, unknown>

const lines = (rows: readonly Row[]): string =>
  `${rows.map((row) => JSON.stringify(row)).join("\n")}\n`

const at = (ms: number): string => new Date(STARTED + ms).toISOString()

const parentRows = (agentId = AGENT): Row[] => [
  {
    isSidechain: false,
    message: { content: "go", role: "user" },
    parentUuid: null,
    promptSource: "typed",
    sessionId: SESSION,
    timestamp: at(10),
    turnOrigin: "human",
    type: "user",
    uuid: "p-1",
  },
  {
    isSidechain: false,
    message: {
      content: [
        {
          id: "toolu_1",
          input: { description: "Kid", prompt: "do it", run_in_background: true },
          name: "Agent",
          type: "tool_use",
        },
      ],
      id: "msg_1",
      model: "standin-model",
      role: "assistant",
    },
    parentUuid: "p-1",
    sessionId: SESSION,
    timestamp: at(20),
    type: "assistant",
    uuid: "p-2",
  },
  {
    isSidechain: false,
    message: {
      content: [{ content: "launched", tool_use_id: "toolu_1", type: "tool_result" }],
      role: "user",
    },
    parentUuid: "p-2",
    sessionId: SESSION,
    timestamp: at(30),
    toolUseResult: { agentId, isAsync: true, status: "async_launched" },
    type: "user",
    uuid: "p-3",
  },
]

const childRow = (
  uuid: string,
  parentUuid: string | null,
  ms: number,
  words: string,
  agentId = AGENT,
): Row => ({
  agentId,
  isSidechain: true,
  message: { content: words, role: "user" },
  parentUuid,
  sessionId: SESSION,
  timestamp: at(ms),
  type: "user",
  uuid,
})

type Options = Parameters<typeof running>[2]

async function record(
  childText: string,
  answered = true,
  agentId = AGENT,
): Promise<{
  readonly childFile: string
  readonly metaFile: string
  readonly options: Options
}> {
  const configDir = temp()
  const project = join(configDir, "projects", "-workspace")
  await mkdir(join(project, SESSION, "subagents"), { recursive: true })
  const rows = parentRows(agentId)
  await writeFile(join(project, `${SESSION}.jsonl`), lines(answered ? rows : rows.slice(0, -1)))
  const childFile = join(project, SESSION, "subagents", `agent-${agentId}.jsonl`)
  if (answered) await writeFile(childFile, childText)
  return {
    childFile,
    metaFile: join(project, SESSION, "subagents", `agent-${agentId}.meta.json`),
    options: { now: () => STARTED, transcript: { configDir, sessionId: SESSION } },
  }
}

function cursorOf(frames: readonly AgentStreamFrame[]): string | undefined {
  const rows = frames.findLast((frame) => frame.kind === "subagents")
  return rows?.kind === "subagents" ? rows.subagents[0]?.transcriptCursor : undefined
}

async function cursorFor(live: Running): Promise<string> {
  await live.control(SESSION, watchRequest)
  return await until("the subagent's transcript cursor", () => cursorOf(live.frames(SESSION)))
}

async function page(live: Running, before: string, inbox: string): Promise<AgentStreamHistoryPage> {
  await live.control(SESSION, historyRequest(before), inbox)
  const answered = await until(`the subagent's page on ${inbox}`, () => live.answered(inbox))
  if (!("kind" in answered)) throw new Error("Expected a history page")
  return answered
}

const sender = (id: string): string =>
  id.startsWith("e:") ? "event" : id.startsWith("u:") ? "user" : "assistant"

const drawn = (answer: AgentStreamHistoryPage): string[] =>
  answer.frames.map((frame) => {
    if (frame.kind === "tool-result") return `result of ${frame.result.toolName}`
    if (frame.kind !== "message") return frame.kind
    const parts = frame.message.parts.map((part) =>
      part.type === "text"
        ? part.text
        : part.type === "tool-call"
          ? `call ${part.toolName}`
          : part.type,
    )
    return `${sender(frame.message.id)}: ${parts.join(" / ")}`
  })

test("a subagent's row carries a cursor whose page draws its own recorded rows", async () => {
  const childText = await Bun.file(
    join(FIXTURES, "work-2.1.311-child-woken", "subagents", `agent-${AGENT}.jsonl`),
  ).text()
  const { options } = await record(childText)
  const live = running(undefined, SESSION, options)
  try {
    const cursor = await cursorFor(live)
    const answer = await page(live, cursor, "_INBOX.recorded")
    expect(answer).toMatchObject({
      kind: "history",
      session_id: SESSION,
      transcriptSources: UNKNOWN_TRANSCRIPT_SOURCES,
    })
    expect(drawn(answer)).toEqual([
      "event: Claude Code: / CHILD-NEST",
      "assistant: call Bash",
      "result of Bash",
      "assistant: child report",
      'event: Claude Code task notification: / Background command "Nap" completed (exit code 0)',
      "assistant: child report",
    ])
    expect(answer.earlier).toBeUndefined()
  } finally {
    live.runner.stop()
  }
})

const said = (words: string): string => `event: Claude Code: / ${words}`

const ended: Row = {
  isSidechain: false,
  message: {
    content: `<task-notification>\n<task-id>${AGENT}</task-id>\n<tool-use-id>toolu_1</tool-use-id>\n<status>completed</status>\n<summary>Agent "Kid" finished</summary>\n</task-notification>`,
    role: "user",
  },
  origin: { kind: "task-notification" },
  parentUuid: "p-3",
  promptSource: "system",
  sessionId: SESSION,
  timestamp: at(1_000),
  turnOrigin: "task_notification",
  type: "user",
  uuid: "p-4",
}

test("a page answers while the subagent runs, after it ended, after a restart, and to nobody else", async () => {
  const kept = AGENT_STREAM_LIMITS.historyMessages
  const rows = Array.from({ length: kept + 4 }, (_, index) =>
    childRow(`c-${index}`, index === 0 ? null : `c-${index - 1}`, 100 + index, `row ${index}`),
  )
  const { childFile, options } = await record(lines(rows))
  const live = running(undefined, SESSION, options)
  try {
    const cursor = await cursorFor(live)
    const listed = live.frames(SESSION).findLast((frame) => frame.kind === "subagents")
    expect(listed?.kind === "subagents" && listed.subagents[0]?.state).toBe("running")
    const newest = await page(live, cursor, "_INBOX.newest")
    expect(drawn(newest).at(-1)).toBe(said(`row ${kept + 3}`))
    expect(drawn(newest)).toHaveLength(kept)
    if (newest.earlier === undefined) throw new Error("Expected an earlier cursor")

    const earlier = await page(live, newest.earlier, "_INBOX.earlier")
    expect(drawn(earlier)).toEqual([0, 1, 2, 3].map((index) => said(`row ${index}`)))
    expect(earlier.earlier).toBeUndefined()

    await appendFile(
      childFile,
      `${lines([childRow("c-more", `c-${kept + 3}`, 900, "later row")])}{"partly`,
    )
    const grown = await until("the page with the row the record grew by", async () => {
      const answer = await page(live, cursor, `_INBOX.grown-${Date.now()}`)
      return drawn(answer).at(-1) === said("later row") ? answer : undefined
    })
    expect(drawn(grown).some((row) => row.includes("partly"))).toBe(false)

    const parent = join(childFile, "..", "..", "..", `${SESSION}.jsonl`)
    await appendFile(parent, lines([ended]))
    await until("the subagent's row to end", () => {
      const frame = live.frames(SESSION).findLast((each) => each.kind === "subagents")
      return frame?.kind === "subagents" && frame.subagents[0]?.state === "completed"
    })
    expect(cursorOf(live.frames(SESSION))).toBe(cursor)
    expect(drawn(await page(live, cursor, "_INBOX.ended")).at(-1)).toBe(said("later row"))

    await live.control(SESSION, historyRequest(`child.${"x".repeat(22)}`), "_INBOX.forged")
    await live.control(SESSION, historyRequest(childFile), "_INBOX.path")
    await page(live, cursor, "_INBOX.after-forged")
    expect(live.answered("_INBOX.forged")).toBeUndefined()
    expect(live.answered("_INBOX.path")).toBeUndefined()
    live.runner.stop()

    const again = running(undefined, SESSION, options)
    try {
      const next = await cursorFor(again)
      expect(next).not.toBe(cursor)
      expect(drawn(await page(again, next, "_INBOX.restarted")).at(-1)).toBe(said("later row"))
      await again.control(SESSION, historyRequest(cursor), "_INBOX.old")
      await page(again, next, "_INBOX.after-old")
      expect(again.answered("_INBOX.old")).toBeUndefined()
    } finally {
      again.runner.stop()
    }
  } finally {
    live.runner.stop()
  }
})

test("a subagent whose call has no result yet opens through the record's meta file", async () => {
  const { childFile, metaFile, options } = await record("", false)
  const live = running(undefined, SESSION, options)
  try {
    await live.control(SESSION, watchRequest)
    await until("the subagent's row", () => {
      const frame = live.frames(SESSION).findLast((each) => each.kind === "subagents")
      return frame?.kind === "subagents" && frame.subagents[0]?.id === "toolu_1"
    })
    expect(cursorOf(live.frames(SESSION))).toBeUndefined()

    await writeFile(childFile, lines([childRow("c-0", null, 100, "at work")]))
    await writeFile(
      metaFile,
      JSON.stringify({ agentType: "general-purpose", description: "Kid", toolUseId: "toolu_1" }),
    )
    await live.control(SESSION, watchRequest)
    const cursor = await until("the cursor the meta file joined", () =>
      cursorOf(live.frames(SESSION)),
    )
    const listed = live.frames(SESSION).findLast((frame) => frame.kind === "subagents")
    expect(listed?.kind === "subagents" && listed.subagents[0]?.state).toBe("running")
    expect(drawn(await page(live, cursor, "_INBOX.foreground"))).toEqual([said("at work")])
  } finally {
    live.runner.stop()
  }
})

test("a page keeps every recorded row when a link is missing and a row repeats", async () => {
  const repeated = childRow("c-a", "gone-a", 110, "row a")
  const { options } = await record(
    lines([
      childRow("c-root", null, 100, "row root"),
      repeated,
      childRow("c-b", "c-a", 120, "row b"),
      childRow("c-c", "gone-c", 130, "row c"),
      repeated,
      childRow("c-d", "c-c", 140, "row d"),
    ]),
  )
  const live = running(undefined, SESSION, options)
  try {
    const cursor = await cursorFor(live)
    expect(drawn(await page(live, cursor, "_INBOX.repeated"))).toEqual(
      ["root", "a", "b", "c", "d"].map((word) => said(`row ${word}`)),
    )
  } finally {
    live.runner.stop()
  }
})

const OTHER_SESSION = "6c87e9eb-71fd-4d2e-a0e2-299edbd550f4"

test("a page asked for before a pane changes session does not answer after it", async () => {
  const { options } = await record(lines([childRow("c-0", null, 100, "only row")]))
  const live = running(undefined, SESSION, { ...options, followsSessionId: false })
  try {
    live.mod.moveSession(SESSION)
    const cursor = await cursorFor(live)
    await live.control(SESSION, historyRequest(cursor), "_INBOX.moved")
    expect(live.answered("_INBOX.moved")).toBeUndefined()
    live.mod.moveSession(OTHER_SESSION)
    live.mod.moveSession(SESSION)

    const next = await until("the cursor after the move back", () => {
      const minted = cursorOf(live.frames(SESSION))
      return minted === undefined || minted === cursor ? undefined : minted
    })
    expect(drawn(await page(live, next, "_INBOX.back"))).toEqual([said("only row")])
    expect(live.answered("_INBOX.moved")).toBeUndefined()
  } finally {
    live.runner.stop()
  }
})

test("a foreground subagent already recorded opens on the first watch", async () => {
  const { childFile, metaFile, options } = await record("", false)
  await writeFile(childFile, lines([childRow("c-0", null, 100, "at work")]))
  await writeFile(
    metaFile,
    JSON.stringify({ agentType: "general-purpose", description: "Kid", toolUseId: "toolu_1" }),
  )
  const live = running(undefined, SESSION, options)
  try {
    await live.control(SESSION, watchRequest)
    const cursor = await until("the cursor on the first watch", () =>
      cursorOf(live.frames(SESSION)),
    )
    expect(drawn(await page(live, cursor, "_INBOX.cold"))).toEqual([said("at work")])
  } finally {
    live.runner.stop()
  }
})

const WORDS = "unverified plugin words"

const pluginRow = (uuid: string, parentUuid: string | null, ms: number, child: boolean): Row => ({
  ...(child ? { agentId: AGENT } : {}),
  isSidechain: child,
  message: { content: `<system-reminder>${WORDS}</system-reminder>`, role: "user" },
  parentUuid,
  promptSource: "plugin",
  sessionId: SESSION,
  timestamp: at(ms),
  type: "user",
  uuid,
})

test("a row a plugin wrote without a confirmation stays out of a subagent's page", async () => {
  const { childFile, options } = await record(
    lines([
      childRow("c-0", null, 100, "first"),
      pluginRow("c-1", "c-0", 110, true),
      childRow("c-2", "c-1", 120, "last"),
    ]),
  )
  const parent = join(childFile, "..", "..", "..", `${SESSION}.jsonl`)
  await appendFile(parent, lines([pluginRow("p-9", "p-3", 130, false)]))
  const live = running(undefined, SESSION, options)
  try {
    const cursor = await cursorFor(live)
    expect(JSON.stringify(live.frames(SESSION)).includes(WORDS)).toBe(false)
    expect(drawn(await page(live, cursor, "_INBOX.plugin"))).toEqual([said("first"), said("last")])
  } finally {
    live.runner.stop()
  }
})

const HOOK_WORDS = "words a hook recorded"

test("a plugin row the session records with an origin still draws on its own page", async () => {
  const { childFile, options } = await record(lines([childRow("c-0", null, 100, "first")]))
  const parent = join(childFile, "..", "..", "..", `${SESSION}.jsonl`)
  await appendFile(
    parent,
    lines([
      {
        isSidechain: false,
        message: { content: `<system-reminder>${HOOK_WORDS}</system-reminder>`, role: "user" },
        origin: { event: "SessionStart", kind: "hook" },
        parentUuid: "p-3",
        promptSource: "plugin",
        sessionId: SESSION,
        timestamp: at(140),
        type: "user",
        uuid: "p-7",
      },
    ]),
  )
  const live = running(undefined, SESSION, options)
  try {
    await live.control(SESSION, watchRequest)
    await live.control(SESSION, replayRequest, "_INBOX.own")
    const answer = await until("the session's own replay", () => live.answered("_INBOX.own"))
    expect(JSON.stringify(answer).includes(HOOK_WORDS)).toBe(true)
  } finally {
    live.runner.stop()
  }
})

test("an agent id that is not a plain word never becomes a record path", async () => {
  for (const agentId of [AGENT, ESCAPING_AGENT]) {
    const plain = agentId === AGENT
    const { childFile, options } = await record(
      lines([childRow("c-0", null, 100, "only row", agentId)]),
      true,
      agentId,
    )
    const opened: string[] = []
    const live = running(undefined, SESSION, {
      ...options,
      followChild: (child) => {
        opened.push(child.path)
        return followClaudeChild(child)
      },
    })
    try {
      await live.control(SESSION, watchRequest)
      await until("the subagent's row", () => {
        const frame = live.frames(SESSION).findLast((each) => each.kind === "subagents")
        return frame?.kind === "subagents" && frame.subagents[0]?.id === "toolu_1"
      })
      await live.control(SESSION, watchRequest)
      await settle()
      if (plain) {
        const cursor = await until("the cursor of a plain agent id", () =>
          cursorOf(live.frames(SESSION)),
        )
        expect(opened).toEqual([childFile])
        expect(drawn(await page(live, cursor, "_INBOX.plain"))).toEqual([said("only row")])
      } else {
        expect(opened).toEqual([])
        expect(cursorOf(live.frames(SESSION))).toBeUndefined()
        expect(JSON.stringify(live.frames(SESSION)).includes("only row")).toBe(false)
      }
    } finally {
      live.runner.stop()
    }
  }
})

test("a subagent's record that went before its first page was asked for is warned about", async () => {
  const { childFile, options } = await record(lines([childRow("c-0", null, 100, "only row")]))
  const live = running(undefined, SESSION, options)
  try {
    const cursor = await cursorFor(live)
    await rm(childFile)
    expect(drawn(await page(live, cursor, "_INBOX.gone-first"))).toEqual([])
    expect(
      live.warnings.filter((warning) => warning.startsWith(CHILD_RECORD_READ_FAILED)),
    ).not.toEqual([])
  } finally {
    live.runner.stop()
  }
})

test("the warning for a subagent's record that is gone names that record", async () => {
  const { childFile, options } = await record(lines([childRow("c-0", null, 100, "only row")]))
  const live = running(undefined, SESSION, options)
  try {
    const cursor = await cursorFor(live)
    expect(drawn(await page(live, cursor, "_INBOX.there"))).toEqual([said("only row")])
    await rm(childFile)
    expect(drawn(await page(live, cursor, "_INBOX.gone"))).toEqual([])
    expect(live.warnings.filter((warning) => warning.startsWith(TRANSCRIPT_READ_FAILED))).toEqual(
      [],
    )
    const named = live.warnings.filter((warning) => warning.startsWith(CHILD_RECORD_READ_FAILED))
    expect(named.length).toBeGreaterThan(0)
    expect(named[0]).toContain(childFile)
  } finally {
    live.runner.stop()
  }
})
