import { expect, test } from "bun:test"
import { readFileSync } from "node:fs"
import { join } from "node:path"
import type { AgentStreamPlanEntry, AgentStreamSubagent } from "@legion/contracts"
import { WORK_ROWS_MAX } from "../src/agent-work"
import { ClaudeWork } from "../src/claude-work"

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
const woken = rows("work-2.1.311-child-woken.jsonl")
const WOKEN_AGENT = "af439b32268b713ea"
const wokenChild = rows(`work-2.1.311-child-woken/subagents/agent-${WOKEN_AGENT}.jsonl`)
const childTasks = rows("work-2.1.311-child-tasks.jsonl")
const TASKS_AGENT = "a4f1b70b257f4214a"
const childTasksChild = rows(`work-2.1.311-child-tasks/subagents/agent-${TASKS_AGENT}.jsonl`)

const at = (time: string): number => Date.parse(`2026-12-28T${time}Z`)
const BEFORE_ROWS = at("21:00:00.000")
const AFTER_ROWS = at("22:00:00.000")

interface Shown {
  readonly plan: readonly AgentStreamPlanEntry[]
  readonly subagents: readonly AgentStreamSubagent[]
}

interface View {
  readonly shown: Shown[]
  readonly warnings: string[]
  readonly work: ClaudeWork
  feed(fed: readonly Row[]): void
  last(): Shown
}

