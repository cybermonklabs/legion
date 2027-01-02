import { describe, expect, test } from "bun:test"
import { appendFile, mkdir, writeFile } from "node:fs/promises"
import { join } from "node:path"
import type { AgentStreamFrame, AgentStreamReplay } from "@legion/contracts"
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories"
import { until } from "@legion/test-fixtures/wait"
import type { ModEvent } from "../hooks/mod-protocol"
import {
  CLAUDE_TOOL_RECORDS_MAX,
  type ClaudeToolRecord,
  claudeCallView,
  claudeResultView,
  claudeToolDescriber,
  claudeToolKind,
  claudeToolRecord,
  claudeToolRecords,
} from "../src/claude-tool-kinds"
import { type Running, replayRequest, running, settle, watchRequest } from "./agent-stream-harness"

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
  const row = {
    message: { content: [{ tool_use_id: "toolu_1", type: "tool_result" }], role: "user" },
    timestamp: at(30),
    toolUseResult: "Error: Exit code 137",
    type: "user",
  }
  const record = claudeToolRecord(row)
  expect(record).toEqual({ endedAt: Date.parse(at(30)), toolCallId: "toolu_1" })
  expect(
    describer.result({
      content: "Exit code 137",
      details: record,
      isError: true,
      timestamp: STARTED,
      toolCallId: "toolu_1",
      toolName: "Bash",
    }),
  ).toEqual({ endedAt: Date.parse(at(30)) })
})

test("a call the runtime recorded as denied is incomplete, and one record never answers for another call", () => {
  const describer = claudeToolDescriber()
  const row = {
    message: { content: [{ tool_use_id: "toolu_2", type: "tool_result" }], role: "user" },
    toolDenialKind: "user-rejected",
    toolUseResult: "User rejected tool use",
    type: "user",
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
      type: "user",
    }),
  ).toBeUndefined()
  expect(
    claudeToolRecord({ message: { content: "words", role: "user" }, type: "user" }),
  ).toBeUndefined()
})

