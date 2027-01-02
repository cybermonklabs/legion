import { expect, test } from "bun:test"
import { readFileSync } from "node:fs"
import { join } from "node:path"
import {
  AGENT_STREAM_WORK_LIMITS,
  type AgentStreamPlanEntry,
  type AgentStreamSubagent,
} from "@legion/contracts"
import { ClaudeWork, type ClaudeWorkDeps } from "../src/claude-work"

type Row = Record<string, unknown>

const FIXTURES = join(import.meta.dir, "fixtures", "claude")

function rows(name: string): Row[] {
  return readFileSync(join(FIXTURES, name), "utf8")
    .trimEnd()
    .split("\n")
    .map((line) => JSON.parse(line) as Row)
}

const tasks = rows("work-2.1.311-tasks.jsonl")
const todos = rows("work-2.1.311-todowrite.jsonl")
const interrupted = rows("work-2.1.311-interrupted.jsonl")
const resumed = rows("work-2.1.311-resumed.jsonl")
const localCommand = rows("work-2.1.311-local-command.jsonl")
const resumeRace = rows("work-2.1.311-resume-race.jsonl")
const twoIdle = rows("work-2.1.311-two-idle.jsonl")
const restartQueued = rows("work-2.1.311-restart-queued.jsonl")
const stopAll = rows("work-2.1.311-stop-all.jsonl")
const nestedAgent = rows("work-2.1.311-nested-agent.jsonl")
const stopAllOneEnded = rows("work-2.1.311-stop-all-one-ended.jsonl")
const nestedParent = rows("work-2.1.310-nested.jsonl")
const nestedChild = rows("work-2.1.310-nested/subagents/agent-a1086db7cc924ddaf.jsonl")

const at = (time: string): number => Date.parse(`2026-12-28T${time}Z`)
const BEFORE_ROWS = at("21:00:00.000")
const AFTER_ROWS = at("22:00:00.000")

interface Shown {
  readonly plan: readonly AgentStreamPlanEntry[]
  readonly subagents: readonly AgentStreamSubagent[]
}

function watching(startedAt: number, more: Pick<ClaudeWorkDeps, "transcriptCursor"> = {}) {
  const shown: Shown[] = []
  const work = new ClaudeWork({
    ...more,
    publish: (plan, subagents) => void shown.push({ plan, subagents }),
    startedAt,
  })
  return {
    shown,
    work,
    feed(fed: readonly Row[]): void {
      for (const row of fed) work.row(row)
    },
    last(): Shown {
      const latest = shown.at(-1)
      if (latest === undefined) throw new Error("nothing was published")
      return latest
    },
  }
}

function plans(shown: readonly Shown[]): (readonly AgentStreamPlanEntry[])[] {
  const distinct: (readonly AgentStreamPlanEntry[])[] = []
  for (const { plan } of shown) {
    if (JSON.stringify(plan) !== JSON.stringify(distinct.at(-1))) distinct.push(plan)
  }
  return distinct
}

function says(row: Row, word: string): boolean {
  return JSON.stringify(row["message"] ?? null).includes(word)
}

function through(fed: readonly Row[], toolUseId: string): Row[] {
  const end = fed.findIndex((row) => says(row, toolUseId))
  if (end === -1) throw new Error(`no row names ${toolUseId}`)
  return fed.slice(0, end + 1)
}

function resultOf(fed: readonly Row[], toolUseId: string): Row[] {
  const end = fed.findIndex((row) => says(row, `"tool_use_id":"${toolUseId}"`))
  if (end === -1) throw new Error(`no row answers ${toolUseId}`)
  return fed.slice(0, end + 1)
}

function prompt(text: string, time: string): Row {
  const first = tasks.find((row) => row["type"] === "user" && row["promptSource"] === "sdk")
  return {
    ...first,
    message: { content: text, role: "user" },
    timestamp: `2026-12-28T${time}Z`,
    uuid: `prompt-${time}`,
  }
}

function created(id: string, subject: string, time: string): Row[] {
  const call = tasks.find((row) => says(row, '"TaskCreate"'))
  const result = tasks.find((row) => fields(row["toolUseResult"])?.["task"] !== undefined)
  const toolUseId = `toolu_create_${id}`
  return [
    {
      ...call,
      message: {
        content: [
          {
            id: toolUseId,
            input: { description: subject, subject },
            name: "TaskCreate",
            type: "tool_use",
          },
        ],
        id: `msg_create_${id}`,
        role: "assistant",
      },
      timestamp: `2026-12-28T${time}Z`,
    },
    {
      ...result,
      message: {
        content: [
          {
            content: `Task #${id} created successfully: ${subject}`,
            tool_use_id: toolUseId,
            type: "tool_result",
          },
        ],
        role: "user",
      },
      timestamp: `2026-12-28T${time}Z`,
      toolUseResult: { task: { id, subject } },
    },
  ]
}

function fields(value: unknown): Row | undefined {
  return value !== null && typeof value === "object" ? (value as Row) : undefined
}

const READ = "Read the notes"
const WRITE = "Write the summary"

test("Claude Code's task tools rebuild the to-do list, its blocked tasks and its deletions", () => {
  const view = watching(BEFORE_ROWS)
  view.feed(tasks)
  expect(plans(view.shown)).toEqual([
    [{ content: READ, status: "pending" }],
    [
      { content: READ, status: "pending" },
      { content: WRITE, status: "pending" },
    ],
    [
      { content: READ, status: "in_progress" },
      { content: WRITE, status: "pending" },
    ],
    [
      { content: READ, status: "in_progress" },
      { blocker: READ, content: WRITE, status: "blocked" },
    ],
    [
      { content: READ, status: "completed" },
      { content: WRITE, status: "pending" },
    ],
    [
      { content: READ, status: "completed" },
      { content: WRITE, status: "pending" },
      { content: "Drop this one", status: "pending" },
    ],
    [
      { content: READ, status: "completed" },
      { content: WRITE, status: "pending" },
    ],
    [
      { content: READ, status: "completed" },
      { content: WRITE, status: "in_progress" },
    ],
    [
      { content: READ, status: "completed" },
      { content: WRITE, status: "completed" },
    ],
  ])
})

test("a TaskList answer replaces the tasks the transcript built", () => {
  const view = watching(BEFORE_ROWS)
  const list = tasks.find((row) => fields(row["toolUseResult"])?.["tasks"] !== undefined)
  if (list === undefined) throw new Error("the fixture holds no TaskList answer")
  const call = tasks.find((row) => says(row, '"TaskList"'))
  if (call === undefined) throw new Error("the fixture holds no TaskList call")
  view.feed([call, list])
  expect(view.last().plan).toEqual([
    { content: READ, status: "completed" },
    { content: WRITE, status: "pending" },
  ])
})

test("a prompt after a finished task list clears it, and later tasks start a new list", () => {
  const view = watching(BEFORE_ROWS)
  view.feed(tasks)
  view.work.row(prompt("next", "21:25:00.000"))
  expect(view.last().plan).toEqual([])
  view.feed(created("4", "Plan the next step", "21:25:01.000"))
  expect(view.last().plan).toEqual([{ content: "Plan the next step", status: "pending" }])
})

test("a prompt while a task is open keeps the whole list", () => {
  const view = watching(BEFORE_ROWS)
  view.feed(resultOf(tasks, "toolu_msg_007_0"))
  view.work.row(prompt("next", "21:24:15.000"))
  expect(view.last().plan).toEqual([
    { content: READ, status: "completed" },
    { content: WRITE, status: "pending" },
  ])
})

test("TodoWrite sends each list it writes, and a prompt after a finished list clears it", () => {
  const view = watching(BEFORE_ROWS)
  view.feed(todos)
  expect(plans(view.shown)).toEqual([
    [
      { content: READ, status: "in_progress" },
      { content: WRITE, status: "pending" },
    ],
    [
      { content: READ, status: "completed" },
      { content: WRITE, status: "in_progress" },
    ],
    [
      { content: READ, status: "completed" },
      { content: WRITE, status: "completed" },
    ],
  ])
  view.work.row(prompt("next", "21:25:00.000"))
  expect(view.last().plan).toEqual([])
})

test("the to-do family the model wrote last is the list shown", () => {
  const view = watching(BEFORE_ROWS)
  view.feed(resultOf(tasks, "toolu_msg_001_1"))
  view.feed(todos.slice(0, todos.findIndex((row) => row["toolUseResult"] !== undefined) + 1))
  expect(view.last().plan).toEqual([
    { content: READ, status: "in_progress" },
    { content: WRITE, status: "pending" },
  ])
  view.feed(created("3", "Back to tasks", "21:24:20.000"))
  expect(view.last().plan).toEqual([
    { content: READ, status: "pending" },
    { content: WRITE, status: "pending" },
    { content: "Back to tasks", status: "pending" },
  ])
})

const COUNT = {
  agent: "general-purpose",
  endedAt: at("21:24:14.139"),
  id: "toolu_msg_003_0",
  startedAt: at("21:24:13.864"),
  state: "completed",
  title: "Count the notes",
  toolCount: 2,
  toolCallId: "toolu_msg_003_0",
} as const
const MISSING = {
  agent: "no-such-agent",
  endedAt: at("21:24:14.267"),
  id: "toolu_msg_010_0",
  startedAt: at("21:24:14.263"),
  state: "failed",
  title: "Use a missing agent",
  toolCallId: "toolu_msg_010_0",
} as const