function watching(startedAt: number): View {
  const shown: Shown[] = []
  const warnings: string[] = []
  const work = new ClaudeWork({
    publish: (plan, subagents) => void shown.push({ plan, subagents }),
    startedAt,
    warn: (text) => void warnings.push(text),
  })
  return {
    shown,
    warnings,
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

test("a prompt that the main transcript stamps earlier than the row before it still follows that row", () => {
  const view = watching(BEFORE_ROWS)
  view.feed(tasks)
  view.work.row(prompt("next", "21:24:18.400"))
  expect(view.last().plan).toEqual([])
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
} as const
const MISSING = {
  agent: "no-such-agent",
  endedAt: at("21:24:14.267"),
  id: "toolu_msg_010_0",
  startedAt: at("21:24:14.263"),
  state: "failed",
  title: "Use a missing agent",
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
} as const
const LONG = {
  agent: "general-purpose",
  id: "toolu_msg_011_1",
  startedAt: at("21:24:14.289"),
  state: "incomplete",
  title: "Long check",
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
    id: "toolu_msg_007_1",
    startedAt: at("21:24:14.169"),
    state: "incomplete",
    title: "Check the summary",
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
      id: "toolu_msg_003_0",
      startedAt: at("21:24:13.864"),
      state: "incomplete",
      title: "Count the notes",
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
    toolCount: 0,
  } as const
  const bob = {
    ...ann,
    endedAt: at29("03:57:26.124"),
    id: "toolu_msg_twoidle_1_1",
    startedAt: at29("03:57:24.032"),
    title: "Bob",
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

interface Fed {
  readonly child: boolean
  readonly row: Row
  readonly time: number
}

function merged(main: readonly Row[], child: readonly Row[]): Fed[] {
  const time = (row: Row): number => Date.parse(String(row["timestamp"] ?? ""))
  return [
    ...main.map((row) => ({ child: false, row, time: time(row) })),
    ...child.map((row) => ({ child: true, row, time: time(row) })),
  ]
    .filter(({ time }) => Number.isFinite(time))
    .sort((one, other) => one.time - other.time)
}

function wokenRows(): Fed[] {
  return merged(woken, wokenChild)
}

function feedWoken(
  view: View,
  fed: readonly { readonly child: boolean; readonly row: Row }[],
  seen: string[] = [],
): string[] {
  for (const { child, row } of fed) {
    if (child) view.work.child(WOKEN_AGENT, row)
    else view.work.row(row)
    const state = view.shown.at(-1)?.subagents.find(({ title }) => title === "Kid")?.state ?? ""
    if (state !== seen.at(-1)) seen.push(state)
  }
  return seen
}

test("a Claude Code subagent that its own background command wakes runs again until its next notice", () => {
  const view = watching(BEFORE_ROWS)
  expect(feedWoken(view, wokenRows())).toEqual([
    "",
    "running",
    "completed",
    "running",
    "completed",
    "",
  ])
  expect(view.work.followed()).toEqual([])
})

test("a host that starts while a woken Claude Code subagent works shows it incomplete until its next notice", () => {
  const started = Date.parse("2026-12-29T05:29:15.000Z")
  const view = watching(started)
  const fed = wokenRows()
  const live = fed.findIndex(({ time }) => time >= started)
  view.feed(fed.slice(0, live).flatMap(({ child, row }) => (child ? [] : [row])))
  for (const { child, row } of fed.slice(0, live)) if (child) view.work.child(WOKEN_AGENT, row)
  view.work.historyRead()
  view.work.publish()
  expect(view.last().subagents.map(({ state }) => state)).toEqual(["incomplete"])
  expect(feedWoken(view, fed.slice(live), ["incomplete"])).toEqual([
    "incomplete",
    "running",
    "completed",
    "",
  ])
})

test("a row in a Claude Code subagent's own transcript that is not a message does not wake it", () => {
  const view = watching(BEFORE_ROWS)
  const fed = wokenRows()
  const woke = fed.findIndex(
    ({ child, time }) => child && time > Date.parse("2026-12-29T05:29:12.000Z"),
  )
  feedWoken(view, fed.slice(0, woke))
  view.work.child(WOKEN_AGENT, {
    subtype: "turn_duration",
    timestamp: "2026-12-29T05:29:13.000Z",
    type: "system",
  })
  expect(view.last().subagents.map(({ state }) => state)).toEqual(["completed"])
})

test("a Claude Code host follows the own transcript of each listed subagent whose agent id it knows", () => {
  const view = watching(BEFORE_ROWS)
  const launched = woken.findIndex(
    (row) => fields(row["toolUseResult"])?.["agentId"] === WOKEN_AGENT,
  )
  view.feed(woken.slice(0, launched))
  expect(view.work.followed()).toEqual([])
  view.feed(woken.slice(launched, launched + 1))
  expect(view.work.followed()).toEqual([WOKEN_AGENT])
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
  const row = { agent: "general-purpose", id: "toolu_msg_001_0", title: "Check twice" }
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

const LINES = "Count the lines"
const PLANNED: readonly AgentStreamPlanEntry[] = [
  { content: READ, status: "in_progress" },
  { content: LINES, status: "pending" },
]
const SUBAGENT_DONE: readonly AgentStreamPlanEntry[] = [
  { content: READ, status: "completed" },
  { content: LINES, status: "pending" },
  { content: WRITE, status: "pending" },
]
const SUMMARY_STARTED: readonly AgentStreamPlanEntry[] = [
  { content: READ, status: "completed" },
  { content: LINES, status: "pending" },
  { content: WRITE, status: "in_progress" },
]

function statusSet(id: string, status: string, time: string): Row[] {
  const call = childTasks.find((row) => row["type"] === "assistant" && says(row, '"TaskUpdate"'))
  const result = childTasks.find(
    (row) => fields(row["toolUseResult"])?.["statusChange"] !== undefined,
  )
  const toolUseId = `toolu_status_${id}`
  return [
    {
      ...call,
      message: {
        content: [
          { id: toolUseId, input: { status, taskId: id }, name: "TaskUpdate", type: "tool_use" },
        ],
        id: `msg_status_${id}`,
        role: "assistant",
      },
      timestamp: `2026-12-28T${time}Z`,
    },
    {
      ...result,
      message: {
        content: [
          { content: `Updated task #${id} status`, tool_use_id: toolUseId, type: "tool_result" },
        ],
        role: "user",
      },
      timestamp: `2026-12-28T${time}Z`,
      toolUseResult: { success: true, taskId: id, updatedFields: ["status"] },
    },
  ]
}

function answeredAs(toolUseId: string, answer: string): Row[] {
  return childTasksChild.map((row) =>
    says(row, `"tool_use_id":"${toolUseId}"`)
      ? {
          ...row,
          message: {
            content: [{ content: answer, tool_use_id: toolUseId, type: "tool_result" }],
            role: "user",
          },
        }
      : row,
  )
}

test("a task that a Claude Code subagent creates or updates shows in the to-do list in the order its result rows were written", () => {
  const view = watching(BEFORE_ROWS)
  for (const { child, row } of merged(childTasks, childTasksChild)) {
    if (child) view.work.child(TASKS_AGENT, row)
    else view.work.row(row)
  }
  expect(plans(view.shown)).toEqual([
    [{ content: READ, status: "pending" }],
    [
      { content: READ, status: "pending" },
      { content: LINES, status: "pending" },
    ],
    PLANNED,
    [
      { content: READ, status: "completed" },
      { content: LINES, status: "pending" },
    ],
    SUBAGENT_DONE,
  ])
  expect(view.warnings).toEqual([])
})

test("a Claude Code host shows the tasks a subagent created or closed before the main agent's next TaskList", () => {
  const view = watching(BEFORE_ROWS)
  view.feed(resultOf(childTasks, "toolu_msg_005_0"))
  expect(view.work.followed()).toEqual([TASKS_AGENT])
  expect(view.last().plan).toEqual(PLANNED)
  const { subagents } = view.last()
  for (const row of childTasksChild) view.work.child(TASKS_AGENT, row)
  expect(view.last().plan).toEqual(SUBAGENT_DONE)
  expect(view.last().subagents).toEqual(subagents)
})

test("a subagent's own Agent and TodoWrite calls change neither list", () => {
  const view = watching(BEFORE_ROWS)
  view.feed(resultOf(childTasks, "toolu_msg_005_0"))
  for (const row of childTasksChild) view.work.child(TASKS_AGENT, row)
  const before = view.last()
  const call = childTasksChild.find((row) => row["type"] === "assistant" && says(row, "TaskCreate"))
  const result = resultOf(childTasksChild, "toolu_msg_008_0").at(-1)
  view.work.child(TASKS_AGENT, {
    ...call,
    message: {
      content: [
        {
          id: "toolu_child_agent",
          input: { description: "Grandchild", prompt: "go", subagent_type: "general-purpose" },
          name: "Agent",
          type: "tool_use",
        },
        { id: "toolu_child_todos", input: { todos: [] }, name: "TodoWrite", type: "tool_use" },
      ],
      id: "msg_child_calls",
      role: "assistant",
    },
    timestamp: "2026-12-28T23:35:51.300Z",
  })
  view.work.child(TASKS_AGENT, {
    ...result,
    message: {
      content: [
        { content: "Todos changed", tool_use_id: "toolu_child_todos", type: "tool_result" },
      ],
      role: "user",
    },
    timestamp: "2026-12-28T23:35:51.310Z",
    toolUseResult: { newTodos: [{ content: "Own step", status: "in_progress" }], oldTodos: [] },
  })
  expect(view.last()).toEqual(before)
})

test("a subagent's task call that the host reads after later calls of the main agent applies at the time of its result", () => {
  const view = watching(BEFORE_ROWS)
  view.feed([...childTasks, ...statusSet("3", "in_progress", "23:35:51.420")])
  expect(view.last().plan).toEqual(SUMMARY_STARTED)
  for (const row of childTasksChild) view.work.child(TASKS_AGENT, row)
  expect(view.last().plan).toEqual(SUMMARY_STARTED)
})

test("a task a subagent created comes before one the main agent created after it, also when the host reads the subagent late, with or without a TaskList before both", () => {
  const listCall = childTasks.find((row) => row["type"] === "assistant" && says(row, '"TaskList"'))
  const listAnswer = resultOf(childTasks, "toolu_msg_010_0").at(-1)
  const listed: Row[] = [
    { ...listCall, timestamp: "2026-12-28T23:35:51.000Z" },
    {
      ...listAnswer,
      timestamp: "2026-12-28T23:35:51.001Z",
      toolUseResult: {
        tasks: [
          { blockedBy: [], id: "1", status: "in_progress", subject: READ },
          { blockedBy: [], id: "2", status: "pending", subject: LINES },
        ],
      },
    },
  ]
  for (const between of [[], listed]) {
    const view = watching(BEFORE_ROWS)
    view.feed([
      ...resultOf(childTasks, "toolu_msg_004_0"),
      ...between,
      ...created("4", "Check the count", "23:35:51.300"),
    ])
    for (const row of childTasksChild) view.work.child(TASKS_AGENT, row)
    expect(view.last().plan).toEqual([
      ...SUBAGENT_DONE,
      { content: "Check the count", status: "pending" },
    ])
  }
})

test("a subagent's task call older than the steps the to-do list keeps changes nothing", () => {
  const view = watching(BEFORE_ROWS)
  view.feed([...childTasks, ...statusSet("3", "in_progress", "23:35:51.420")])
  for (let index = 0; index < WORK_ROWS_MAX; index += 1) {
    view.work.row(prompt(`next ${index}`, `23:36:00.${String(index).padStart(3, "0")}`))
  }
  expect(view.last().plan).toEqual(SUMMARY_STARTED)
  for (const row of childTasksChild) view.work.child(TASKS_AGENT, row)
  expect(view.last().plan).toEqual(SUMMARY_STARTED)
})

test("a TaskCreate answer in a subagent's transcript that does not read `Task #N created successfully: <subject>` adds nothing and warns once", () => {
  const view = watching(BEFORE_ROWS)
  view.feed(resultOf(childTasks, "toolu_msg_005_0"))
  for (const answer of [
    "Task #three created successfully: Write the summary",
    "Not saved. Task #3 created successfully: Write the summary",
    "Task #3 created successfully: Write the summary\nTask #4 created successfully: Again",
    "Task #3 created: Write the summary",
  ]) {
    for (const row of answeredAs("toolu_msg_008_0", answer)) view.work.child(TASKS_AGENT, row)
  }
  expect(view.last().plan).toEqual([
    { content: READ, status: "completed" },
    { content: LINES, status: "pending" },
  ])
  expect(view.warnings).toHaveLength(1)
  expect(view.warnings[0]).toContain("TaskCreate")
})

test("a TaskUpdate answer in a subagent's transcript that does not read `Updated task #N <fields>` changes nothing and warns once", () => {
  const view = watching(BEFORE_ROWS)
  view.feed(resultOf(childTasks, "toolu_msg_005_0"))
  for (const answer of [
    "Updated task #one status",
    "Not saved. Updated task #1 status",
    "Updated task #1",
  ]) {
    for (const row of answeredAs("toolu_msg_007_0", answer)) view.work.child(TASKS_AGENT, row)
  }
  expect(view.last().plan).toEqual([...PLANNED, { content: WRITE, status: "pending" }])
  expect(view.warnings).toHaveLength(1)
  expect(view.warnings[0]).toContain("TaskUpdate")
})