test("the copy of a tool result that a model request holds keeps no record", () => {
  const message = { content: [{ tool_use_id: "toolu_1", type: "tool_result" }], role: "user" }
  expect(claudeToolRecord({ message, type: "user" })).toEqual({ toolCallId: "toolu_1" })
  expect(claudeToolRecord({ hash: "190a", message, type: "api-request-blob" })).toBeUndefined()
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

test("a subagent's row in the session's own file does not describe the session's call of the same id", async () => {
  const { configDir, file } = await session()
  const live = running(undefined, SESSION, {
    now: () => STARTED,
    transcript: { configDir, sessionId: SESSION },
  })
  const written = (content: string) => ({
    newTodos: [{ content, status: "completed" }],
    oldTodos: [],
  })
  const todos = written("the session's").newTodos
  const call = CALL("toolu_todo", "TodoWrite", { todos }, "p-4", "p-3")
  try {
    await live.control(SESSION, watchRequest)
    await settle()
    await appendFile(
      file,
      lines([
        call,
        RESULT("toolu_todo", written("the session's"), "p-5", "p-4"),
        {
          ...RESULT("toolu_todo", written("the subagent's"), "s-1", "p-4"),
          agentId: "ab12cd34ef56gh78i",
          isSidechain: true,
        },
      ]),
    )
    await until("the rows were read", () =>
      live.frames(SESSION).some((frame) => frame.kind === "plan" && frame.entries.length > 0),
    )
    live.mod.push(call as never, liveResult("p-5", "toolu_todo", "TodoWrite"))
    const view = await until("the live result's view", () => {
      const result = results(live.frames(SESSION)).findLast(
        (each) => each.toolCallId === "toolu_todo",
      )
      return result?.view
    })
    expect(view).toMatchObject({ changes: [{ content: "the session's", to: "completed" }] })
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

const OUTCOME = {
  content: "",
  details: undefined,
  isError: false,
  timestamp: STARTED,
  toolCallId: "toolu_big",
  toolName: "Edit",
}

test("a live result and a cold replay give one end time, the result row's own", async () => {
  const { configDir, file } = await session()
  const live = running(undefined, SESSION, {
    now: () => STARTED,
    transcript: { configDir, sessionId: SESSION },
  })
  const todos = [{ content: "Read the notes", status: "completed" }]
  const written: Row[] = [
    CALL("toolu_late", "TodoWrite", { todos }, "p-4", "p-3"),
    {
      ...RESULT("toolu_late", { newTodos: todos, oldTodos: [] }, "p-5", "p-4"),
      timestamp: at(40),
    },
    CALL("toolu_shell", "Bash", { command: "wc -l" }, "p-6", "p-5"),
    {
      ...RESULT("toolu_shell", { interrupted: false, stdout: "3" }, "p-7", "p-6"),
      timestamp: at(50),
    },
  ]
  let ends: { shell: number | undefined; todo: number | undefined } = {
    shell: undefined,
    todo: undefined,
  }
  const endOf = (frames: readonly AgentStreamFrame[], id: string) =>
    results(frames).findLast((each) => each.toolCallId === id)?.endedAt
  try {
    await live.control(SESSION, watchRequest)
    await settle()
    live.mod.push(
      CALL("toolu_late", "TodoWrite", { todos }, "p-4", "p-3") as never,
      { ...liveResult("p-5", "toolu_late", "TodoWrite"), at: STARTED + 95 },
      CALL("toolu_shell", "Bash", { command: "wc -l" }, "p-6", "p-5") as never,
      { ...liveResult("p-7", "toolu_shell", "Bash"), at: STARTED + 96 },
    )
    await settle()
    await appendFile(file, lines(written))
    ends = await until("both live end times", () => {
      const frames = live.frames(SESSION)
      const todo = endOf(frames, "toolu_late")
      const shell = endOf(frames, "toolu_shell")
      return todo === undefined || shell === undefined ? undefined : { shell, todo }
    })
  } finally {
    live.runner.stop()
  }
  expect(ends).toEqual({ shell: Date.parse(at(50)), todo: Date.parse(at(40)) })
  const cold = running(undefined, SESSION, {
    now: () => STARTED,
    transcript: { configDir, sessionId: SESSION },
  })
  try {
    await cold.control(SESSION, watchRequest)
    await cold.control(SESSION, replayRequest, "_INBOX.cold")
    const answer = (await until("the cold replay", () =>
      cold.answered("_INBOX.cold"),
    )) as AgentStreamReplay
    expect({
      shell: endOf(answer.frames, "toolu_shell"),
      todo: endOf(answer.frames, "toolu_late"),
    }).toEqual(ends)
  } finally {
    cold.runner.stop()
  }
})

test("a record keeps the view its caps allow, not the raw patch, and its row's end time", () => {
  const row = RESULT(
    "toolu_big",
    {
      filePath: "/w/a.ts",
      structuredPatch: Array.from({ length: 400 }, (_, index) => ({
        lines: ["-old", "+new"],
        newLines: 1,
        newStart: index + 1,
        oldLines: 1,
        oldStart: index + 1,
      })),
    },
    "r-1",
    "r-0",
  )
  const record = claudeToolRecord(row)
  expect(record?.endedAt).toBe(Date.parse(at(30)))
  expect(JSON.stringify(record)).not.toContain("structuredPatch")
  expect(JSON.stringify(record).length).toBeLessThan(JSON.stringify(row).length)
  const described = claudeToolDescriber().result({ ...OUTCOME, details: record })
  expect(described.endedAt).toBe(Date.parse(at(30)))
  expect(described.view).toMatchObject({ kind: "edit" })
  expect(
    claudeToolDescriber().result({ ...OUTCOME, details: record, toolName: "TaskGet" }).view,
  ).toBeUndefined()
})

test("a task edit's record holds its change to the list, and a page's row-local record reads it from the session's store", () => {
  const row = {
    message: { content: [{ tool_use_id: "toolu_task", type: "tool_result" }], role: "user" },
    timestamp: at(30),
    toolUseResult: { success: true, taskId: "1", updatedFields: ["status"] },
    type: "user",
  }
  const before = [{ content: "Read the notes", status: "pending" as const }]
  const after = [{ content: "Read the notes", status: "completed" as const }]
  const change = [{ content: "Read the notes", from: "pending", to: "completed" }]
  const live = claudeToolRecord(row, (id) => (id === "toolu_task" ? { after, before } : undefined))
  expect(live).toMatchObject({ group: "taskEdits", view: { changes: change, kind: "plan" } })
  const local = claudeToolRecord(row)
  expect(local).not.toHaveProperty("view")
  const outcome = {
    content: "Updated task #1 status",
    details: local,
    isError: false,
    timestamp: STARTED,
    toolCallId: "toolu_task",
    toolName: "TaskUpdate",
  }
  const store = claudeToolRecords()
  if (live !== undefined) store.keep(live)
  expect(claudeToolDescriber(store.read).result(outcome).view).toMatchObject({ changes: change })
  expect(claudeToolDescriber().result(outcome).view).toBeUndefined()
  expect(
    claudeToolDescriber(store.read).result({ ...outcome, toolName: "TaskGet" }).view,
  ).toBeUndefined()
})

test("the session's store keeps the newest records and lets the oldest go", () => {
  const store = claudeToolRecords()
  const record = (index: number): ClaudeToolRecord => ({
    endedAt: STARTED + index,
    toolCallId: `toolu_fill_${index}`,
  })
  for (let index = 0; index <= CLAUDE_TOOL_RECORDS_MAX; index += 1) store.keep(record(index))
  expect(store.read("toolu_fill_0")).toBeUndefined()
  expect(store.read("toolu_fill_1")).toEqual(record(1))
  expect(store.read(`toolu_fill_${CLAUDE_TOOL_RECORDS_MAX}`)).toEqual(
    record(CLAUDE_TOOL_RECORDS_MAX),
  )
  store.clear()
  expect(store.read(`toolu_fill_${CLAUDE_TOOL_RECORDS_MAX}`)).toBeUndefined()
})

describe("a Claude Code call whose turn ended with no result", () => {
  const BASH = "toolu_017qMAjm23LBKevmjqUBwTfJ"
  const SLEEP = {
    command: "python3 -c 'import time; time.sleep(30)'",
    description: "Sleep for 30 seconds",
  }
  const REJECTED =
    "The user doesn't want to proceed with this tool use. The tool use was rejected (eg. if it was a file edit, the new_string was NOT written to the file). STOP what you are doing and wait for the user to tell you how to proceed."
  const row = (uuid: string, parentUuid: string | null, time: number, fields: Row): Row => ({
    isSidechain: false,
    parentUuid,
    sessionId: SESSION,
    timestamp: at(time),
    uuid,
    ...fields,
  })
  const ran = (from: number): Row[] => [
    row("k-1", null, from, {
      message: { content: "Call the Bash tool once, in the foreground.", role: "user" },
      promptSource: "typed",
      type: "user",
    }),
    { ...CALL(BASH, "Bash", SLEEP, "k-2", "k-1"), timestamp: at(from + 1_000) },
  ]
  const stopped = (from: number): Row[] => [
    row("k-3", "k-2", from + 3_000, {
      message: {
        content: [{ content: REJECTED, is_error: true, tool_use_id: BASH, type: "tool_result" }],
        role: "user",
      },
      toolDenialKind: "user-rejected",
      toolUseResult: "User rejected tool use",
      type: "user",
    }),
    row("k-4", "k-3", from + 3_002, {
      message: {
        content: [{ text: "[Request interrupted by user for tool use]", type: "text" }],
        role: "user",
      },
      type: "user",
    }),
  ]

  function callStatuses(frames: readonly AgentStreamFrame[]): Record<string, string> {
    const opened = new Map<string, string>()
    const ended = new Map<string, string>()
    for (const part of calls(frames)) opened.set(part.toolCallId, part.status ?? "none")
    for (const result of results(frames)) {
      ended.set(result.toolCallId, result.status ?? (result.isError ? "failed" : "completed"))
    }
    return Object.fromEntries([...opened].map(([id, status]) => [id, ended.get(id) ?? status]))
  }

  async function read(
    rows: readonly Row[],
    startedAt: number,
    later?: (live: Running, file: string) => Promise<void>,
  ) {
    const configDir = temp()
    const project = join(configDir, "projects", "-workspace")
    await mkdir(project, { recursive: true })
    const file = join(project, `${SESSION}.jsonl`)
    await writeFile(file, lines(rows))
    const live = running(undefined, SESSION, {
      now: () => STARTED,
      startedAt,
      transcript: { configDir, sessionId: SESSION },
    })
    try {
      await live.control(SESSION, watchRequest)
      await live.control(SESSION, replayRequest, "_INBOX.first")
      await until("the first replay", () => live.answered("_INBOX.first"))
      await later?.(live, file)
      await live.control(SESSION, replayRequest, "_INBOX.replay")
      const answer = (await until("the replay", () =>
        live.answered("_INBOX.replay"),
      )) as AgentStreamReplay
      return {
        live: callStatuses(live.frames(SESSION))[BASH],
        replayed: callStatuses(answer.frames)[BASH],
      }
    } finally {
      live.runner.stop()
    }
  }

  test("reads incomplete in the replay after a restart when the Claude Code process that ran it is gone", async () => {
    const { live, replayed } = await read(ran(-60_000), STARTED)
    expect(replayed).toBe("incomplete")
    expect([undefined, "incomplete"]).toContain(live)
  })

  test("stays open after a restart of the live view while the Claude Code process that runs it goes on", async () => {
    expect(await read(ran(-60_000), STARTED - 120_000)).toEqual({
      live: undefined,
      replayed: "none",
    })
  })

  test("reads incomplete when a person's stop cut it, live and in the replay", async () => {
    const [prompt, call, ...kept] = [...ran(1_000), ...stopped(1_000)]
    if (prompt === undefined || call === undefined) throw new Error("no recorded rows")
    const shown = await read([prompt], STARTED - 120_000, async (live, file) => {
      live.mod.push(
        { kind: "turn-start", turnId: "turn-cut" },
        {
          at: STARTED + 2_000,
          done: true,
          index: 0,
          kind: "step",
          model: "standin-model",
          parts: [{ args: JSON.stringify(SLEEP), id: BASH, name: "Bash", type: "tool-call" }],
          stopReason: "tool_use",
          turnId: "turn-cut",
        },
        {
          at: STARTED + 4_000,
          door: "tool-result",
          kind: "append",
          message: {
            content: [
              { content: REJECTED, is_error: true, tool_use_id: BASH, type: "tool_result" },
            ],
            role: "user",
            type: "user",
          },
          origin: { kind: "tool", tool: "Bash" },
          uuid: "k-3",
        },
        { kind: "turn-complete", stopReason: "aborted", turnId: "turn-cut" },
      )
      await settle()
      await appendFile(file, lines([call, ...kept]))
      await until("the stopped call live as incomplete", () =>
        callStatuses(live.frames(SESSION))[BASH] === "incomplete" ? true : undefined,
      )
    })
    expect(shown).toEqual({ live: "incomplete", replayed: "incomplete" })
  })
})
