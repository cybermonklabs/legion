import type { AgentStreamPlanEntry, AgentStreamSubagentState } from "@legion/contracts"
import {
  type Fields,
  fields,
  firstLine,
  planFinished,
  type SubagentStart,
  Subagents,
  text,
  timeOf,
  WORK_ROWS_MAX,
  type WorkDeps,
} from "./agent-work"
import { rememberBounded, rememberBoundedEntry } from "./bounded-set"
import { claudeResponseRow } from "./claude-transcript-events"

type TaskStatus = "pending" | "in_progress" | "completed"

const TASK_STATUSES: readonly TaskStatus[] = ["pending", "in_progress", "completed"]

interface Task {
  readonly subject: string
  readonly status: TaskStatus
  readonly blockedBy: readonly string[]
}

interface Call {
  readonly name: string
  readonly input: Fields | undefined
  readonly source: string | undefined
}

interface Lists {
  tasks: Map<string, Task>
  todos: readonly AgentStreamPlanEntry[]
  family: "tasks" | "todos"
}

interface PlanStep {
  readonly at: number | undefined
  readonly source: string | undefined
  readonly apply: (lists: Lists) => boolean
}

interface ClaudeWorkDeps extends WorkDeps {
  readonly warn: (text: string) => void
}

const WATCHED_TOOLS = new Set([
  "Agent",
  "SendMessage",
  "Task",
  "TaskCreate",
  "TaskList",
  "TaskStop",
  "TaskUpdate",
  "TodoWrite",
])

const CHILD_TOOLS = new Set(["TaskCreate", "TaskUpdate"])

const CREATED_TASK = /^Task #(\d+) created successfully: (.+)$/
const UPDATED_TASK = /^Updated task #(\d+) .+$/

const TEXT_ANSWERS = new Map<string, (answer: string) => Fields | undefined>([
  [
    "TaskCreate",
    (answer) => {
      const read = CREATED_TASK.exec(answer)
      return read === null ? undefined : { task: { id: read[1], subject: read[2] } }
    },
  ],
  [
    "TaskUpdate",
    (answer) => {
      const read = UPDATED_TASK.exec(answer)
      return read === null ? undefined : { success: true, taskId: read[1] }
    },
  ],
])

const NOTIFIED_ENDS = new Map<string, AgentStreamSubagentState>([
  ["completed", "completed"],
  ["failed", "failed"],
  ["killed", "incomplete"],
])

const NOTIFICATION_OPEN = "<task-notification>"
const NOTIFIED_TOOL_USE = /^<tool-use-id>([^<\n]+)<\/tool-use-id>$/m
const NOTIFIED_TASK = /^<task-id>([^<\n]+)<\/task-id>$/m
const NOTIFIED_STATUS = /^<status>([^<\n]+)<\/status>$/m
const NOTIFIED_TOOL_USES = /<tool_uses>(\d+)<\/tool_uses>/g
const INTERRUPTION = /^\[Request interrupted by user[^\]\n]*\]$/
const COMMAND_OPEN = "<command-name>"

function taskStatus(value: unknown): TaskStatus | undefined {
  return TASK_STATUSES.find((status) => status === value)
}

function count(value: unknown): number | undefined {
  return Number.isSafeInteger(value) && (value as number) >= 0 ? (value as number) : undefined
}

function ids(value: unknown): string[] {
  return Array.isArray(value) ? value.filter((id): id is string => text(id) !== undefined) : []
}

function promptText(content: unknown): string | undefined {
  if (typeof content === "string") return text(content)
  if (!Array.isArray(content)) return undefined
  const texts = content.flatMap((block) => {
    const part = fields(block)
    return part?.["type"] === "text" && typeof part["text"] === "string" ? [part["text"]] : []
  })
  return texts.length === 0 ? undefined : texts.join("\n")
}

