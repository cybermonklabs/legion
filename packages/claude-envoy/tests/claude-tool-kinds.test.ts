import { expect, test } from "bun:test"
import { appendFile, mkdir, writeFile } from "node:fs/promises"
import { join } from "node:path"
import type { AgentStreamFrame, AgentStreamReplay } from "@legion/contracts"
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories"
import { until } from "@legion/test-fixtures/wait"
import type { ModEvent } from "../hooks/mod-protocol"
import {
  claudeCallView,
  claudeResultView,
  claudeToolDescriber,
  claudeToolKind,
  claudeToolRecord,
} from "../src/claude-tool-kinds"
import { replayRequest, running, settle, watchRequest } from "./agent-stream-harness"

const temp = temporaryDirectories("claude-tool-kinds-")

const SESSION = "6c87e9eb-71fd-4d2e-a0e2-299edbd550f5"
const STARTED = Date.parse("2026-12-29T06:00:00.000Z")

type Row = Record<string, unknown>

const at = (ms: number): string => new Date(STARTED + ms).toISOString()

const lines = (rows: readonly Row[]): string =>
  `${rows.map((row) => JSON.stringify(row)).join("\n")}\n`

test("each Claude Code tool takes its kind, and an unknown or MCP tool takes other", () => {
  const kinds = [
    ["Bash", "execute"],
    ["Read", "read"],
    ["Edit", "edit"],
    ["MultiEdit", "edit"],
    ["NotebookEdit", "edit"],
    ["Write", "edit"],
    ["Grep", "search"],
    ["Glob", "search"],
    ["WebFetch", "fetch"],
    ["WebSearch", "fetch"],
    ["AskUserQuestion", "question"],
    ["Agent", "subagent"],
    ["Task", "subagent"],
    ["TaskCreate", "plan"],
    ["TaskUpdate", "plan"],
    ["TaskList", "plan"],
    ["TaskGet", "plan"],
    ["TodoWrite", "plan"],
    ["SendMessage", "other"],
    ["TaskStop", "other"],
    ["mcp__slack__send_message", "other"],
    ["NoSuchTool", "other"],
  ] as const
  for (const [name, kind] of kinds) expect([name, claudeToolKind(name)]).toEqual([name, kind])
})

test("a call's view holds what the call's own record names", () => {
  expect(claudeCallView("Read", { file_path: "/w/notes.txt", limit: 20, offset: 5 })).toEqual({
    kind: "read",
    limit: 20,
    line: 5,
    path: "/w/notes.txt",
  })
  expect(claudeCallView("Read", { file_path: "/w/notes.txt" })).toEqual({
    kind: "read",
    path: "/w/notes.txt",
  })
  expect(claudeCallView("Bash", { command: "ls -l", description: "List" })).toEqual({
    command: "ls -l",
    kind: "execute",
  })
  expect(
    claudeCallView("Edit", { file_path: "/w/a.ts", new_string: "b", old_string: "a" }),
  ).toEqual({ kind: "edit", path: "/w/a.ts" })
  expect(claudeCallView("NotebookEdit", { notebook_path: "/w/a.ipynb" })).toEqual({
    kind: "edit",
    path: "/w/a.ipynb",
  })
  expect(claudeCallView("Grep", { path: "/w/src", pattern: "needle" })).toEqual({
    kind: "search",
    path: "/w/src",
    query: "needle",
  })
  expect(claudeCallView("WebFetch", { prompt: "read it", url: "https://example.test/a" })).toEqual({
    kind: "fetch",
    url: "https://example.test/a",
  })
  expect(claudeCallView("WebSearch", { query: "legion agent stream" })).toEqual({
    kind: "fetch",
    query: "legion agent stream",
  })
  expect(
    claudeCallView("Agent", {
      description: "Count the notes",
      prompt: "count\nthe lines",
      subagent_type: "general-purpose",
    }),
  ).toEqual({
    kind: "subagent",
    tasks: [{ agent: "general-purpose", title: "Count the notes" }],
  })
  expect(claudeCallView("Task", { prompt: "count the lines\nand report" })).toEqual({
    kind: "subagent",
    tasks: [{ title: "count the lines" }],
  })
  expect(claudeCallView("TaskCreate", { subject: "Read the notes" })).toEqual({ kind: "plan" })
  expect(
    claudeCallView("TodoWrite", {
      todos: [{ activeForm: "Reading", content: "Read the notes", status: "in_progress" }],
    }),
  ).toEqual({
    kind: "plan",
    plan: { entries: [{ content: "Read the notes", status: "in_progress" }] },
  })
  expect(
    claudeCallView("AskUserQuestion", {
      questions: [
        {
          multiSelect: true,
          options: [{ label: "Yes" }, { label: "No" }],
          question: "Ship it?",
        },
        { options: [], question: "Why?" },
      ],
    }),
  ).toEqual({
    kind: "question",
    more: [{ choices: [], question: "Why?" }],
    question: { choices: ["Yes", "No"], multiple: true, question: "Ship it?" },
  })
  expect(claudeCallView("Bash", {})).toBeUndefined()
  expect(claudeCallView("SendMessage", { message: "hello", to: "a1" })).toBeUndefined()
})

