import {
  AGENT_STREAM_WORK_LIMITS,
  type AgentStreamPlanEntry,
  type AgentStreamToolResultView,
  capAgentStreamText,
} from "@legion/contracts"
import { agentStreamPlanUpdate } from "@legion/pi-shared/agent-stream-tools"
import { type Fields, fields, planFinished, text, WORK_ROWS_MAX } from "./agent-work"
import { rememberBoundedEntry } from "./bounded-set"
import { claudeResponseRow } from "./claude-transcript-events"

type TaskStatus = "pending" | "in_progress" | "completed"

const TASK_STATUSES: readonly TaskStatus[] = ["pending", "in_progress", "completed"]

export interface Task {
  readonly subject: string
  readonly status: TaskStatus
  readonly blockedBy: readonly string[]
}

export type PlanView = Extract<AgentStreamToolResultView, { kind: "plan" }>

export const PLAN_TOOLS: ReadonlySet<string> = new Set([
  "TaskCreate",
  "TaskList",
  "TaskUpdate",
  "TodoWrite",
])

const INTERRUPTION = /^\[Request interrupted by user[^\]\n]*\]$/
const COMMAND_OPEN = "<command-name>"

export function workText(value: string): string {
  return capAgentStreamText(value, AGENT_STREAM_WORK_LIMITS.textChars)
}