function todoList(value: unknown): AgentStreamPlanEntry[] | undefined {
  if (!Array.isArray(value)) return undefined
  const entries: AgentStreamPlanEntry[] = []
  for (const item of value) {
    const todo = fields(item)
    const content = text(todo?.["content"])
    const status = taskStatus(todo?.["status"])
    if (content === undefined || status === undefined) return undefined
    entries.push({ content, status })
  }
  return entries
}

function emptyLists(): Lists {
  return { family: "tasks", tasks: new Map(), todos: [] }
}

function planOf({ family, tasks, todos }: Lists): readonly AgentStreamPlanEntry[] {
  if (family === "todos") return todos
  const open = (id: string): Task | undefined => {
    const task = tasks.get(id)
    return task === undefined || task.status === "completed" ? undefined : task
  }
  return [...tasks.values()].map(({ blockedBy, status, subject }) => {
    const blockers = status === "pending" ? blockedBy.flatMap((id) => open(id)?.subject ?? []) : []
    return blockers.length === 0
      ? { content: subject, status }
      : { blocker: blockers.join(", "), content: subject, status: "blocked" }
  })
}

function taskList(value: unknown): Map<string, Task> | undefined {
  if (!Array.isArray(value)) return undefined
  const listed = new Map<string, Task>()
  for (const item of value) {
    const task = fields(item)
    const id = text(task?.["id"])
    const subject = text(task?.["subject"])
    const status = taskStatus(task?.["status"])
    if (id === undefined || subject === undefined || status === undefined) return undefined
    listed.set(id, { blockedBy: ids(task?.["blockedBy"]), status, subject })
  }
  return listed
}

export class ClaudeWork {
  readonly #deps: ClaudeWorkDeps
  readonly #subagents: Subagents
  readonly #calls = new Map<string, Call>()
  readonly #agents = new Map<string, string>()
  readonly #resumes = new Map<string, string>()
  readonly #notices = new Set<string>()
  readonly #launches = new Map<string, Omit<SubagentStart, "at">>()
  readonly #unread = new Set<string>()
  #base = emptyLists()
  #lists = emptyLists()
  #steps: PlanStep[] = []
  #foldedAt = Number.NEGATIVE_INFINITY
  #changed = false

  constructor(deps: ClaudeWorkDeps) {
    this.#deps = deps
    this.#subagents = new Subagents(deps.startedAt)
  }