const QUEUED = tasks.findIndex(
  (row) =>
    row["type"] === "queue-operation" &&
    row["operation"] === "enqueue" &&
    String(row["content"]).includes("<tool-use-id>toolu_msg_007_1</tool-use-id>"),
)
const NOTIFIED = tasks.findIndex(
  (row) =>
    typeof fields(row["message"])?.["content"] === "string" && row["promptSource"] === "system",
)
const CHECK = {
  agent: "general-purpose",
  id: "toolu_msg_007_1",
  startedAt: at("21:24:14.169"),
  title: "Check the summary",
  toolCallId: "toolu_msg_007_1",
} as const
const LONG = {
  agent: "general-purpose",
  id: "toolu_msg_011_1",
  startedAt: at("21:24:14.289"),
  state: "incomplete",
  title: "Long check",
  toolCallId: "toolu_msg_011_1",
} as const

test("each Agent call is a subagent that its result, a notification or TaskStop ends", () => {
  const view = watching(BEFORE_ROWS)
  view.feed(resultOf(tasks, "toolu_msg_007_1"))
  expect(view.last().subagents).toContainEqual({ ...CHECK, state: "running" })
  view.feed(tasks.slice(resultOf(tasks, "toolu_msg_007_1").length, QUEUED))
  expect(view.last().subagents).toEqual([
    COUNT,
    { ...CHECK, state: "running" },
    MISSING,
    { ...LONG, endedAt: at("21:24:14.383") },
  ])
})

test("a subagent that ended in an earlier turn leaves when a turn starts, and one whose end starts the turn stays", () => {
  const view = watching(BEFORE_ROWS)
  view.feed(tasks)
  expect(view.last().subagents).toEqual([
    { ...CHECK, endedAt: at("21:24:18.361"), state: "completed", toolCount: 2 },
  ])
  view.work.row(prompt("next", "21:25:00.000"))
  expect(view.last().subagents).toEqual([])
})

test("a notification ends its subagent when Claude Code queues it, and the subagent stays through the turn its delivery starts", () => {
  const ended = {
    ...CHECK,
    endedAt: at("21:24:18.361"),
    state: "completed",
    toolCount: 2,
  } as const
  const view = watching(BEFORE_ROWS)
  view.feed(tasks.slice(0, QUEUED))
  expect(view.last().subagents).toContainEqual({ ...CHECK, state: "running" })
  view.feed(tasks.slice(QUEUED, QUEUED + 1))
  expect(view.last().subagents).toContainEqual(ended)
  view.feed(tasks.slice(QUEUED + 1))
  expect(view.last().subagents).toEqual([ended])
  view.work.row(prompt("next", "21:25:00.000"))
  expect(view.last().subagents).toEqual([])
})

test("a subagent still running when a turn starts stays", () => {
  const view = watching(BEFORE_ROWS)
  view.feed(resultOf(tasks, "toolu_msg_007_1"))
  view.work.row(prompt("next", "21:24:15.000"))
  expect(view.last().subagents).toEqual([{ ...CHECK, state: "running" }])
})

test("a killed notification ends a background agent that no TaskStop answer named", () => {
  const view = watching(BEFORE_ROWS)
  const stop = tasks.findIndex((row) => says(row, '"TaskStop"'))
  const answered = resultOf(tasks, "toolu_msg_014_0").length
  view.feed([...tasks.slice(0, stop), ...tasks.slice(answered, NOTIFIED)])
  expect(view.last().subagents.find(({ id }) => id === LONG.id)).toEqual({
    ...LONG,
    endedAt: at("21:24:14.401"),
  })
})

test("a stopping host ends each subagent still running as incomplete, once", () => {
  const view = watching(BEFORE_ROWS)
  view.feed(resultOf(tasks, "toolu_msg_007_1"))
  const before = view.shown.length
  view.work.stop(at("21:24:16.000"))
  view.work.stop(at("21:24:17.000"))
  expect(view.shown.length).toBe(before + 1)
  expect(view.last().subagents).toEqual([
    COUNT,
    { ...CHECK, endedAt: at("21:24:16.000"), state: "incomplete" },
  ])
})

test("a host that starts after a subagent started shows it incomplete until its end is recorded", () => {
  const view = watching(AFTER_ROWS)
  view.feed(tasks.slice(0, QUEUED))
  expect(view.last().subagents.find(({ id }) => id === "toolu_msg_007_1")).toEqual({
    agent: "general-purpose",
    endedAt: AFTER_ROWS,
    id: "toolu_msg_007_1",
    startedAt: at("21:24:14.169"),
    state: "incomplete",
    title: "Check the summary",
    toolCallId: "toolu_msg_007_1",
  })
  expect(view.last().subagents[0]).toEqual(COUNT)
  view.feed(tasks.slice(QUEUED))
  expect(view.last().subagents.find(({ id }) => id === "toolu_msg_007_1")).toMatchObject({
    endedAt: at("21:24:18.361"),
    state: "completed",
    toolCount: 2,
  })
  expect(view.last().plan).toEqual([
    { content: READ, status: "completed" },
    { content: WRITE, status: "completed" },
  ])
})

test("a foreground subagent with no result when the host starts is incomplete", () => {
  const view = watching(AFTER_ROWS)
  view.feed(through(tasks, "toolu_msg_003_0"))
  expect(view.last().subagents).toEqual([
    {
      agent: "general-purpose",
      endedAt: AFTER_ROWS,
      id: "toolu_msg_003_0",
      startedAt: at("21:24:13.864"),
      state: "incomplete",
      title: "Count the notes",
      toolCallId: "toolu_msg_003_0",
    },
  ])
})

test("rows of a subagent's own transcript and malformed rows change nothing and throw nothing", () => {
  const clean = watching(BEFORE_ROWS)
  clean.feed(tasks)
  const noisy = watching(BEFORE_ROWS)
  const sidechain = created("9", "A subagent's own task", "21:24:13.900").map((row) => ({
    ...row,
    isSidechain: true,
  }))
  const ofAgent = created("8", "Another subagent's task", "21:24:13.950").map((row) => ({
    ...row,
    agentId: "ab067ec1d06591c86",
  }))
  const junk: unknown[] = [
    null,
    7,
    "row",
    {},
    { type: "user" },
    { type: "assistant" },
    { message: { content: "text" }, type: "assistant" },
    { attachment: null, type: "attachment" },
    { message: 5, type: "user" },
    {
      message: {
        content: [
          null,
          7,
          { type: "tool_result" },
          { tool_use_id: "toolu_unknown", type: "tool_result" },
        ],
      },
      type: "user",
    },
    {
      message: {
        content: [
          null,
          { type: "tool_use" },
          { id: 5, name: "Agent", type: "tool_use" },
          { id: "toolu_bad_update", input: "x", name: "TaskUpdate", type: "tool_use" },
          { id: "toolu_bad_agent", input: { description: 4 }, name: "Agent", type: "tool_use" },
        ],
        id: "msg_bad",
        role: "assistant",
      },
      timestamp: "not a time",
      type: "assistant",
    },
    {
      message: { content: [{ tool_use_id: "toolu_bad_update", type: "tool_result" }] },
      toolUseResult: { success: true, taskId: {} },
      type: "user",
    },
    {
      attachment: { commandMode: "task-notification", prompt: 9, type: "queued_command" },
      type: "attachment",
    },
    {
      attachment: {
        commandMode: "task-notification",
        prompt: "<task-notification>\n<status>completed</status>\n</task-notification>",
        type: "queued_command",
      },
      type: "attachment",
    },
    {
      message: {
        id: "msg_list",
        role: "assistant",
        content: [{ id: "toolu_list", input: {}, name: "TaskList", type: "tool_use" }],
      },
      type: "assistant",
    },
    {
      message: { content: [{ tool_use_id: "toolu_list", type: "tool_result" }] },
      toolUseResult: { tasks: [{ id: "1", status: "done", subject: READ }] },
      type: "user",
    },
    {
      message: {
        id: "msg_todo",
        role: "assistant",
        content: [{ id: "toolu_todo", input: { todos: 3 }, name: "TodoWrite", type: "tool_use" }],
      },
      type: "assistant",
    },
    {
      message: { content: [{ tool_use_id: "toolu_todo", type: "tool_result" }] },
      toolUseResult: { newTodos: [{ content: 5, status: "done" }, null] },
      type: "user",
    },
    {
      message: {
        id: "msg_stop",
        role: "assistant",
        content: [{ id: "toolu_stop", input: {}, name: "TaskStop", type: "tool_use" }],
      },
      type: "assistant",
    },
    {
      message: { content: [{ tool_use_id: "toolu_stop", type: "tool_result" }] },
      toolUseResult: { task_id: ["a81c1f27a25eeb197"] },
      type: "user",
    },
  ]
  const half = Math.floor(tasks.length / 2)
  let afterJunk: Shown | undefined
  expect(() => {
    noisy.feed(tasks.slice(0, half))
    for (const row of junk) noisy.work.row(row as Row)
    afterJunk = noisy.last()
    noisy.feed([...sidechain, ...ofAgent])
    noisy.feed(tasks.slice(half))
  }).not.toThrow()
  expect(afterJunk?.subagents.find(({ id }) => id === "toolu_bad_agent")).toEqual({
    id: "toolu_bad_agent",
    state: "incomplete",
    title: "toolu_bad_agent",
    toolCallId: "toolu_bad_agent",
  })
  expect(plans(noisy.shown)).toEqual(plans(clean.shown))
  expect(noisy.last()).toEqual(clean.last())
})

test("publish sends the current lists, and reset empties both", () => {
  const view = watching(BEFORE_ROWS)
  view.work.publish()
  expect(view.last()).toEqual({ plan: [], subagents: [] })
  view.feed(tasks)
  view.work.reset()
  expect(view.last()).toEqual({ plan: [], subagents: [] })
  view.feed(todos.slice(0, todos.findIndex((row) => row["toolUseResult"] !== undefined) + 1))
  expect(view.last().plan).toHaveLength(2)
  expect(view.last().subagents).toEqual([])
})