test("a result's view holds what the result's own record names", () => {
  expect(
    claudeResultView("Edit", {
      filePath: "/w/a.ts",
      structuredPatch: [
        {
          lines: [" keep", "-old", "+new"],
          newLines: 2,
          newStart: 10,
          oldLines: 2,
          oldStart: 10,
        },
      ],
    }),
  ).toEqual({
    diff: {
      files: [
        {
          hunks: [
            {
              lines: [
                { kind: "context", text: "keep" },
                { kind: "removed", text: "old" },
                { kind: "added", text: "new" },
              ],
              newStart: 10,
              oldStart: 10,
            },
          ],
          path: "/w/a.ts",
        },
      ],
    },
    kind: "edit",
  })
  expect(claudeResultView("Edit", { filePath: "/w/a.ts" })).toBeUndefined()
  expect(
    claudeResultView("TodoWrite", {
      newTodos: [
        { content: "Read the notes", status: "completed" },
        { content: "Write the summary", status: "in_progress" },
      ],
      oldTodos: [
        { content: "Read the notes", status: "in_progress" },
        { content: "Write the summary", status: "pending" },
      ],
    }),
  ).toEqual({
    changes: [
      { content: "Read the notes", from: "in_progress", to: "completed" },
      { content: "Write the summary", from: "pending", to: "in_progress" },
    ],
    kind: "plan",
    plan: {
      entries: [
        { content: "Read the notes", status: "completed" },
        { content: "Write the summary", status: "in_progress" },
      ],
    },
  })
  expect(
    claudeResultView("TaskList", {
      tasks: [
        { blockedBy: [], id: "1", status: "in_progress", subject: "Read the notes" },
        { blockedBy: ["1"], id: "2", status: "pending", subject: "Write the summary" },
      ],
    }),
  ).toEqual({
    kind: "plan",
    plan: {
      entries: [
        { content: "Read the notes", status: "in_progress" },
        { blocker: "Read the notes", content: "Write the summary", status: "blocked" },
      ],
    },
  })
  expect(
    claudeResultView("TaskUpdate", { statusChange: { from: "pending", to: "completed" } }),
  ).toBeUndefined()
  expect(claudeResultView("Bash", { interrupted: false, stdout: "slept" })).toBeUndefined()
})

test("a shell command that left with a non-zero code is failed, not an exit code read from words", () => {
  const describer = claudeToolDescriber()
  const record = claudeToolRecord({
    message: { content: [{ tool_use_id: "toolu_1", type: "tool_result" }], role: "user" },
    toolUseResult: "Error: Exit code 137",
  })
  expect(record).toBeUndefined()
  expect(
    describer.result({
      content: "Exit code 137",
      details: record,
      isError: true,
      timestamp: STARTED,
      toolCallId: "toolu_1",
      toolName: "Bash",
    }),
  ).toEqual({})
})

test("a call the runtime recorded as denied is incomplete, and one record never answers for another call", () => {
  const describer = claudeToolDescriber()
  const row = {
    message: { content: [{ tool_use_id: "toolu_2", type: "tool_result" }], role: "user" },
    toolDenialKind: "user-rejected",
    toolUseResult: "User rejected tool use",
  }
  const record = claudeToolRecord(row)
  expect(record).toEqual({ denied: true, toolCallId: "toolu_2" })
  const outcome = {
    content: "",
    isError: true,
    timestamp: STARTED,
    toolName: "Edit",
  }
  expect(describer.result({ ...outcome, details: record, toolCallId: "toolu_2" })).toEqual({
    status: "incomplete",
  })
  expect(describer.result({ ...outcome, details: record, toolCallId: "toolu_other" })).toEqual({})
})