  row(raw: Fields): void {
    const row = fields(raw)
    if (row === undefined || row["isSidechain"] === true || row["agentId"] !== undefined) return
    const at = timeOf(row["timestamp"])
    switch (row["type"]) {
      case "assistant":
        this.#assistant(row, at)
        break
      case "user":
        this.#user(row, at)
        break
      case "attachment":
        this.#attachment(row, at)
        break
      case "system":
        if (row["subtype"] === "agents_killed" && at !== undefined) {
          this.#subagents.turnEnded()
          this.#mark(this.#subagents.stop(at))
        }
        break
      case "queue-operation":
        if (row["operation"] === "enqueue") this.#notified(text(row["content"]) ?? "", at, true)
        if (row["operation"] === "remove") this.#notified(text(row["content"]) ?? "", at)
        break
    }
    if (!this.#changed) return
    this.#changed = false
    this.publish()
  }

  publish(): void {
    this.#deps.publish(planOf(this.#lists), this.#subagents.list())
  }

  historyRead(): void {
    this.#subagents.historyRead()
  }

  followed(): string[] {
    const listed = new Set(this.#subagents.list().map(({ id }) => id))
    return [...this.#agents].flatMap(([agentId, id]) => (listed.has(id) ? [agentId] : []))
  }

  child(agentId: string, raw: Fields): void {
    const row = fields(raw)
    if (row === undefined || (row["type"] !== "user" && row["type"] !== "assistant")) return
    const at = timeOf(row["timestamp"])
    if (row["type"] === "assistant") this.#assistant(row, at, agentId)
    else this.#results(row, at)
    const id = this.#agents.get(agentId)
    if (id !== undefined) this.#mark(this.#subagents.working(id, at))
    if (!this.#changed) return
    this.#changed = false
    this.publish()
  }

  stop(at: number): void {
    if (this.#subagents.stop(at)) this.publish()
  }

  reset(startedAt?: number): void {
    this.#calls.clear()
    this.#notices.clear()
    this.#agents.clear()
    this.#resumes.clear()
    this.#launches.clear()
    this.#base = emptyLists()
    this.#lists = emptyLists()
    this.#steps = []
    this.#foldedAt = Number.NEGATIVE_INFINITY
    this.#subagents.clear(startedAt)
    this.#changed = false
    this.publish()
  }

  #mark(changed: boolean): void {
    if (changed) this.#changed = true
  }

  #fold(at: number | undefined, apply: PlanStep["apply"], source?: string): void {
    let index = this.#steps.length
    while (at !== undefined) {
      const before = this.#steps[index - 1]
      if (before === undefined || before.source === source) break
      if ((before.at ?? Number.NEGATIVE_INFINITY) <= at) break
      index -= 1
    }
    if (index === 0 && at !== undefined && at < this.#foldedAt) return
    this.#steps.splice(index, 0, { apply, at, source })
    if (index === this.#steps.length - 1) {
      this.#mark(apply(this.#lists))
    } else {
      this.#lists = { ...this.#base, tasks: new Map(this.#base.tasks) }
      for (const step of this.#steps) step.apply(this.#lists)
      this.#changed = true
    }
    if (this.#steps.length <= WORK_ROWS_MAX) return
    const oldest = this.#steps.shift()
    if (oldest === undefined) return
    oldest.apply(this.#base)
    this.#foldedAt = Math.max(this.#foldedAt, oldest.at ?? Number.NEGATIVE_INFINITY)
  }

  #assistant(row: Fields, at: number | undefined, source?: string): void {
    const watched = source === undefined ? WATCHED_TOOLS : CHILD_TOOLS
    for (const use of claudeResponseRow(row)?.blocks ?? []) {
      if (use["type"] !== "tool_use") continue
      const id = text(use["id"])
      const name = text(use["name"])
      if (id === undefined || name === undefined || !watched.has(name)) continue
      const input = fields(use["input"])
      rememberBoundedEntry(this.#calls, id, { input, name, source }, WORK_ROWS_MAX)
      if (name !== "Agent" && (name !== "Task" || typeof input?.["prompt"] !== "string")) continue
      const agent = text(input?.["subagent_type"])
      const title = text(input?.["description"]) ?? text(input?.["name"]) ?? agent ?? id
      rememberBoundedEntry(this.#launches, id, { agent, title }, WORK_ROWS_MAX)
      this.#mark(this.#subagents.start(id, { agent, at, title }))
    }
  }

  #results(row: Fields, at: number | undefined): boolean {
    const content = fields(row["message"])?.["content"]
    const results = Array.isArray(content)
      ? content.flatMap((block) => {
          const part = fields(block)
          return part?.["type"] === "tool_result" ? [part] : []
        })
      : []
    if (results.length === 0) return false
    const outcome = results.length === 1 ? fields(row["toolUseResult"]) : undefined
    const denied = results.length === 1 && text(row["toolDenialKind"]) !== undefined
    for (const result of results) this.#result(result, outcome, denied, at)
    return true
  }

  #user(row: Fields, at: number | undefined): void {
    if (this.#results(row, at)) return
    if (row["isMeta"] === true || row["isCompactSummary"] === true) return
    const prompt = promptText(fields(row["message"])?.["content"])
    if (prompt === undefined) return
    if (INTERRUPTION.test(prompt.trim())) {
      this.#subagents.turnEnded()
      return
    }
    if (row["turnOrigin"] === undefined && prompt.trimStart().startsWith(COMMAND_OPEN)) return
    this.#subagents.turnEnded()
    this.#notified(prompt, at)
    this.#mark(this.#subagents.turnStarted())
    this.#fold(at, (lists) => {
      if (!planFinished(planOf(lists))) return false
      if (lists.family === "todos") lists.todos = []
      else lists.tasks = new Map()
      return true
    })
  }

  #attachment(row: Fields, at: number | undefined): void {
    const attachment = fields(row["attachment"])
    if (attachment?.["type"] !== "queued_command") return
    if (attachment["commandMode"] !== "task-notification") return
    const prompt = text(attachment["prompt"])
    if (prompt !== undefined) this.#notified(prompt, at)
  }

  #result(
    block: Fields,
    outcome: Fields | undefined,
    denied: boolean,
    at: number | undefined,
  ): void {
    const id = text(block["tool_use_id"])
    const call = id === undefined ? undefined : this.#calls.get(id)
    if (id === undefined || call === undefined) return
    this.#calls.delete(id)
    const failed = block["is_error"] === true
    if (this.#subagents.has(id)) {
      this.#agentAnswered(id, denied ? "denied" : failed ? "failed" : "answered", outcome, at)
      return
    }
    if (failed) return
    const answer = outcome ?? this.#textAnswer(call.name, block)
    switch (call.name) {
      case "TaskCreate":
        this.#created(answer, at, call.source)
        break
      case "TaskUpdate":
        this.#updated(call.input, answer, at, call.source)
        break
      case "TaskList":
        this.#listed(answer, at)
        break
      case "TaskStop":
        this.#stopped(call.input, answer, at)
        break
      case "TodoWrite":
        this.#wrote(answer, at)
        break
      case "SendMessage":
        this.#resumed(id, answer, at)
        break
    }
  }

  #textAnswer(tool: string, block: Fields): Fields | undefined {
    const read = TEXT_ANSWERS.get(tool)
    if (read === undefined) return undefined
    const answer = promptText(block["content"]) ?? ""
    const outcome = read(answer)
    if (outcome !== undefined || this.#unread.has(tool)) return outcome
    this.#unread.add(tool)
    this.#deps.warn(
      `the live view could not read a Claude Code ${tool} answer: ${firstLine(answer) ?? "it has no text"}`,
    )
    return undefined
  }

  #agentAnswered(
    id: string,
    answer: "answered" | "denied" | "failed",
    outcome: Fields | undefined,
    at: number | undefined,
  ): void {
    if (answer !== "answered") {
      this.#mark(this.#subagents.end(id, answer === "denied" ? "incomplete" : "failed", at))
      return
    }
    const agentId = text(outcome?.["agentId"]) ?? text(outcome?.["taskId"])
    if (agentId !== undefined) rememberBoundedEntry(this.#agents, agentId, id, WORK_ROWS_MAX)
    if (outcome?.["status"] !== "completed") return
    this.#mark(
      this.#subagents.end(id, "completed", at, {
        agent: text(outcome["agentType"]),
        toolCount: count(outcome["totalToolUseCount"]),
      }),
    )
  }

  #notified(prompt: string, at: number | undefined, queued = false): void {
    if (!prompt.includes(NOTIFICATION_OPEN)) return
    for (const notification of prompt.split(NOTIFICATION_OPEN).slice(1)) {
      const named = NOTIFIED_TOOL_USE.exec(notification)?.[1]?.trim()
      const id =
        named === undefined
          ? this.#agents.get(NOTIFIED_TASK.exec(notification)?.[1]?.trim() ?? "")
          : this.#subagents.has(named)
            ? named
            : this.#resumes.get(named)
      const state = NOTIFIED_ENDS.get(NOTIFIED_STATUS.exec(notification)?.[1]?.trim() ?? "")
      if (id === undefined || state === undefined || !this.#subagents.has(id)) continue
      const notice = `${named} ${state}`
      const news = named === undefined ? queued : !this.#notices.has(notice)
      if (news) {
        if (named !== undefined) rememberBounded(this.#notices, notice, WORK_ROWS_MAX)
        const toolUses = [...notification.matchAll(NOTIFIED_TOOL_USES)].at(-1)?.[1]
        this.#mark(
          this.#subagents.end(id, state, at, {
            toolCount: toolUses === undefined ? undefined : count(Number(toolUses)),
          }),
        )
      }
      if (queued) this.#subagents.queued(id)
      else this.#subagents.delivered(id)
    }
  }

  #stopped(input: Fields | undefined, outcome: Fields | undefined, at: number | undefined): void {
    const taskId =
      text(outcome?.["task_id"]) ?? text(input?.["task_id"]) ?? text(input?.["shell_id"])
    const id = taskId === undefined ? undefined : this.#agents.get(taskId)
    if (id === undefined || this.#subagents.ended(id)) return
    this.#mark(this.#subagents.end(id, "incomplete", at))
  }

  #resumed(useId: string, outcome: Fields | undefined, at: number | undefined): void {
    if (outcome?.["success"] !== true) return
    const agentId = text(outcome["resumedAgentId"])
    const id = agentId === undefined ? undefined : this.#agents.get(agentId)
    const launch = id === undefined ? undefined : this.#launches.get(id)
    if (id === undefined || launch === undefined) return
    rememberBoundedEntry(this.#resumes, useId, id, WORK_ROWS_MAX)
    this.#mark(this.#subagents.start(id, { ...launch, at }) || this.#subagents.run(id, at))
  }

  #created(outcome: Fields | undefined, at: number | undefined, source: string | undefined): void {
    const task = fields(outcome?.["task"])
    const id = text(task?.["id"])
    const subject = text(task?.["subject"])
    if (id === undefined || subject === undefined) return
    this.#fold(
      at,
      (lists) => {
        rememberBoundedEntry(
          lists.tasks,
          id,
          { blockedBy: [], status: "pending", subject },
          WORK_ROWS_MAX,
        )
        lists.family = "tasks"
        return true
      },
      source,
    )
  }

  #updated(
    input: Fields | undefined,
    outcome: Fields | undefined,
    at: number | undefined,
    source: string | undefined,
  ): void {
    if (outcome?.["success"] !== true) return
    const id = text(input?.["taskId"]) ?? text(outcome["taskId"])
    if (id === undefined) return
    this.#fold(
      at,
      (lists) => {
        const task = lists.tasks.get(id)
        if (task === undefined) return false
        lists.family = "tasks"
        if (input?.["status"] === "deleted") {
          lists.tasks.delete(id)
          return true
        }
        const blockedBy = new Set([...task.blockedBy, ...ids(input?.["addBlockedBy"])])
        lists.tasks.set(id, {
          blockedBy: [...blockedBy],
          status: taskStatus(input?.["status"]) ?? task.status,
          subject: text(input?.["subject"]) ?? task.subject,
        })
        for (const blocked of ids(input?.["addBlocks"])) {
          const other = lists.tasks.get(blocked)
          if (other === undefined || other.blockedBy.includes(id)) continue
          lists.tasks.set(blocked, { ...other, blockedBy: [...other.blockedBy, id] })
        }
        return true
      },
      source,
    )
  }

  #listed(outcome: Fields | undefined, at: number | undefined): void {
    const listed = taskList(outcome?.["tasks"])
    if (listed === undefined) return
    this.#fold(at, (lists) => {
      lists.tasks = new Map(listed)
      lists.family = "tasks"
      return true
    })
  }

  #wrote(outcome: Fields | undefined, at: number | undefined): void {
    const todos = todoList(outcome?.["newTodos"])
    if (todos === undefined) return
    this.#fold(at, (lists) => {
      lists.todos = todos
      lists.family = "todos"
      return true
    })
  }
}