test("after a reset from a later time, the same rows read as they do for a host that started then", () => {
  const view = watching(BEFORE_ROWS)
  view.feed(tasks)
  view.work.reset(AFTER_ROWS)
  const fresh = watching(AFTER_ROWS)
  view.feed(tasks.slice(0, QUEUED))
  fresh.feed(tasks.slice(0, QUEUED))
  expect(view.last()).toEqual(fresh.last())
  expect(fresh.last().subagents.find(({ id }) => id === CHECK.id)?.state).toBe("incomplete")
  view.feed(tasks.slice(QUEUED))
  fresh.feed(tasks.slice(QUEUED))
  expect(view.last()).toEqual(fresh.last())
  expect(fresh.last().subagents).toEqual([
    { ...CHECK, endedAt: at("21:24:18.361"), state: "completed", toolCount: 2 },
  ])
})

test("an interrupted foreground subagent is incomplete, and the interruption starts no turn", () => {
  const view = watching(BEFORE_ROWS)
  view.feed(interrupted)
  const hung = {
    agent: "general-purpose",
    endedAt: at("22:06:52.315"),
    id: "toolu_msg_001_0",
    startedAt: at("22:06:51.208"),
    state: "incomplete",
    title: "Hang forever",
    toolCallId: "toolu_msg_001_0",
  } as const
  expect(view.last().subagents).toEqual([hung])
  view.feed([prompt("Go on.", "22:07:00.000")])
  expect(view.last().subagents).toEqual([])
})

test("a subagent that SendMessage resumes runs again, and the notification of its second run ends it", () => {
  const view = watching(BEFORE_ROWS)
  const first = resumed.findIndex((row) => says(row, "<task-notification>"))
  const sent = resultOf(resumed, "toolu_msg_005_1")
  const row = {
    agent: "general-purpose",
    id: "toolu_msg_001_0",
    startedAt: at("22:08:00.978"),
    title: "Check twice",
    toolCallId: "toolu_msg_001_0",
  }
  view.feed(resumed.slice(0, first + 1))
  expect(view.last().subagents).toEqual([
    { ...row, endedAt: at("22:08:03.450"), state: "completed", toolCount: 1 },
  ])
  view.feed(sent.slice(first + 1))
  expect(view.last().subagents).toEqual([{ ...row, state: "running", toolCount: 1 }])
  view.feed(resumed.slice(sent.length))
  expect(view.last().subagents).toEqual([
    { ...row, endedAt: at("22:08:06.697"), state: "completed", toolCount: 2 },
  ])
})

test("a notice Claude Code delivers after SendMessage resumed its subagent does not end the new run", () => {
  const view = watching(BEFORE_ROWS)
  const at29 = (time: string): number => Date.parse(`2026-12-29T${time}Z`)
  const kid = {
    agent: "general-purpose",
    id: "toolu_msg_thinking_1_0",
    title: "Kid",
    toolCallId: "toolu_msg_thinking_1_0",
  }
  const absorbed = resumeRace.findIndex(
    (row) => fields(row["attachment"])?.["commandMode"] === "task-notification",
  )
  view.feed(resultOf(resumeRace, "toolu_msg_thinking_3_0"))
  expect(view.last().subagents).toEqual([
    { ...kid, startedAt: at29("03:57:08.538"), state: "running", toolCount: 0 },
  ])
  view.feed(resumeRace.slice(resultOf(resumeRace, "toolu_msg_thinking_3_0").length, absorbed + 1))
  expect(view.last().subagents).toEqual([
    { ...kid, startedAt: at29("03:57:08.538"), state: "running", toolCount: 0 },
  ])
  view.feed(resumeRace.slice(absorbed + 1))
  expect(view.last().subagents).toEqual([])
  const shown = view.shown.map(({ subagents }) => subagents.map(({ state }) => state).join())
  expect(shown.filter((states, index) => states !== shown[index - 1])).toEqual([
    "running",
    "completed",
    "running",
    "completed",
    "",
  ])
})

test.each(["a user row", "the queue-remove record"])(
  "a resumed subagent's old notice with a tools-used line after it, delivered in %s, does not end the new run",
  (copy) => {
    const toolsUsed = " <tools-used-before-summary>Read</tools-used-before-summary>"
    const removed = resumeRace.findIndex((row) => row["operation"] === "remove")
    const absorbed = resumeRace.findIndex(
      (row) => fields(row["attachment"])?.["commandMode"] === "task-notification",
    )
    const removal = resumeRace[removed]
    const turn = resumeRace.find(
      (row) => row["type"] === "user" && says(row, "<task-notification>"),
    )
    const notice = removal?.["content"]
    if (turn === undefined || typeof notice !== "string") throw new Error("no delivered notice")
    const late = `${notice}${toolsUsed}`
    const fed =
      copy === "a user row"
        ? [
            ...resumeRace.slice(0, absorbed + 1),
            {
              ...turn,
              message: { content: late, role: "user" },
              timestamp: removal?.["timestamp"],
              uuid: "late-notice",
            },
            ...resumeRace.slice(absorbed + 1),
          ]
        : resumeRace.map((row, index) => (index === removed ? { ...row, content: late } : row))
    const delivered = copy === "a user row" ? absorbed + 2 : absorbed + 1
    const view = watching(BEFORE_ROWS)
    view.feed(fed.slice(0, delivered))
    expect(view.last().subagents.map(({ state }) => state)).toEqual(["running"])
    view.feed(fed.slice(delivered))
    const shown = view.shown.map(({ subagents }) => subagents.map(({ state }) => state).join())
    expect(shown.filter((states, index) => states !== shown[index - 1])).toEqual([
      "running",
      "completed",
      "running",
      "completed",
      "",
    ])
  },
)

test("a notice that names its subagent only by task id, delivered after SendMessage resumed it, does not end the new run", () => {
  const view = watching(BEFORE_ROWS)
  const unnamed = resumeRace.map(
    (row) =>
      JSON.parse(
        JSON.stringify(row).replaceAll(/<tool-use-id>[^<]*<\/tool-use-id>\\n/g, ""),
      ) as Row,
  )
  expect(JSON.stringify(unnamed)).not.toContain("<tool-use-id>")
  const absorbed = unnamed.findIndex(
    (row) => fields(row["attachment"])?.["commandMode"] === "task-notification",
  )
  view.feed(unnamed.slice(0, absorbed + 1))
  expect(view.last().subagents.map(({ state }) => state)).toEqual(["running"])
  view.feed(unnamed.slice(absorbed + 1))
  const shown = view.shown.map(({ subagents }) => subagents.map(({ state }) => state).join())
  expect(shown.filter((states, index) => states !== shown[index - 1])).toEqual([
    "running",
    "completed",
    "running",
    "completed",
    "",
  ])
})

test("a subagent that SendMessage resumed stays while it runs after its late notice, also when a turn starts", () => {
  const view = watching(BEFORE_ROWS)
  const absorbed = resumeRace.findIndex(
    (row) => fields(row["attachment"])?.["commandMode"] === "task-notification",
  )
  view.feed(resumeRace.slice(0, absorbed + 1))
  view.work.row(prompt("next", "21:25:00.000"))
  view.work.row(prompt("again", "21:26:00.000"))
  expect(view.last().subagents.map(({ id, state }) => [id, state])).toEqual([
    ["toolu_msg_thinking_1_0", "running"],
  ])
})

test("two subagents whose notices Claude Code queues together both show completed, and each stays through the turn its delivery starts", () => {
  const view = watching(BEFORE_ROWS)
  const at29 = (time: string): number => Date.parse(`2026-12-29T${time}Z`)
  const ann = {
    agent: "general-purpose",
    endedAt: at29("03:57:26.112"),
    id: "toolu_msg_twoidle_1_0",
    startedAt: at29("03:57:23.972"),
    state: "completed",
    title: "Ann",
    toolCallId: "toolu_msg_twoidle_1_0",
    toolCount: 0,
  } as const
  const bob = {
    ...ann,
    endedAt: at29("03:57:26.124"),
    id: "toolu_msg_twoidle_1_1",
    startedAt: at29("03:57:24.032"),
    title: "Bob",
    toolCallId: "toolu_msg_twoidle_1_1",
  } as const
  const delivered = twoIdle.flatMap((row, index) =>
    says(row, "<task-notification>") ? [index] : [],
  )
  expect(delivered).toHaveLength(2)
  view.feed(twoIdle.slice(0, delivered[0]))
  expect(view.last().subagents).toEqual([ann, bob])
  view.feed(twoIdle.slice(delivered[0], (delivered[1] ?? 0) - 1))
  expect(view.last().subagents).toEqual([ann, bob])
  view.feed(twoIdle.slice((delivered[1] ?? 0) - 1, (delivered[1] ?? 0) + 1))
  expect(view.last().subagents).toEqual([bob])
  view.feed(twoIdle.slice((delivered[1] ?? 0) + 1))
  expect(view.last().subagents).toEqual([])
})

test("an end held for a notice the old process never delivered leaves at the next turn after the history read", () => {
  const restarted = Date.parse("2026-12-29T05:06:06.000Z")
  const resumedAt = restartQueued.findIndex(
    (row) => row["timestamp"] === "2026-12-29T05:06:06.120Z",
  )
  const view = watching(restarted)
  view.feed(restartQueued.slice(0, resumedAt))
  view.work.historyRead()
  view.work.publish()
  expect(view.last().subagents.map(({ id, state }) => [id, state])).toEqual([
    ["toolu_msg_killed_1_0", "completed"],
  ])
  view.feed(restartQueued.slice(resumedAt))
  expect(view.last().subagents).toEqual([])
})