test("a row with two tool results keeps no record, and a row with none keeps none", () => {
  expect(
    claudeToolRecord({
      message: {
        content: [
          { tool_use_id: "toolu_1", type: "tool_result" },
          { tool_use_id: "toolu_2", type: "tool_result" },
        ],
        role: "user",
      },
      toolUseResult: { filePath: "/w/a.ts", structuredPatch: [] },
    }),
  ).toBeUndefined()
  expect(claudeToolRecord({ message: { content: "words", role: "user" } })).toBeUndefined()
})

const CALL = (id: string, name: string, input: Row, uuid: string, parentUuid: string): Row => ({
  isSidechain: false,
  message: {
    content: [{ id, input, name, type: "tool_use" }],
    id: `msg_${uuid}`,
    model: "standin-model",
    role: "assistant",
  },
  parentUuid,
  sessionId: SESSION,
  timestamp: at(20),
  type: "assistant",
  uuid,
})

const RESULT = (id: string, outcome: unknown, uuid: string, parentUuid: string): Row => ({
  isSidechain: false,
  message: { content: [{ content: "done", tool_use_id: id, type: "tool_result" }], role: "user" },
  parentUuid,
  sessionId: SESSION,
  timestamp: at(30),
  toolUseResult: outcome,
  type: "user",
  uuid,
})

const PATCH = [{ lines: ["-old", "+new"], newLines: 1, newStart: 3, oldLines: 1, oldStart: 3 }]

const sessionRows = (): Row[] => [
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
  CALL(
    "toolu_edit",
    "Edit",
    { file_path: "/w/a.ts", new_string: "new", old_string: "old" },
    "p-2",
    "p-1",
  ),
  RESULT("toolu_edit", { filePath: "/w/a.ts", structuredPatch: PATCH }, "p-3", "p-2"),
]

async function session(): Promise<{ readonly file: string; readonly configDir: string }> {
  const configDir = temp()
  const project = join(configDir, "projects", "-workspace")
  await mkdir(project, { recursive: true })
  const file = join(project, `${SESSION}.jsonl`)
  await writeFile(file, lines(sessionRows()))
  return { configDir, file }
}

const calls = (frames: readonly AgentStreamFrame[]) =>
  frames.flatMap((frame) =>
    frame.kind === "message"
      ? frame.message.parts.flatMap((part) => (part.type === "tool-call" ? [part] : []))
      : [],
  )

const results = (frames: readonly AgentStreamFrame[]) =>
  frames.flatMap((frame) => (frame.kind === "tool-result" ? [frame.result] : []))

test("a replay of a recorded session carries each call's kind and view and each result's", async () => {
  const { configDir } = await session()
  const live = running(undefined, SESSION, {
    now: () => STARTED,
    transcript: { configDir, sessionId: SESSION },
  })
  try {
    await live.control(SESSION, watchRequest)
    await live.control(SESSION, replayRequest, "_INBOX.replay")
    const answer = (await until("the replay", () =>
      live.answered("_INBOX.replay"),
    )) as AgentStreamReplay
    const call = calls(answer.frames).at(-1)
    expect(call).toMatchObject({
      kind: "edit",
      toolName: "Edit",
      view: { kind: "edit", path: "/w/a.ts" },
    })
    expect(call?.startedAt).toBeUndefined()
    expect(call?.status).toBeUndefined()
    expect(results(answer.frames).at(-1)).toMatchObject({
      endedAt: Date.parse(at(30)),
      status: "completed",
      view: {
        diff: {
          files: [
            {
              hunks: [
                {
                  lines: [
                    { kind: "removed", text: "old" },
                    { kind: "added", text: "new" },
                  ],
                  newStart: 3,
                  oldStart: 3,
                },
              ],
              path: "/w/a.ts",
            },
          ],
        },
        kind: "edit",
      },
    })
  } finally {
    live.runner.stop()
  }
})