function taskStatus(value: unknown): TaskStatus | undefined {
  return TASK_STATUSES.find((status) => status === value)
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

export function toolResults(row: Fields): Fields[] {
  const content = fields(row["message"])?.["content"]
  return Array.isArray(content)
    ? content.flatMap((block) => {
        const part = fields(block)
        return part?.["type"] === "tool_result" ? [part] : []
      })
    : []
}

export function claudePromptTurn(
  row: Fields,
): { readonly prompt: string; readonly turn: "started" | "interrupted" } | undefined {
  if (row["type"] !== "user" || row["isMeta"] === true || row["isCompactSummary"] === true) {
    return undefined
  }
  if (toolResults(row).length > 0) return undefined
  const prompt = promptText(fields(row["message"])?.["content"])
  if (prompt === undefined) return undefined
  if (INTERRUPTION.test(prompt.trim())) return { prompt, turn: "interrupted" }
  if (row["turnOrigin"] === undefined && prompt.trimStart().startsWith(COMMAND_OPEN)) {
    return undefined
  }
  return { prompt, turn: "started" }
}

export function todoList(value: unknown): AgentStreamPlanEntry[] | undefined {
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

export function taskList(value: unknown): Map<string, Task> | undefined {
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

export function taskPlan(tasks: ReadonlyMap<string, Task>): AgentStreamPlanEntry[] {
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

interface TaskEdit {
  readonly taskId: string | undefined
  readonly deleted: boolean
  readonly status: TaskStatus | undefined
  readonly subject: string | undefined
  readonly addBlockedBy: readonly string[]
  readonly addBlocks: readonly string[]
}

interface PlanCall {
  readonly name: string
  readonly edit?: TaskEdit
}

function taskEdit(input: Fields | undefined): TaskEdit {
  const subject = text(input?.["subject"])
  return {
    addBlockedBy: ids(input?.["addBlockedBy"]),
    addBlocks: ids(input?.["addBlocks"]),
    deleted: input?.["status"] === "deleted",
    status: taskStatus(input?.["status"]),
    subject: subject === undefined ? undefined : workText(subject),
    taskId: text(input?.["taskId"]),
  }
}

const SLOT_BYTES = 96
const CHAR_BYTES = 3

function textBytes(values: readonly (string | undefined)[]): number {
  let bytes = 0
  for (const value of values) bytes += CHAR_BYTES * (value?.length ?? 0)
  return bytes
}

export class ClaudePlan {
  #calls = new Map<string, PlanCall>()
  #tasks = new Map<string, Task>()
  #todos: readonly AgentStreamPlanEntry[] = []
  #family: "tasks" | "todos" = "tasks"

  clone(): ClaudePlan {
    const copy = new ClaudePlan()
    copy.#calls = new Map(this.#calls)
    copy.#tasks = new Map(this.#tasks)
    copy.#todos = this.#todos
    copy.#family = this.#family
    return copy
  }

  weight(previous: ClaudePlan | undefined): number {
    const tasks = previous === undefined ? undefined : previous.#tasks
    const calls = previous === undefined ? undefined : previous.#calls
    const todos = previous === undefined ? undefined : previous.#todos
    let bytes = (this.#tasks.size + this.#calls.size) * SLOT_BYTES
    for (const [id, task] of this.#tasks) {
      if (tasks?.get(id) === task) continue
      bytes += SLOT_BYTES + textBytes([id, task.subject, ...task.blockedBy])
    }
    for (const [id, call] of this.#calls) {
      if (calls?.get(id) === call) continue
      const edit = call.edit
      bytes +=
        SLOT_BYTES +
        textBytes([
          id,
          call.name,
          edit?.taskId,
          edit?.subject,
          ...(edit?.addBlockedBy ?? []),
          ...(edit?.addBlocks ?? []),
        ])
    }
    if (todos !== this.#todos) {
      for (const entry of this.#todos) {
        bytes += SLOT_BYTES + textBytes([entry.content, entry.phase, entry.blocker])
      }
    }
    return bytes
  }

  entries(): readonly AgentStreamPlanEntry[] {
    return this.#family === "todos" ? this.#todos : taskPlan(this.#tasks)
  }

  row(row: Fields, answered?: (toolCallId: string, view: PlanView | undefined) => void): boolean {
    if (row["type"] === "assistant") {
      for (const use of claudeResponseRow(row)?.blocks ?? []) {
        if (use["type"] !== "tool_use") continue
        const id = text(use["id"])
        const name = text(use["name"])
        if (id === undefined || name === undefined || !PLAN_TOOLS.has(name)) continue
        const call =
          name === "TaskUpdate" ? { edit: taskEdit(fields(use["input"])), name } : { name }
        rememberBoundedEntry(this.#calls, id, call, WORK_ROWS_MAX)
      }
      return false
    }
    if (row["type"] !== "user") return false
    const results = toolResults(row)
    if (results.length === 0) {
      return claudePromptTurn(row)?.turn === "started" && this.turnStarted()
    }
    const outcome = results.length === 1 ? fields(row["toolUseResult"]) : undefined
    let changed = false
    for (const block of results) {
      const id = text(block["tool_use_id"])
      const call = id === undefined ? undefined : this.#calls.get(id)
      if (id === undefined || call === undefined) continue
      this.#calls.delete(id)
      if (block["is_error"] === true) {
        answered?.(id, undefined)
        continue
      }
      const edits =
        answered !== undefined && (call.name === "TaskCreate" || call.name === "TaskUpdate")
      const before = edits ? taskPlan(this.#tasks) : undefined
      const beforeKeys = edits ? [...this.#tasks.keys()] : []
      changed = this.#result(call, outcome) || changed
      const after = before === undefined ? undefined : taskPlan(this.#tasks)
      answered?.(
        id,
        before === undefined || after === undefined
          ? undefined
          : agentStreamPlanUpdate(before, after, {
              after: [...this.#tasks.keys()],
              before: beforeKeys,
            }),
      )
    }
    return changed
  }

  turnStarted(): boolean {
    if (!planFinished(this.entries())) return false
    if (this.#family === "todos") this.#todos = []
    else this.#tasks = new Map()
    return true
  }

  #result({ edit, name }: PlanCall, outcome: Fields | undefined): boolean {
    switch (name) {
      case "TaskCreate":
        return this.#created(outcome)
      case "TaskUpdate":
        return this.#updated(edit, outcome)
      case "TaskList":
        return this.#listed(outcome)
      case "TodoWrite":
        return this.#wrote(outcome)
      default:
        return false
    }
  }

  #created(outcome: Fields | undefined): boolean {
    const task = fields(outcome?.["task"])
    const id = text(task?.["id"])
    const subject = text(task?.["subject"])
    if (id === undefined || subject === undefined) return false
    rememberBoundedEntry(
      this.#tasks,
      id,
      { blockedBy: [], status: "pending", subject: workText(subject) },
      WORK_ROWS_MAX,
    )
    this.#family = "tasks"
    return true
  }

  #updated(edit: TaskEdit | undefined, outcome: Fields | undefined): boolean {
    if (outcome?.["success"] !== true) return false
    const id = edit?.taskId ?? text(outcome["taskId"])
    const task = id === undefined ? undefined : this.#tasks.get(id)
    if (id === undefined || task === undefined) return false
    this.#family = "tasks"
    if (edit?.deleted === true) {
      this.#tasks.delete(id)
      return true
    }
    const blockedBy = new Set([...task.blockedBy, ...(edit?.addBlockedBy ?? [])])
    this.#tasks.set(id, {
      blockedBy: [...blockedBy],
      status: edit?.status ?? task.status,
      subject: edit?.subject ?? task.subject,
    })
    for (const blocked of edit?.addBlocks ?? []) {
      const other = this.#tasks.get(blocked)
      if (other === undefined || other.blockedBy.includes(id)) continue
      this.#tasks.set(blocked, { ...other, blockedBy: [...other.blockedBy, id] })
    }
    return true
  }

  #listed(outcome: Fields | undefined): boolean {
    const listed = taskList(outcome?.["tasks"])
    if (listed === undefined) return false
    this.#tasks = new Map(
      Array.from(listed, ([id, task]) => [id, { ...task, subject: workText(task.subject) }]),
    )
    this.#family = "tasks"
    return true
  }

  #wrote(outcome: Fields | undefined): boolean {
    const todos = todoList(outcome?.["newTodos"])
    if (todos === undefined) return false
    this.#todos = todos.map((todo) => ({ ...todo, content: workText(todo.content) }))
    this.#family = "todos"
    return true
  }
}