test("subagents a person stops all at once show incomplete, and stay through the turn the stop notice starts", () => {
  const view = watching(BEFORE_ROWS)
  const killed = stopAll.findIndex((row) => row["subtype"] === "agents_killed")
  const told = stopAll.findIndex(
    (row) => row["type"] === "user" && says(row, "stopped by the user"),
  )
  const next = stopAll.findIndex((row) => says(row, "PARENT-NEXT"))
  const states = () => view.last().subagents.map(({ title, state }) => [title, state])
  view.feed(stopAll.slice(0, killed))
  expect(states()).toEqual([
    ["Count the notes", "running"],
    ["Check the summary", "running"],
  ])
  view.feed(stopAll.slice(killed, told + 1))
  expect(view.last().subagents.map(({ endedAt, state }) => [endedAt, state])).toEqual([
    [Date.parse("2026-12-29T05:02:42.885Z"), "incomplete"],
    [Date.parse("2026-12-29T05:02:42.885Z"), "incomplete"],
  ])
  view.feed(stopAll.slice(told + 1, next))
  expect(states()).toEqual([
    ["Count the notes", "incomplete"],
    ["Check the summary", "incomplete"],
  ])
  view.feed(stopAll.slice(next))
  expect(view.last().subagents).toEqual([])
})

test("a notice that names a Claude Code subagent only by its task id ends it", () => {
  const view = watching(BEFORE_ROWS)
  const seen: string[] = []
  for (const row of nestedAgent) {
    view.work.row(row)
    const state = view.shown.at(-1)?.subagents[0]?.state ?? ""
    if (state !== seen.at(-1)) seen.push(state)
  }
  expect(seen).toEqual(["", "running", "completed", ""])
  const next = nestedAgent.findIndex((row) => says(row, "PARENT-NEXT"))
  const left = watching(BEFORE_ROWS)
  left.feed(nestedAgent.slice(0, next))
  expect(left.last().subagents.map(({ endedAt, state }) => [endedAt, state])).toEqual([
    [Date.parse("2026-12-29T05:43:32.491Z"), "completed"],
  ])
})

const GRANDCHILD_CALL = "toolu_017jFhwmbDzb4zew1yXNvFMJ"

test.each([
  ["answers", false, "completed"],
  ["fails", true, "failed"],
] as const)(
  "a subagent's own subagent in the foreground shows running, and ends when its call %s",
  (_label, failed, state) => {
    const view = watching(Date.parse("2026-12-19T18:00:00.000Z"))
    const launched = nestedParent.findIndex((row) => row["toolUseResult"] !== undefined)
    view.feed(nestedParent.slice(0, launched + 1))
    const [prompt, thinking, call, launch] = nestedChild
    const foreground = JSON.parse(
      JSON.stringify(call).replace('"run_in_background":true', '"run_in_background":false'),
    ) as Row
    for (const row of [prompt, thinking, foreground])
      view.work.child("a1086db7cc924ddaf", row ?? {})
    const states = () => view.last().subagents.map(({ title, state }) => `${title} ${state}`)
    expect(states()).toEqual(["child-g running", "grandchild-g running"])
    const answer = { content: "DONE-G", tool_use_id: GRANDCHILD_CALL, type: "tool_result" }
    view.work.child("a1086db7cc924ddaf", {
      ...launch,
      message: { content: [{ ...answer, ...(failed && { is_error: true }) }], role: "user" },
    })
    expect(states()).toEqual(["child-g running", `grandchild-g ${state}`])
  },
)

test("a subagent's own subagent in the background ends at the notice in the subagent's record", () => {
  const view = watching(Date.parse("2026-12-19T18:00:00.000Z"))
  const launched = nestedParent.findIndex((row) => row["toolUseResult"] !== undefined)
  view.feed(nestedParent.slice(0, launched + 1))
  for (const row of nestedChild) view.work.child("a1086db7cc924ddaf", row)
  const states = () => view.last().subagents.map(({ title, state }) => `${title} ${state}`)
  expect(states()).toEqual(["child-g running", "grandchild-g running"])
  const notice = nestedParent.findLast((row) => says(row, GRANDCHILD_CALL))
  const told = {
    ...nestedChild[0],
    isMeta: true,
    message: notice?.["message"],
    timestamp: notice?.["timestamp"],
  }
  view.work.child("a1086db7cc924ddaf", told)
  expect(states(), "after a prompt that quotes the notice").toEqual([
    "child-g running",
    "grandchild-g running",
  ])
  view.work.child("a1086db7cc924ddaf", { ...told, origin: notice?.["origin"] })
  expect(states()).toEqual(["child-g running", "grandchild-g completed"])
})

const GRANDCHILD = "a9fc88c7afdbdae4f"
const NESTED_CHILD = "a1086db7cc924ddaf"
const SENT_CALL = "toolu_nested_send"
const GREAT_CALL = "toolu_nested_great"
const [, , childLaunch = {}, childAck = {}] = nestedChild
const launchedChild = nestedParent.findIndex((row) => row["toolUseResult"] !== undefined)
const noticeOf = (agent: string): string =>
  String(
    nestedParent.find((row) => String(row["content"]).includes(`<task-id>${agent}`))?.["content"],
  )
const delivered = { promptSource: "system", turnOrigin: "task_notification" }
const DROPPED: Record<string, string[]> = {
  none: ["<task-id>", "<tool-use-id>"],
  task: ["<tool-use-id>"],
  tool: ["<task-id>"],
}

type Stream = "root" | "child" | "grand"

interface Step {
  readonly stream: Stream
  readonly row: Row
  readonly history?: true
}

function launchOf(id: string, description: string, background: boolean): Row {
  const input = { description, prompt: "Go.", run_in_background: background }
  const use = { id, input: { ...input, subagent_type: "general-purpose" }, name: "Agent" }
  return {
    ...childLaunch,
    message: { ...fields(childLaunch["message"]), content: [{ ...use, type: "tool_use" }] },
  }
}

function answerOf(id: string, content: string, more: Row = {}): Row {
  const result = { content, tool_use_id: id, type: "tool_result", ...more }
  return { ...childAck, message: { content: [result], role: "user" } }
}

function stepOf(token: string): Step {
  const [name = "", status = "", ids = ""] = token.replace("=", "").split(":")
  const notice = noticeOf(GRANDCHILD)
    .replace("<status>completed</status>", `<status>${status || "completed"}</status>`)
    .replace(GRANDCHILD_CALL, ids === "send" ? SENT_CALL : GRANDCHILD_CALL)
    .split("\n")
    .filter((line) => !(DROPPED[ids] ?? []).some((open) => line.startsWith(open)))
    .join("\n")
  const user = (content: unknown, more: Row = {}): Row => ({
    message: { content, role: "user" },
    type: "user",
    ...more,
  })
  const grand = (row: Row): Step => ({ row: { ...row, agentId: GRANDCHILD }, stream: "grand" })
  const child = (row: Row): Step => ({ row, stream: "child" })
  const root = (row: Row): Step => ({ row, stream: "root" })
  const send = {
    input: { message: "Again.", to: GRANDCHILD },
    name: "SendMessage",
    type: "tool_use",
  }
  const sent = JSON.stringify({ message: "Resuming.", resumedAgentId: GRANDCHILD, success: true })
  const back = {
    input: { message: "Again.", to: NESTED_CHILD },
    name: "SendMessage",
    type: "tool_use",
  }
  switch (name) {
    case "launch":
      return child(launchOf(GRANDCHILD_CALL, "grandchild-g", status !== "fg"))
    case "ack":
      return child(childAck)
    case "result": {
      const denied = status === "denied" ? { toolDenialKind: "user" } : {}
      return child({
        ...answerOf(GRANDCHILD_CALL, "DONE-G", { is_error: status === "failed" }),
        ...denied,
      })
    }
    case "enqueue":
    case "remove":
      return root({ content: notice, operation: name, type: "queue-operation" })
    case "copy":
      return child(
        user(notice, {
          agentId: NESTED_CHILD,
          isMeta: true,
          isSidechain: true,
          origin: { kind: "task-notification" },
        }),
      )
    case "own":
      return grand(user("Go on.", { isSidechain: true }))
    case "kill":
      return root({ subtype: "agents_killed", type: "system" })
    case "send":
      return child({
        ...childLaunch,
        message: { ...fields(childLaunch["message"]), content: [{ ...send, id: SENT_CALL }] },
      })
    case "sent":
      return child(answerOf(SENT_CALL, sent))
    case "turn":
      return root(user("Go on."))
    case "leave":
      return root(user(noticeOf(NESTED_CHILD), delivered))
    case "call":
      return root({
        message: {
          content: [{ ...back, id: "toolu_back" }],
          id: "msg_back",
          model: "claude",
          role: "assistant",
        },
        type: "assistant",
      })
    case "back":
      return root({
        ...user([{ content: "Resumed.", tool_use_id: "toolu_back", type: "tool_result" }]),
        toolUseResult: { resumedAgentId: NESTED_CHILD, success: true },
      })
    case "g-launch":
      return grand(launchOf(GREAT_CALL, "great-g", true))
    default:
      return grand(
        answerOf(GREAT_CALL, "Async agent launched successfully.\nagentId: agreat (internal ID)"),
      )
  }
}

function* interleavings(streams: readonly (readonly Step[])[]): Generator<Step[]> {
  const live = streams.filter((stream) => stream.length > 0)
  if (live.length === 0) yield []
  for (const [index, [first, ...rest]] of live.entries())
    for (const tail of interleavings(live.toSpliced(index, 1, rest)))
      if (first !== undefined) yield [first, ...tail]
}