const liveResult = (
  uuid: string,
  id: string,
  tool: string,
): Extract<ModEvent, { kind: "append" }> => ({
  at: STARTED + 40,
  door: "tool-result",
  kind: "append",
  message: {
    content: [{ content: "done", tool_use_id: id, type: "tool_result" }],
    role: "user",
    type: "user",
  },
  origin: { kind: "tool", tool },
  uuid,
})

test("a result the mod reports before its row is read still carries the record's view", async () => {
  const { configDir, file } = await session()
  const live = running(undefined, SESSION, {
    now: () => STARTED,
    transcript: { configDir, sessionId: SESSION },
  })
  try {
    await live.control(SESSION, watchRequest)
    await settle()
    const todos = [{ content: "Read the notes", status: "completed" }]
    live.mod.push(
      CALL("toolu_todo", "TodoWrite", { todos }, "p-4", "p-3") as never,
      liveResult("p-5", "toolu_todo", "TodoWrite"),
    )
    await settle()
    await appendFile(
      file,
      lines([
        CALL("toolu_todo", "TodoWrite", { todos }, "p-4", "p-3"),
        {
          ...RESULT("toolu_todo", { newTodos: todos, oldTodos: [] }, "p-5", "p-4"),
          timestamp: at(40),
        },
      ]),
    )
    const view = await until("the live result's view", () => {
      const result = results(live.frames(SESSION)).findLast(
        (each) => each.toolCallId === "toolu_todo",
      )
      return result?.view
    })
    expect(view).toEqual({
      changes: [{ content: "Read the notes", to: "completed" }],
      kind: "plan",
      plan: { entries: [{ content: "Read the notes", status: "completed" }] },
    })
  } finally {
    live.runner.stop()
  }
})

const CHILD = "ab12cd34ef56gh78i"

test("a subagent's page carries the kinds and views of that subagent's own record", async () => {
  const configDir = temp()
  const project = join(configDir, "projects", "-workspace")
  await mkdir(join(project, SESSION, "subagents"), { recursive: true })
  await writeFile(
    join(project, `${SESSION}.jsonl`),
    lines([
      ...sessionRows(),
      CALL("toolu_agent", "Agent", { description: "Kid", prompt: "do it" }, "p-4", "p-3"),
      {
        ...RESULT(
          "toolu_agent",
          { agentId: CHILD, isAsync: true, status: "async_launched" },
          "p-5",
          "p-4",
        ),
        timestamp: at(40),
      },
    ]),
  )
  const child = (row: Row): Row => ({ ...row, agentId: CHILD, isSidechain: true })
  await writeFile(
    join(project, SESSION, "subagents", `agent-${CHILD}.jsonl`),
    lines([
      child({ ...CALL("toolu_kid", "Bash", { command: "wc -l notes.txt" }, "c-1", "p-5") }),
      child(RESULT("toolu_kid", { interrupted: false, stdout: "3" }, "c-2", "c-1")),
      child({ ...CALL("toolu_kid_edit", "Write", { file_path: "/w/out.txt" }, "c-3", "c-2") }),
      child({
        ...RESULT(
          "toolu_kid_edit",
          { filePath: "/w/out.txt", structuredPatch: PATCH },
          "c-4",
          "c-3",
        ),
      }),
    ]),
  )
  const live = running(undefined, SESSION, {
    now: () => STARTED,
    transcript: { configDir, sessionId: SESSION },
  })
  try {
    await live.control(SESSION, watchRequest)
    const cursor = await until("the subagent's cursor", () => {
      const rows = live.frames(SESSION).findLast((frame) => frame.kind === "subagents")
      return rows?.kind === "subagents" ? rows.subagents[0]?.transcriptCursor : undefined
    })
    await live.control(SESSION, { before: cursor, type: "history", v: 1 }, "_INBOX.child")
    const page = await until("the subagent's page", () => live.answered("_INBOX.child"))
    expect(calls(page.frames).map((call) => [call.toolName, call.kind, call.view])).toEqual([
      ["Bash", "execute", { command: "wc -l notes.txt", kind: "execute" }],
      ["Write", "edit", { kind: "edit", path: "/w/out.txt" }],
    ])
    expect(results(page.frames).map((result) => [result.status, result.view?.kind])).toEqual([
      ["completed", undefined],
      ["completed", "edit"],
    ])
  } finally {
    live.runner.stop()
  }
})