test.each([
  [
    "its own record wakes it after its notice, and a copy of that notice comes later",
    "launch ack enqueue own copy",
    ["grandchild-g running"],
  ],
  ["a kill comes before a resume", "launch ack kill send sent", ["grandchild-g running"]],
  [
    "a kill comes after a resume",
    "launch ack enqueue send sent kill",
    ["grandchild-g incomplete 5"],
  ],
  ["its own record goes on after a kill", "launch ack kill own", ["grandchild-g incomplete 2"]],
  [
    "its own record has the time of its notice",
    "launch ack own enqueue=",
    ["grandchild-g completed 2"],
  ],
  [
    "its notice names it before its own record wakes it, with no launch answer",
    "launch enqueue own",
    ["grandchild-g running"],
  ],
  [
    "a kill has the time of a resume",
    "launch ack enqueue send sent kill=",
    ["grandchild-g incomplete 4"],
  ],
  ["a kill has the time of its launch", "launch kill=", ["grandchild-g incomplete 0"]],
  ["its notice names only its task id", "launch ack enqueue::task", ["grandchild-g completed 2"]],
  [
    "its notice names only its tool use id",
    "launch ack enqueue::tool",
    ["grandchild-g completed 2"],
  ],
  ["its notice names no id", "launch ack enqueue::none", ["grandchild-g running"]],
  [
    "two notices with different ends have the same time",
    "launch ack enqueue:failed copy=",
    ["grandchild-g failed 2"],
  ],
  [
    "its subagent resumes it, and it ends again",
    "launch ack remove send sent remove::send",
    ["grandchild-g completed 5"],
  ],
  [
    "its foreground call answers before a kill",
    "launch:fg result kill",
    ["grandchild-g completed 1"],
  ],
  ["its foreground call is refused", "launch:fg result:denied", ["grandchild-g incomplete 1"]],
  ["its parent leaves the list", "launch ack leave turn", []],
  [
    "its parent comes back, and its own record goes on",
    "launch ack leave turn call back own",
    ["grandchild-g running"],
  ],
  [
    "its parent comes back, and its own record stopped before",
    "launch ack leave turn call back",
    [],
  ],
  [
    "it launches a subagent",
    "launch ack g-launch g-ack",
    ["grandchild-g running", "great-g running"],
  ],
  ["it and its subagent leave with its parent", "launch ack g-launch g-ack leave turn", []],
] as const)(
  "a subagent's own subagent shows the same list in whatever order the records are read, where %s",
  (_label, script, expected) => {
    const base = Date.parse("2026-12-19T18:40:00.000Z")
    const times: number[] = []
    const steps = script.split(" ").map((token, index): Step => {
      times.push(token.endsWith("=") ? (times.at(-1) ?? base) : base + index * 100)
      const { row, stream } = stepOf(token)
      return { row: { ...row, timestamp: new Date(times[index] ?? base).toISOString() }, stream }
    })
    const nested = ({ subagents }: Shown) =>
      subagents.flatMap(({ endedAt, id, state, title }) =>
        id === GRANDCHILD_CALL || id === GREAT_CALL
          ? [`${title} ${state}${endedAt === undefined ? "" : ` ${(endedAt - base) / 100}`}`]
          : [],
      )
    for (const startedAt of [
      Date.parse("2026-12-19T18:00:00.000Z"),
      Date.parse("2026-12-19T20:00:00.000Z"),
    ]) {
      const read = (fed: readonly Step[]) => {
        const view = watching(startedAt)
        view.feed(nestedParent.slice(0, launchedChild + 1))
        for (const { history, row, stream } of fed) {
          if (history) view.work.historyRead()
          else if (stream === "root") view.feed([row])
          else view.work.child(stream === "child" ? NESTED_CHILD : GRANDCHILD, row)
        }
        view.work.publish()
        return view.last()
      }
      const root = steps.filter(({ stream }) => stream === "root")
      const others = (["child", "grand"] as const).map((name) =>
        steps.filter(({ stream }) => stream === name),
      )
      for (const history of [undefined, ...root.keys(), root.length]) {
        const marked: Step = { history: true, row: {}, stream: "root" }
        const next = steps.indexOf(root[history ?? 0] ?? marked)
        const ordered =
          history === undefined
            ? steps
            : steps.toSpliced(next === -1 ? steps.length : next, 0, marked)
        const rooted = history === undefined ? root : root.toSpliced(history, 0, marked)
        const place = (fed: readonly Step[]) => fed.map((step) => ordered.indexOf(step))
        const inTime = new Map<string, Shown>()
        const reference = (fed: readonly Step[]) => {
          const key = place(fed).sort((a, b) => a - b)
          const shown = inTime.get(key.join()) ?? read(key.map((index) => ordered[index] ?? marked))
          inTime.set(key.join(), shown)
          return shown
        }
        for (const order of interleavings([rooted, ...others])) {
          for (const index of order.keys()) {
            const seen = order.slice(0, index + 1)
            const label = `read ${place(seen)}, started ${startedAt}`
            expect(read(seen).subagents, label).toEqual(reference(seen).subagents)
          }
          const final = nested(read(order))
          const late = expected.map((row) =>
            row.replace(/ running$/, ` incomplete ${(startedAt - base) / 100}`),
          )
          expect(final, `read ${place(order)}`).toEqual(startedAt < base ? [...expected] : late)
        }
      }
    }
  },
)

test("a subagent's own subagent keeps the place of its launch among the session's subagents, in whatever order the records are read", () => {
  const own = "toolu_own_launch"
  const second = "toolu_nested_second"
  const time = (seconds: number) =>
    new Date(Date.parse("2026-12-19T18:40:00.000Z") + seconds * 1000).toISOString()
  const session = (row: Row, seconds: number): Row => ({
    ...JSON.parse(JSON.stringify(row).replaceAll(GRANDCHILD_CALL, own)),
    agentId: undefined,
    isSidechain: false,
    timestamp: time(seconds),
  })
  const message = fields(childLaunch["message"])
  const uses = JSON.stringify(message?.["content"] ?? [])
  const root = [
    session(childLaunch, 2.5),
    session({ ...childAck, toolUseResult: { agentId: "aownlaunch", status: "async_launched" } }, 4),
    { message: { content: "Go on.", role: "user" }, timestamp: time(5), type: "user" },
  ]
  const record = [
    {
      ...childLaunch,
      message: {
        ...message,
        content: [...JSON.parse(uses), ...JSON.parse(uses.replaceAll(GRANDCHILD_CALL, second))],
      },
      timestamp: time(2),
    },
    { ...childAck, timestamp: time(3) },
  ]
  const launched = ["toolu_01Y7rZgsf4rMUG866nrnTQVK", GRANDCHILD_CALL, second, own]
  const streams = [
    root.map((row): Step => ({ row, stream: "root" })),
    record.map((row): Step => ({ row, stream: "child" })),
  ]
  for (const order of interleavings(streams)) {
    const label = `read ${order.map(({ stream }) => stream)}`
    const view = watching(Date.parse("2026-12-19T18:00:00.000Z"))
    view.feed(nestedParent.slice(0, launchedChild + 1))
    for (const { row, stream } of order) {
      const published = view.shown.length
      if (stream === "root") view.feed([row])
      else view.work.child(NESTED_CHILD, row)
      if (row === record[1]) expect(view.shown.length, label).toBe(published)
      const ids = view.last().subagents.map(({ id }) => id)
      expect(ids, label).toEqual(launched.filter((id) => ids.includes(id)))
    }
  }
})

const MADE = Date.parse("2026-12-19T18:40:00.000Z")
const ROWS_MAX = 256

function called(id: string, seconds: number, owner?: string, name = "Agent"): Row {
  const input = { description: id, prompt: "Go.", run_in_background: true }
  const message = { id: `msg_${id}`, model: "claude", role: "assistant" }
  return {
    agentId: owner,
    message: { ...message, content: [{ id, input, name, type: "tool_use" }] },
    timestamp: new Date(MADE + seconds * 1000).toISOString(),
    type: "assistant",
  }
}

function answered(id: string, content: string, seconds: number, owner: string): Row {
  return {
    agentId: owner,
    message: { content: [{ content, tool_use_id: id, type: "tool_result" }], role: "user" },
    timestamp: new Date(MADE + seconds * 1000).toISOString(),
    type: "user",
  }
}

const acked = (id: string, seconds: number, owner: string): Row =>
  answered(id, `Async agent launched successfully.\nagentId: a${id} (internal ID)`, seconds, owner)
const spoke = (owner: string, seconds: number): Row => ({
  ...answered("toolu_read", "Read.", seconds, owner),
  isSidechain: true,
})
const ended = (id: string, seconds: number): Row => ({
  content: `<task-notification>\n<task-id>a${id}</task-id>\n<tool-use-id>${id}</tool-use-id>\n<status>completed</status>\n</task-notification>`,
  operation: "enqueue",
  timestamp: new Date(MADE + seconds * 1000).toISOString(),
  type: "queue-operation",
})

function ownAgents(view: ReturnType<typeof watching>, ids: readonly string[]): void {
  for (const [index, id] of ids.entries()) {
    view.feed([called(id, index / 1000)])
    view.work.linkChild(`a${id}`, id)
  }
}

test("where the list is full the session's own subagents come first, and no nested one shows without its parent", () => {
  const own = (count: number) => Array.from({ length: count }, (_, index) => `own${index}`)
  const shown = (count: number) => {
    const view = watching(MADE - 1)
    ownAgents(view, [...own(count - 1), "parent"])
    view.work.child("aparent", called("mid", 10, "aparent"))
    view.work.child("aparent", acked("mid", 11, "aparent"))
    view.work.child("amid", called("low", 12, "amid"))
    view.work.child("aparent", called("late", 13, "aparent"))
    view.feed([ended("mid", 20), ended("parent", 21)])
    return view.last().subagents.map(({ id }) => id)
  }
  const limit = AGENT_STREAM_WORK_LIMITS.subagents
  const listed = (count: number, ...nested: string[]) => [...own(count - 1), "parent", ...nested]
  expect(shown(limit)).toEqual(listed(limit))
  expect(shown(limit - 1)).toEqual(listed(limit - 1, "late"))
  expect(shown(limit - 2)).toEqual(listed(limit - 2, "mid", "low"))
  expect(shown(limit - 3)).toEqual(listed(limit - 3, "mid", "low", "late"))
})

test("the record of a nested subagent takes no transcript link from a subagent of the session", () => {
  const view = watching(MADE - 1, { transcriptCursor: (agentId) => `cursor-${agentId}` })
  const ids = Array.from({ length: ROWS_MAX }, (_, index) => `own${index}`)
  ownAgents(view, ids)
  for (const id of ids) view.work.child(`a${id}`, spoke(`a${id}`, 2))
  view.work.child("aown0", called("mid", 10, "aown0"))
  view.work.child("aown0", acked("mid", 11, "aown0"))
  expect(view.work.followed()).toContain("amid")
  view.work.child("amid", spoke("amid", 12))
  const links = view.last().subagents.map(({ transcriptCursor }) => transcriptCursor)
  expect(links).toEqual(ids.map((id) => `cursor-a${id}`))
})

test("past every limit of the nested records the list holds the same nested subagents, states and transcript links in each order of reading", () => {
  const launches = (owner: string, offset: number): Row[] =>
    Array.from({ length: 150 }, (_, index) => {
      const id = `${owner}${index}`
      return [called(id, 10 + index * 2 + offset, owner), acked(id, 11 + index * 2 + offset, owner)]
    }).flat()
  const ids = ["afirst", "asecond"].flatMap((owner) =>
    Array.from({ length: 150 }, (_, index) => `${owner}${index}`),
  )
  const others = Array.from({ length: 800 }, (_, index) =>
    ended(`other${index}`, 1000 + index / 1000),
  )
  const last = "asecond149"
  const taskOnly: Row = {
    content: `<task-notification>\n<task-id>a${last}</task-id>\n<status>completed</status>\n<summary>Done</summary>\n</task-notification>`,
    operation: "enqueue",
    timestamp: new Date(MADE + 900_000).toISOString(),
    type: "queue-operation",
  }
  const notices = ids.flatMap((id, index) =>
    index % 10 === 0 || id === last ? [] : [ended(id, 400 + index)],
  )
  const records = (owner: string) =>
    ids.flatMap((id) => (id.startsWith(owner) ? [spoke(`a${id}`, 350)] : []))
  const own = Array.from({ length: 300 }, (_, index) => spoke(`a${last}`, 500 + index / 10))
  const from = (rows: readonly Row[]) =>
    rows.map((row) => ({
      owner: typeof row["agentId"] === "string" ? row["agentId"] : undefined,
      row,
    }))
  const reads = [
    from(launches("afirst", 0)),
    from(launches("asecond", 1)),
    from([...notices, taskOnly, ...others]),
    from(records("afirst")),
    from([...records("asecond"), ...own]),
  ]
  const read = (order: readonly number[]) => {
    const view = watching(MADE - 1, { transcriptCursor: (agentId) => `cursor-${agentId}` })
    ownAgents(view, ["first", "second"])
    for (const { owner, row } of order.flatMap((index) => reads[index] ?? [])) {
      if (owner === undefined) view.feed([row])
      else view.work.child(owner, row)
    }
    return { follow: view.work.followed().toSorted(), rows: view.last().subagents }
  }
  const found = read([0, 1, 2, 3, 4])
  expect(found.rows).toHaveLength(AGENT_STREAM_WORK_LIMITS.subagents)
  expect(found.rows.find(({ id }) => id === last)).toMatchObject({
    endedAt: MADE + 900_000,
    state: "completed",
    transcriptCursor: `cursor-a${last}`,
  })
  const running = found.rows.filter(({ state, id }) => state === "running" && id.startsWith("a"))
  expect(running.map(({ transcriptCursor }) => transcriptCursor)).toEqual(
    running.map(({ id }) => `cursor-a${id}`),
  )
  for (const order of [
    [4, 3, 2, 1, 0],
    [2, 0, 1, 3, 4],
    [3, 4, 0, 1, 2],
    [1, 0, 4, 3, 2],
    [2, 4, 3, 1, 0],
  ])
    expect(read(order), `read ${order}`).toEqual(found)
})

test.each([
  ["SendMessage", "running"],
  ["Bash", "incomplete"],
] as const)(
  "the JSON of a resumed agent in the result of %s leaves a stopped nested subagent %s",
  (name, state) => {
    const view = watching(MADE - 1)
    ownAgents(view, ["parent"])
    for (const row of [called("mid", 10, "aparent"), acked("mid", 11, "aparent")])
      view.work.child("aparent", row)
    view.feed([
      {
        subtype: "agents_killed",
        timestamp: new Date(MADE + 20_000).toISOString(),
        type: "system",
      },
    ])
    const words = JSON.stringify({ resumedAgentId: "amid", success: true })
    view.work.child("aparent", called("send", 30, "aparent", name))
    view.work.child("aparent", answered("send", words, 31, "aparent"))
    expect(view.last().subagents.find(({ id }) => id === "mid")?.state).toBe(state)
  },
)

const inOne = (notices: readonly string[]) => [notices.join("\n")]
const quoted = (notices: readonly string[]) => [`Why did I get this?\n${notices.join("\n")}`]
const apart = (notices: readonly string[]) => [notices.join("\nIs this the same run?\n")]
const opened = (notices: readonly string[]) =>
  notices.map((notice) => `<task-notification>: ${notice}`)
const alone = (notices: readonly string[]) => notices
const asked = (notices: readonly string[]) =>
  notices.flatMap((notice) => {
    const lines = notice.split("\n")
    return lines.map((_, gap) => lines.toSpliced(gap, 0, "Is this run done?").join("\n"))
  })
const repeated = (notices: readonly string[]) =>
  notices.flatMap((notice) => {
    const lines = notice.split("\n")
    return lines
      .slice(1, -1)
      .map((line, at) => lines.toSpliced(at + 2, 0, "Is this run done?", line).join("\n"))
  })
const reported = (notices: readonly string[]) =>
  [
    "\n<task-id>aother</task-id>\n<tool-use-id>other</tool-use-id>",
    "\n<task-id>aother</task-id>",
    "",
  ].flatMap((head) =>
    notices.map((notice) => {
      const fields = notice.split("\n").slice(1, -1).join("\n")
      return `<task-notification>${head}\n<status>completed</status>\n<summary>Agent other finished</summary>\n<result>It wrote:\n${fields}\nDone.</result>\n</task-notification>`
    }),
  )
const pathed = (notices: readonly string[]) =>
  notices.map((notice) => {
    const fields = notice.split("\n").slice(1, -1).join("\n")
    return `<task-notification>\n<task-id>aother</task-id>\n<status>completed</status>\n<summary>Agent other finished</summary>\n<worktree><worktreePath>/src/<task-notification>\n${fields}</worktreePath><worktreeBranch>worktree-agent-1</worktreeBranch></worktree>\n</task-notification>`
  })
const kept = (notices: readonly string[]) =>
  notices.map((notice) =>
    notice.replace(
      "\n</task-notification>",
      "\n<worktree><worktreePath>/src/a<task-notification>b/.claude/worktrees/agent-1</worktreePath><worktreeBranch>worktree-agent-1</worktreeBranch></worktree>\n</task-notification>",
    ),
  )
const fenced = (notices: readonly string[]) =>
  [
    ["```", "```"],
    ["<!--", "-->"],
  ].flatMap(([open, close]) =>
    notices.map((notice) =>
      notice
        .replace("<task-notification>", `<task-notification>\n${open}`)
        .replace("</task-notification>", `${close}\n</task-notification>`),
    ),
  )

test.each([
  ["a person's prompt that quotes them", "running", quoted, [{}]],
  ["a person's queued prompt that quotes them", "running", quoted, [{ operation: "enqueue" }, {}]],
  [
    "a person's queued prompt that quotes them and was removed",
    "running",
    quoted,
    [{ operation: "enqueue" }, { operation: "remove" }],
  ],
  [
    "a person's queued prompt with words between its copies of them",
    "running",
    apart,
    [{ operation: "enqueue" }, { operation: "remove" }, {}],
  ],
  [
    "a person's queued prompts that open with the tag and then quote them",
    "running",
    opened,
    [{ operation: "enqueue" }, { operation: "remove" }, {}],
  ],
  [
    "a person's queued prompts with words in a gap of their copy",
    "running",
    asked,
    [{ operation: "enqueue" }, { operation: "remove" }, {}],
  ],
  [
    "a person's queued prompts that quote the fields inside the tags",
    "running",
    fenced,
    [{ operation: "enqueue" }, { operation: "remove" }, {}],
  ],
  [
    "a person's queued prompts that repeat a field after other words",
    "running",
    repeated,
    [{ operation: "enqueue" }, { operation: "remove" }, {}],
  ],
  [
    "the result of another task, queued and delivered",
    "running",
    reported,
    [{ operation: "enqueue" }, { operation: "remove" }, delivered],
  ],
  [
    "the kept worktree's path of another task, queued and delivered",
    "running",
    pathed,
    [{ operation: "enqueue" }, { operation: "remove" }, delivered],
  ],
  ["Claude Code's queue entries", "completed", alone, [{ operation: "enqueue" }]],
  ["Claude Code's removed queue entries", "completed", alone, [{ operation: "remove" }]],
  [
    "Claude Code's queue entries that name a kept worktree with the tag in its path",
    "completed",
    kept,
    [{ operation: "enqueue" }],
  ],
  ["Claude Code's delivery of them", "completed", inOne, [delivered]],
  [
    "Claude Code's delivery that names its origin",
    "completed",
    inOne,
    [{ ...delivered, origin: { kind: "task-notification" } }],
  ],
] as const)(
  "the notices of a subagent and of its own subagent in %s leave both %s",
  (_label, state, texts, sources) => {
    const view = watching(MADE - 1)
    ownAgents(view, ["parent"])
    view.work.child("aparent", called("mid", 10, "aparent"))
    view.work.child("aparent", acked("mid", 11, "aparent"))
    const told = ["parent", "mid"].map(
      (id) =>
        `<task-notification>\n<task-id>a${id}</task-id>\n<tool-use-id>${id}</tool-use-id>\n<output-file>/tmp/a${id}.output</output-file>\n<status>completed</status>\n<summary>Agent ${id} finished</summary>\n<note>It may run again.</note>\n<result>Done.</result>\n<usage><tool_uses>1</tool_uses></usage>\n</task-notification>`,
    )
    view.feed(
      sources.flatMap((source, index) =>
        texts(told).map((content) => ({
          ...("operation" in source
            ? { content, type: "queue-operation" }
            : { message: { content, role: "user" }, type: "user" }),
          timestamp: new Date(MADE + 20_000 + index).toISOString(),
          ...source,
        })),
      ),
    )
    const rows = view.last().subagents.map(({ id, state }) => `${id} ${state}`)
    expect(rows).toEqual([`parent ${state}`, `mid ${state}`])
  },
)

const stoppedAll = (tasks: readonly string[], seconds: number): Row => ({
  content: [
    "<task-notification>",
    ...tasks.map((task) => `<task-id>${task}</task-id>`),
    "<status>stopped</status>",
    "<summary>Background agents stopped</summary>",
    "</task-notification>",
  ].join("\n"),
  operation: "enqueue",
  timestamp: new Date(MADE + seconds * 1000).toISOString(),
  type: "queue-operation",
})

test.each([
  ["that completed, read before the notice", MADE - 1, ["end", "stop"], "completed 20"],
  ["that completed, read after the notice", MADE - 1, ["stop", "end"], "completed 20"],
  ["with no end", MADE - 1, ["stop"], "incomplete 30"],
  ["with no end, from before the host start", MADE + 25_000, ["stop"], "incomplete 25"],
  ["with no end and no notice, from before the host start", MADE + 25_000, [], "incomplete 25"],
] as const)(
  "a stopped notice of Claude Code that names a subagent of the session and a nested one %s, in any place among its task ids, leaves both %s",
  (_label, startedAt, reads, shown) => {
    for (const tasks of [
      ["amid", "aparent", "aother"],
      ["aother", "aparent", "amid"],
    ]) {
      const view = watching(startedAt)
      ownAgents(view, ["parent"])
      view.work.child("aparent", called("mid", 10, "aparent"))
      view.work.child("aparent", acked("mid", 11, "aparent"))
      for (const read of reads)
        view.feed(
          read === "end" ? [ended("mid", 20), ended("parent", 20)] : [stoppedAll(tasks, 30)],
        )
      const rows = view.last().subagents.map(({ endedAt, id, state }) => {
        const end = endedAt === undefined ? "none" : (endedAt - MADE) / 1000
        return `${id} ${state} ${end}`
      })
      expect(rows, tasks.join()).toEqual([`parent ${shown}`, `mid ${shown}`])
    }
  },
)

test("a queued notice that Claude Code removes counts as delivered, so its row leaves at the next turn", () => {
  const view = watching(BEFORE_ROWS)
  const told = stopAllOneEnded.findIndex(
    (row) => row["type"] === "user" && says(row, "stopped by the user"),
  )
  view.feed(stopAllOneEnded.slice(0, told + 1))
  expect(view.last().subagents.map(({ title, state }) => [title, state])).toEqual([
    ["Check the summary", "incomplete"],
  ])
  view.feed(stopAllOneEnded.slice(told + 1))
  expect(view.last().subagents).toEqual([])
})

test("a failed notification ends its subagent as failed", () => {
  const view = watching(BEFORE_ROWS)
  const first = resumed.findIndex((row) => says(row, "<task-notification>"))
  const notified = resumed[first] as Row
  const content = String(fields(notified["message"])?.["content"])
  view.feed([
    ...resumed.slice(0, first),
    {
      ...notified,
      message: {
        content: content.replace("<status>completed</status>", "<status>failed</status>"),
        role: "user",
      },
    },
  ])
  expect(view.last().subagents).toEqual([
    {
      agent: "general-purpose",
      endedAt: at("22:08:03.457"),
      id: "toolu_msg_001_0",
      startedAt: at("22:08:00.978"),
      state: "failed",
      title: "Check twice",
      toolCallId: "toolu_msg_001_0",
      toolCount: 1,
    },
  ])
})

test("a subagent that SendMessage resumes in a later turn comes back with its title", () => {
  const view = watching(BEFORE_ROWS)
  const first = resumed.findIndex((row) => says(row, "<task-notification>"))
  const sent = resultOf(resumed, "toolu_msg_005_1")
  view.feed([...resumed.slice(0, first + 1), prompt("Check again later.", "22:08:03.470")])
  expect(view.last().subagents).toEqual([])
  view.feed(sent.slice(first + 1))
  const row = {
    agent: "general-purpose",
    id: "toolu_msg_001_0",
    title: "Check twice",
    toolCallId: "toolu_msg_001_0",
  }
  expect(view.last().subagents).toEqual([
    { ...row, startedAt: at("22:08:03.511"), state: "running" },
  ])
  view.feed(resumed.slice(sent.length))
  expect(view.last().subagents).toEqual([
    {
      ...row,
      endedAt: at("22:08:06.697"),
      startedAt: at("22:08:03.511"),
      state: "completed",
      toolCount: 2,
    },
  ])
})

test("a local command such as /context or /model runs no turn, so an ended subagent and a finished list stay; a prompt with no turnOrigin, as 2.1.296 writes, still runs one", () => {
  const index = (word: string): number => {
    const found = localCommand.findIndex((row) => says(row, word))
    if (found === -1) throw new Error(`no row says ${word}`)
    return found
  }
  const view = watching(BEFORE_ROWS)
  view.feed(localCommand.slice(0, index("TURN-1-DONE") + 1))
  const ended = view.last().subagents
  expect(ended).toMatchObject([{ state: "completed" }])
  view.feed(localCommand.slice(index("TURN-1-DONE") + 1, index("<command-message>foo")))
  expect(view.last().subagents).toEqual(ended)
  view.feed(localCommand.slice(index("<command-message>foo")))
  expect(view.last().subagents).toEqual([])

  const list = watching(BEFORE_ROWS)
  list.feed(tasks)
  const finished = list.last().plan
  expect(finished.length).toBeGreaterThan(0)
  list.work.row(localCommand[index("<command-name>/context")] ?? {})
  expect(list.last().plan).toEqual(finished)
  const foo = localCommand[index("<command-message>foo")]
  list.work.row({
    ...foo,
    message: {
      content: "<command-name>/foo</command-name>\n<command-message>foo</command-message>",
      role: "user",
    },
  })
  expect(list.last().plan).toEqual([])

  const older = watching(BEFORE_ROWS)
  older.feed(tasks)
  const { turnOrigin: _turnOrigin, ...untagged } = prompt("next", "21:25:00.000")
  older.work.row(untagged)
  expect(older.last().plan).toEqual([])
  expect(older.last().subagents).toEqual([])
})

const CHILD = "a4f1b70b257f4214a"
const childTasks = rows("work-2.1.311-child-tasks.jsonl")
const childOwn = rows(`work-2.1.311-child-tasks/subagents/agent-${CHILD}.jsonl`)
const COUNT_LINES = "Count the lines"
const LISTED = "toolu_msg_010_0"

type Fed = readonly ["main" | "own", Row]

function inTimeOrder(main: readonly Row[], own: readonly Row[]): Fed[] {
  const fed: Fed[] = [
    ...main.map((row): Fed => ["main", row]),
    ...own.map((row): Fed => ["own", row]),
  ]
  const time = ([, row]: Fed): number => Date.parse(String(row["timestamp"]))
  return fed.sort((a, b) => time(a) - time(b))
}

function feedRows(work: ClaudeWork, fed: readonly Fed[]): void {
  for (const [source, row] of fed) {
    if (source === "main") work.row(row)
    else work.child(CHILD, row)
  }
}

const withoutList = childTasks.filter((row) => !says(row, LISTED))

function reopened(time: string): Row[] {
  const call = childTasks.find((row) => says(row, '"toolu_msg_004_0","name"'))
  const result = childTasks.find((row) => says(row, '"tool_use_id":"toolu_msg_004_0"'))
  return [
    {
      ...call,
      message: {
        content: [
          {
            id: "toolu_reopen",
            input: { status: "in_progress", taskId: "1" },
            name: "TaskUpdate",
            type: "tool_use",
          },
        ],
        id: "msg_reopen",
        role: "assistant",
      },
      timestamp: `2026-12-28T${time}Z`,
    },
    {
      ...result,
      message: {
        content: [
          { content: "Updated task #1 status", tool_use_id: "toolu_reopen", type: "tool_result" },
        ],
        role: "user",
      },
      timestamp: `2026-12-28T${time}Z`,
      toolUseResult: {
        statusChange: { from: "completed", to: "in_progress" },
        success: true,
        taskId: "1",
        updatedFields: ["status"],
      },
    },
  ]
}

const AFTER_CHILD: AgentStreamPlanEntry[] = [
  { content: READ, status: "completed" },
  { content: COUNT_LINES, status: "pending" },
  { content: WRITE, status: "pending" },
]

test("a subagent's TaskUpdate and TaskCreate change the session's one to-do list when the runtime applied them", () => {
  const view = watching(BEFORE_ROWS)
  feedRows(view.work, inTimeOrder(childTasks, childOwn))
  expect(plans(view.shown)).toEqual([
    [{ content: READ, status: "pending" }],
    [
      { content: READ, status: "pending" },
      { content: COUNT_LINES, status: "pending" },
    ],
    [
      { content: READ, status: "in_progress" },
      { content: COUNT_LINES, status: "pending" },
    ],
    [
      { content: READ, status: "completed" },
      { content: COUNT_LINES, status: "pending" },
    ],
    AFTER_CHILD,
  ])
})

test("a subagent's task calls read after the session's own rows, as after a restart, and read again, leave the list as it stood live", () => {
  const later = [...withoutList, ...reopened("23:36:00.000")]
  const live = watching(BEFORE_ROWS)
  feedRows(live.work, inTimeOrder(later, childOwn))
  const restarted = watching(BEFORE_ROWS)
  feedRows(restarted.work, [
    ...later.map((row): Fed => ["main", row]),
    ...childOwn.map((row): Fed => ["own", row]),
    ...childOwn.map((row): Fed => ["own", row]),
  ])
  const reopenedList: AgentStreamPlanEntry[] = [
    { content: READ, status: "in_progress" },
    ...AFTER_CHILD.slice(1),
  ]
  expect(live.last().plan).toEqual(reopenedList)
  expect(restarted.last().plan).toEqual(reopenedList)
})

test("a subagent's task call that failed changes nothing", () => {
  const failed = childOwn.map((row) =>
    says(row, '"tool_use_id":"toolu_msg_007_0"')
      ? {
          ...row,
          message: {
            content: [
              {
                content: "<tool_use_error>Task not found</tool_use_error>",
                is_error: true,
                tool_use_id: "toolu_msg_007_0",
                type: "tool_result",
              },
            ],
            role: "user",
          },
        }
      : row,
  )
  const view = watching(BEFORE_ROWS)
  feedRows(view.work, inTimeOrder(withoutList, failed))
  expect(view.last().plan).toEqual([
    { content: READ, status: "in_progress" },
    { content: COUNT_LINES, status: "pending" },
    { content: WRITE, status: "pending" },
  ])
})

test("a subagent's task call read again after many later changes does not apply twice", () => {
  const view = watching(BEFORE_ROWS)
  feedRows(view.work, inTimeOrder([...withoutList, ...reopened("23:36:00.000")], childOwn))
  for (let index = 0; index < 300; index += 1) {
    view.work.row(prompt(`next ${index}`, `23:37:00.${String(index).padStart(3, "0")}`))
  }
  feedRows(
    view.work,
    childOwn.map((row): Fed => ["own", row]),
  )
  expect(view.last().plan).toEqual([
    { content: READ, status: "in_progress" },
    ...AFTER_CHILD.slice(1),
  ])
})

function taskCall(
  id: string,
  name: "TaskCreate" | "TaskUpdate",
  input: Row,
  content: string,
  time: string,
): Row[] {
  const at = `2026-12-28T${time}Z`
  const own = { agentId: CHILD, isSidechain: true, timestamp: at }
  return [
    {
      ...own,
      message: {
        content: [{ id, input, name, type: "tool_use" }],
        id: `m-${id}`,
        role: "assistant",
      },
      type: "assistant",
      uuid: `${id}-call`,
    },
    {
      ...own,
      message: { content: [{ content, tool_use_id: id, type: "tool_result" }], role: "user" },
      type: "user",
      uuid: `${id}-result`,
    },
  ]
}

const childUpdate = (id: string, taskId: string, status: string, time: string): Row[] =>
  taskCall(id, "TaskUpdate", { status, taskId }, `Updated task #${taskId} status`, time)

test("a task that a subagent created takes the updates that name its number, from the subagent and from the session, before any TaskList", () => {
  const own = [...childOwn, ...childUpdate("own-3", "3", "in_progress", "23:35:51.300")]
  const view = watching(BEFORE_ROWS)
  feedRows(view.work, inTimeOrder(withoutList, own))
  expect(view.last().plan).toEqual([
    ...AFTER_CHILD.slice(0, 2),
    { content: WRITE, status: "in_progress" },
  ])
  const done = reopened("23:36:00.000").map((row) =>
    JSON.parse(
      JSON.stringify(row)
        .replaceAll('"taskId":"1"', '"taskId":"3"')
        .replaceAll('"status":"in_progress"', '"status":"completed"'),
    ),
  )
  view.feed(done)
  expect(view.last().plan).toEqual([
    ...AFTER_CHILD.slice(0, 2),
    { content: WRITE, status: "completed" },
  ])
})

test("a long session read before its subagents' rows, as after a restart, keeps the session's later change", () => {
  const later = [...withoutList, ...reopened("23:36:00.000")]
  const turns = Array.from({ length: 300 }, (_, index) =>
    prompt(`next ${index}`, `23:37:00.${String(index).padStart(3, "0")}`),
  )
  const live = watching(BEFORE_ROWS)
  feedRows(live.work, inTimeOrder([...later, ...turns], childOwn))
  const restarted = watching(BEFORE_ROWS)
  restarted.feed([...later, ...turns])
  for (const row of childOwn) restarted.work.childTasks(row)
  restarted.feed([prompt("one more", "23:38:00.000")])
  for (const row of childOwn) restarted.work.childTasks(row)
  expect(live.last().plan).toEqual([
    { content: READ, status: "in_progress" },
    ...AFTER_CHILD.slice(1),
  ])
  expect(restarted.last().plan).toEqual(live.last().plan)
})

test("a session's change in the same millisecond as its subagent's comes after it, in whichever order the two are read", () => {
  const ended = childOwn.find((row) => says(row, '"tool_use_id":"toolu_msg_007_0"'))
  const later = reopened(String(ended?.["timestamp"]).slice("2026-12-28T".length, -1))
  const childFirst = watching(BEFORE_ROWS)
  childFirst.feed(withoutList)
  for (const row of childOwn) childFirst.work.childTasks(row)
  childFirst.feed(later)
  const sessionFirst = watching(BEFORE_ROWS)
  sessionFirst.feed([...withoutList, ...later])
  for (const row of childOwn) sessionFirst.work.childTasks(row)
  expect(childFirst.last().plan).toEqual([
    { content: READ, status: "in_progress" },
    ...AFTER_CHILD.slice(1),
  ])
  expect(sessionFirst.last().plan).toEqual(childFirst.last().plan)
})

test("two subagents' changes in the same millisecond give one list, in whichever order their records are read", () => {
  const time = "23:36:00.000"
  const one = [
    ...childUpdate("one-1", "1", "completed", time),
    ...childUpdate("one-2", "2", "completed", time),
    ...childUpdate("one-3", "2", "in_progress", time),
  ]
  const other = childUpdate("other-1", "1", "in_progress", time).map((row) => ({
    ...row,
    agentId: `${CHILD}-other`,
  }))
  const statuses = [
    [...one, ...other],
    [...other, ...one],
  ].map((records) => {
    const view = watching(BEFORE_ROWS)
    view.feed(withoutList)
    for (const row of [...childOwn, ...records]) view.work.childTasks(row)
    return view.last().plan.map(({ status }) => status)
  })
  expect(statuses[0]?.slice(0, 2)).toEqual(["in_progress", "in_progress"])
  expect(statuses[1]).toEqual(statuses[0])
})

test("a subagent's older task calls, first read after a TaskList answer, leave the list as the answer gave it", () => {
  const view = watching(BEFORE_ROWS)
  view.feed([...childTasks, ...reopened("23:40:00.000")])
  const before = view.last().plan
  expect(before).toEqual([{ content: READ, status: "in_progress" }, ...AFTER_CHILD.slice(1)])
  for (const row of childOwn) view.work.childTasks(row)
  expect(view.last().plan).toEqual(before)
})

test("a subagent's task call read again after many later changes of subagents does not apply twice", () => {
  const view = watching(BEFORE_ROWS)
  feedRows(view.work, inTimeOrder([...withoutList, ...reopened("23:36:00.000")], childOwn))
  for (let index = 0; index < 300; index += 1) {
    const time = `23:37:00.${String(index).padStart(3, "0")}`
    for (const row of childUpdate(`own-${index}`, "2", "pending", time)) view.work.childTasks(row)
  }
  const before = view.last().plan
  expect(before[0]).toEqual({ content: READ, status: "in_progress" })
  for (const row of childOwn) view.work.childTasks(row)
  expect(view.last().plan).toEqual(before)
})

test.each(["Task not found", "Task #2 not found", "A blocked task cannot start"])(
  "a subagent's TaskUpdate whose result says %p, with no error mark, changes nothing",
  (content) => {
    const view = watching(BEFORE_ROWS)
    feedRows(view.work, inTimeOrder(withoutList, childOwn))
    const before = view.last().plan
    const input = { status: "completed", taskId: "2" }
    for (const row of taskCall("own-failed", "TaskUpdate", input, content, "23:36:00.000")) {
      view.work.childTasks(row)
    }
    expect(view.last().plan).toEqual(before)
  },
)

test("a subagent's TodoWrite leaves the session's list as it was", () => {
  const write = todos.find((row) => says(row, '"TodoWrite"'))
  const written = todos.find((row) => fields(row["toolUseResult"])?.["newTodos"] !== undefined)
  if (write === undefined || written === undefined)
    throw new Error("the fixture holds no TodoWrite")
  const view = watching(BEFORE_ROWS)
  feedRows(view.work, inTimeOrder(withoutList.slice(0, -1), []))
  const before = view.last().plan
  for (const row of [write, written]) {
    view.work.child(CHILD, {
      ...row,
      agentId: CHILD,
      isSidechain: true,
      timestamp: "2026-12-28T23:36:00.000Z",
    })
  }
  expect(view.last().plan).toEqual(before)
})
