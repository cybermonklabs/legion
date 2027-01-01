import { createHash } from "node:crypto"
import type {
  AgentStreamPlanEntry,
  AgentStreamSubagent,
  AgentStreamSubagentState,
} from "@legion/contracts"
import {
  type Fields,
  fields,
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

export interface Task {
  readonly subject: string
  readonly status: TaskStatus
  readonly blockedBy: readonly string[]
}

export interface PlanUpdate {
  readonly before: readonly AgentStreamPlanEntry[]
  readonly after: readonly AgentStreamPlanEntry[]
}

interface Call {
  readonly name: string
  readonly input: Fields | undefined
}

interface Notice {
  readonly state: AgentStreamSubagentState
  readonly toolCount: number | undefined
  readonly queued: boolean
  readonly element?: string | undefined
}

interface Heard {
  readonly at: number
  readonly launch?: Omit<SubagentStart, "at">
  readonly answer?: "answered" | "denied" | "failed"
  readonly outcome?: Fields
  readonly notice?: Notice
  readonly resume?: true
}

interface Turn {
  readonly at: number
  readonly ending: number
  readonly start: boolean
  readonly killed: boolean
}

type Taken = Pick<Heard, "at"> & Pick<Notice, "queued">

const FIRST_TURN: Turn = { at: Number.NEGATIVE_INFINITY, ending: 1, killed: false, start: false }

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

const NOTIFIED_ENDS = new Map<string, AgentStreamSubagentState>([
  ["completed", "completed"],
  ["failed", "failed"],
  ["killed", "incomplete"],
])

const NOTIFICATION_OPEN = "<task-notification>"
const NOTIFICATION_CLOSE = "</task-notification>"
const NOTIFIED_TOOL_USE = /^<tool-use-id>([^<\n]+)<\/tool-use-id>$/m
const NOTIFIED_TASK = /^<task-id>([^<\n]+)<\/task-id>$/m
const NOTIFIED_STATUS = /^<status>([^<\n]+)<\/status>$/m
const NOTIFIED_TOOL_USES = /<tool_uses>(\d+)<\/tool_uses>/g
const AGENT_TASK = /^agentId: ([\w-]{1,128})/m
const INTERRUPTION = /^\[Request interrupted by user[^\]\n]*\]$/
const CLOSED_BY_CLAUDE =
  /^(\[(Request interrupted|Tool call (interrupted|did not complete|skipped|not completed|result not in this copy))|The user doesn't want to take this action right now)/
const SYNTHETIC_MODEL = "<synthetic>"
const COMMAND_OPEN = "<command-name>"

function taskStatus(value: unknown): TaskStatus | undefined {
  return TASK_STATUSES.find((status) => status === value)
}

function count(value: unknown): number | undefined {
  return Number.isSafeInteger(value) && (value as number) >= 0 ? (value as number) : undefined
}

function notifiedToolCount(notification: string): number | undefined {
  const toolUses = [...notification.matchAll(NOTIFIED_TOOL_USES)].at(-1)?.[1]
  return toolUses === undefined ? undefined : count(Number(toolUses))
}

function resumedAgent(words: string): string | undefined {
  try {
    const sent = fields(JSON.parse(words))
    return sent?.["success"] === true ? text(sent["resumedAgentId"]) : undefined
  } catch {
    return undefined
  }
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

function rowTexts(content: unknown): string[] {
  if (typeof content === "string") return [content]
  if (!Array.isArray(content)) return []
  return content.flatMap((block) => {
    const part = fields(block)
    if (part?.["type"] === "tool_result") return rowTexts(part["content"])
    return part?.["type"] === "text" && typeof part["text"] === "string" ? [part["text"]] : []
  })
}

function childRuns(row: Fields): boolean {
  const message = fields(row["message"])
  if (row["type"] === "assistant") {
    return (
      message?.["stop_reason"] !== "end_turn" &&
      message?.["model"] !== SYNTHETIC_MODEL &&
      row["isApiErrorMessage"] !== true
    )
  }
  if (row["isCompactSummary"] === true || row["isVisibleInTranscriptOnly"] === true) return false
  const texts = row["type"] === "user" ? rowTexts(message?.["content"]) : undefined
  return texts !== undefined && !texts.every((words) => CLOSED_BY_CLAUDE.test(words.trim()))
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

interface TaskState {
  tasks: Map<string, Task>
  todos: readonly AgentStreamPlanEntry[]
  family: "tasks" | "todos"
}

type TaskChange =
  | { readonly kind: "created"; readonly id: string; readonly subject: string }
  | { readonly kind: "updated"; readonly id: string; readonly input: Fields | undefined }
  | { readonly kind: "listed"; readonly tasks: ReadonlyMap<string, Task> }
  | { readonly kind: "wrote"; readonly todos: readonly AgentStreamPlanEntry[] }
  | { readonly kind: "turn" }

interface LoggedChange {
  readonly at: number
  readonly change: TaskChange
  readonly child?: string
}

const CHILD_TASK_TOOLS = new Set(["TaskCreate", "TaskUpdate"])
const CHILD_CREATED = /^Task #(\S+) created successfully: /
const CHILD_UPDATED = /^Updated task #(\S+) /

function childTaskChange(call: Call, result: Fields): TaskChange | undefined {
  const content = result["content"]
  const words = text(Array.isArray(content) ? fields(content[0])?.["text"] : content) ?? ""
  if (call.name === "TaskUpdate") {
    const id = CHILD_UPDATED.exec(words)?.[1]
    return id === undefined ? undefined : { id, input: call.input, kind: "updated" }
  }
  const id = CHILD_CREATED.exec(words)?.[1]
  const subject = text(call.input?.["subject"])
  return id === undefined || subject === undefined ? undefined : { id, kind: "created", subject }
}

function noTasks(): TaskState {
  return { family: "tasks", tasks: new Map(), todos: [] }
}

function statePlan(state: TaskState): readonly AgentStreamPlanEntry[] {
  return state.family === "todos" ? state.todos : taskPlan(state.tasks)
}

function updateTask(state: TaskState, id: string, input: Fields | undefined): boolean {
  const task = state.tasks.get(id)
  if (task === undefined) return false
  state.family = "tasks"
  if (input?.["status"] === "deleted") {
    state.tasks.delete(id)
    return true
  }
  const blockedBy = new Set([...task.blockedBy, ...ids(input?.["addBlockedBy"])])
  state.tasks.set(id, {
    blockedBy: [...blockedBy],
    status: taskStatus(input?.["status"]) ?? task.status,
    subject: text(input?.["subject"]) ?? task.subject,
  })
  for (const blocked of ids(input?.["addBlocks"])) {
    const other = state.tasks.get(blocked)
    if (other === undefined || other.blockedBy.includes(id)) continue
    state.tasks.set(blocked, { ...other, blockedBy: [...other.blockedBy, id] })
  }
  return true
}

function applyTaskChange(state: TaskState, change: TaskChange): boolean {
  switch (change.kind) {
    case "created": {
      const task: Task = { blockedBy: [], status: "pending", subject: change.subject }
      rememberBoundedEntry(state.tasks, change.id, task, WORK_ROWS_MAX)
      state.family = "tasks"
      return true
    }
    case "updated":
      return updateTask(state, change.id, change.input)
    case "listed":
      state.tasks = new Map(change.tasks)
      state.family = "tasks"
      return true
    case "wrote":
      state.todos = change.todos
      state.family = "todos"
      return true
    case "turn":
      if (!planFinished(statePlan(state))) return false
      if (state.family === "todos") state.todos = []
      else state.tasks = new Map()
      return true
  }
}

export interface ClaudeWorkDeps extends WorkDeps {
  readonly transcriptCursor?: (agentId: string) => string | undefined
}

export function isSubagentRow(row: Fields): boolean {
  return row["isSidechain"] === true || row["agentId"] !== undefined
}

export class ClaudeWork {
  readonly #deps: ClaudeWorkDeps
  readonly #subagents: Subagents
  readonly #calls = new Map<string, Call>()
  readonly #agents = new Map<string, string>()
  readonly #waiting = new Map<string, string>()
  readonly #recorded = new Set<string>()
  readonly #resumes = new Map<string, string>()
  readonly #notices = new Set<string>()
  readonly #launches = new Map<string, Omit<SubagentStart, "at">>()
  readonly #halted = new Set<string>()
  readonly #planUpdates = new Map<string, PlanUpdate>()
  readonly #childCalls = new Map<string, Call>()
  readonly #childApplied = new Set<string>()
  readonly #heard = new Map<string, readonly Heard[]>()
  #turns: Turn[] = [FIRST_TURN]
  #stoppedAt: number | undefined
  #readAt: number | undefined
  #historyAt: number | undefined
  #placed = 0
  #state = noTasks()
  #changes: LoggedChange[] = []
  #changed = false

  constructor(deps: ClaudeWorkDeps) {
    this.#deps = deps
    this.#subagents = new Subagents(deps.startedAt)
  }

  row(raw: Fields): void {
    const row = fields(raw)
    if (row === undefined || isSubagentRow(row)) return
    const at = timeOf(row["timestamp"])
    this.#readAt = at ?? this.#readAt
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
          for (const { id, state } of this.#subagents.list()) {
            if (state === "running") rememberBounded(this.#halted, id, WORK_ROWS_MAX)
          }
          this.#stoppedAt = at
          this.#turned(at, false, true)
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
    this.#deps.publish(this.#plan(), this.#subagentRows())
  }

  #subagentRows(): AgentStreamSubagent[] {
    const rows = this.#subagents.list().map((row) => ({ ...row, toolCallId: row.id }))
    const mint = this.#deps.transcriptCursor
    if (mint === undefined) return rows
    const named = new Map<string, string>()
    for (const [agentId, id] of this.#agents) {
      if (this.#recorded.has(agentId)) named.set(id, agentId)
    }
    return rows.map((row) => {
      const agentId = named.get(row.id)
      const cursor = agentId === undefined ? undefined : mint(agentId)
      return cursor === undefined ? row : { ...row, transcriptCursor: cursor }
    })
  }

  historyRead(): void {
    this.#subagents.historyRead()
    this.#historyAt = this.#readAt
    for (const id of this.#heard.keys()) this.#rebuild(id)
  }

  followed(): string[] {
    const listed = new Set(this.#subagents.list().map(({ id }) => id))
    return [...this.#agents].flatMap(([agentId, id]) => (listed.has(id) ? [agentId] : []))
  }

  linkChild(agentId: string, toolUseId: string): boolean {
    if (this.#agents.has(agentId)) return false
    if (!this.#subagents.has(toolUseId)) {
      rememberBoundedEntry(this.#waiting, agentId, toolUseId, WORK_ROWS_MAX)
      return false
    }
    this.#waiting.delete(agentId)
    rememberBoundedEntry(this.#agents, agentId, toolUseId, WORK_ROWS_MAX)
    this.publish()
    return true
  }

  child(agentId: string, raw: Fields): void {
    const row = fields(raw)
    if (row === undefined) return
    const id = this.#agents.get(agentId)
    let changed = this.#childTasks(row)
    this.#childAgents(row)
    if (row["agentId"] === agentId && !this.#recorded.has(agentId)) {
      rememberBounded(this.#recorded, agentId, WORK_ROWS_MAX)
      changed = id !== undefined
    }
    if (id !== undefined && !this.#halted.has(id) && childRuns(row)) {
      const at = timeOf(row["timestamp"])
      if (this.#subagents.run(id, at, { at, own: true })) {
        changed = true
        const stoppedAt = this.#stoppedAt
        if (at !== undefined && stoppedAt !== undefined && at <= stoppedAt) {
          rememberBounded(this.#halted, id, WORK_ROWS_MAX)
          this.#subagents.end(id, "incomplete", stoppedAt)
        }
      }
    }
    if (changed || this.#changed) {
      this.#changed = false
      this.publish()
    }
  }

  childTasks(raw: Fields): void {
    const row = fields(raw)
    if (row !== undefined && this.#childTasks(row)) this.publish()
  }

  stop(at: number): void {
    if (this.#subagents.stop(at)) this.publish()
  }

  reset(startedAt?: number): void {
    this.#calls.clear()
    this.#notices.clear()
    this.#agents.clear()
    this.#waiting.clear()
    this.#recorded.clear()
    this.#resumes.clear()
    this.#halted.clear()
    this.#stoppedAt = undefined
    this.#readAt = undefined
    this.#historyAt = undefined
    this.#placed = 0
    this.#turns = [FIRST_TURN]
    this.#launches.clear()
    this.#planUpdates.clear()
    this.#childCalls.clear()
    this.#childApplied.clear()
    this.#heard.clear()
    this.#state = noTasks()
    this.#changes = []
    this.#subagents.clear(startedAt)
    this.#changed = false
    this.publish()
  }

  planUpdate(toolUseId: string): PlanUpdate | undefined {
    return this.#planUpdates.get(toolUseId)
  }

  #plan(): readonly AgentStreamPlanEntry[] {
    return statePlan(this.#state)
  }

  #change(change: TaskChange, at: number | undefined): boolean {
    const lastOwn = this.#changes.findLastIndex(({ child }) => child === undefined)
    const floor = this.#changes[lastOwn]?.at ?? Number.NEGATIVE_INFINITY
    const when = Math.max(at ?? this.#changes.at(-1)?.at ?? floor, floor)
    const later = this.#changes.findIndex((logged, index) => index > lastOwn && logged.at > when)
    const logged: LoggedChange = { at: when, change }
    const changed = this.#log(logged, later)
    if (change.kind === "listed") this.#changes.splice(0, this.#changes.indexOf(logged))
    return changed
  }

  #childChange(
    change: TaskChange,
    at: number | undefined,
    childCall: string,
    child: string,
  ): boolean {
    if (at === undefined) return false
    this.#childApplied.add(childCall)
    const later = this.#changes.findIndex(
      (logged) =>
        logged.at > at ||
        (logged.at === at && (logged.child === undefined || logged.child > child)),
    )
    return this.#log({ at, change, child }, later)
  }

  #log(logged: LoggedChange, later: number): boolean {
    const kept = this.#changes
    let changed = true
    if (later === -1) {
      kept.push(logged)
      changed = applyTaskChange(this.#state, logged.change)
    } else {
      kept.splice(later, 0, logged)
      this.#state = noTasks()
      for (const { change } of kept) applyTaskChange(this.#state, change)
    }
    if (changed) this.#changed = true
    return changed
  }

  #childTasks(row: Fields): boolean {
    for (const use of claudeResponseRow(row)?.blocks ?? []) {
      const id = text(use["id"])
      const name = text(use["name"])
      if (use["type"] !== "tool_use" || id === undefined || name === undefined) continue
      if (!CHILD_TASK_TOOLS.has(name) || this.#childApplied.has(id)) continue
      const call: Call = { input: fields(use["input"]), name }
      rememberBoundedEntry(this.#childCalls, id, call, WORK_ROWS_MAX)
    }
    const content = row["type"] === "user" ? fields(row["message"])?.["content"] : undefined
    const child = text(row["agentId"]) ?? ""
    let changed = false
    for (const block of Array.isArray(content) ? content : []) {
      const result = fields(block)
      const id = text(result?.["tool_use_id"])
      const call = id === undefined ? undefined : this.#childCalls.get(id)
      if (result?.["type"] !== "tool_result" || id === undefined || call === undefined) continue
      this.#childCalls.delete(id)
      if (result["is_error"] === true) continue
      const change = childTaskChange(call, result)
      if (change === undefined) continue
      changed = this.#childChange(change, timeOf(row["timestamp"]), id, child) || changed
    }
    return changed
  }

  #mark(changed: boolean): void {
    if (changed) this.#changed = true
  }

  #childAgents(row: Fields): void {
    const at = timeOf(row["timestamp"])
    if (row["type"] === "assistant") this.#assistant(row, at, true)
    const content = row["type"] === "user" ? fields(row["message"])?.["content"] : undefined
    if (fields(row["origin"])?.["kind"] === "task-notification") {
      this.#notified(promptText(content) ?? "", at)
    }
    for (const block of Array.isArray(content) ? content : []) {
      const result = fields(block)
      const id = text(result?.["tool_use_id"])
      const call = id === undefined ? undefined : this.#calls.get(id)
      if (result?.["type"] !== "tool_result" || id === undefined || call === undefined) continue
      this.#calls.delete(id)
      const texts = rowTexts(result["content"]).join("\n")
      if (call.name === "SendMessage") {
        const resumed = this.#agents.get(resumedAgent(texts) ?? "")
        if (resumed !== undefined) rememberBoundedEntry(this.#resumes, id, resumed, WORK_ROWS_MAX)
        if (resumed !== undefined) this.#hear(resumed, at, { resume: true })
        continue
      }
      const agentId = AGENT_TASK.exec(texts)?.[1]
      const failed = result["is_error"] === true ? "failed" : "answered"
      this.#hear(id, at, {
        answer: text(row["toolDenialKind"]) !== undefined ? "denied" : failed,
        outcome: call.input?.["run_in_background"] === true ? { agentId } : { status: "completed" },
      })
    }
  }

  #hear(id: string, at: number | undefined, heard: Omit<Heard, "at">): void {
    if (at === undefined) return
    const all = [...(this.#heard.get(id) ?? []), { ...heard, at }]
    rememberBoundedEntry(this.#heard, id, all.slice(-WORK_ROWS_MAX), WORK_ROWS_MAX)
    this.#rebuild(id)
  }

  #rebuild(id: string): void {
    const uses = [...this.#resumes].flatMap(([use, resumed]) => (resumed === id ? [use] : []))
    const heard = [id, ...uses].flatMap((key) => this.#heard.get(key) ?? [])
    const launch = heard.find((step) => step.launch !== undefined)
    const start = launch?.launch
    if (launch === undefined || start === undefined) return
    const shown = () => this.#subagents.list().find((row) => row.id === id)
    const before = JSON.stringify(this.#subagents.list())
    const changed = this.#changed
    this.#subagents.forget(id)
    this.#halted.delete(id)
    const told = new Set<string>()
    let taken: Taken | undefined
    const turns = this.#turns.filter(({ at }) => at > launch.at)
    for (const step of [...heard, ...turns].sort((a, b) => a.at - b.at)) {
      const was = shown()
      const state = was?.state
      if ("ending" in step) {
        if (step.start && taken !== undefined && this.#endingOf(taken, step.at) < step.ending) {
          this.#subagents.forget(id)
          taken = undefined
        }
        if (!step.killed || state !== "running") continue
        rememberBounded(this.#halted, id, WORK_ROWS_MAX)
        this.#subagents.end(id, "incomplete", step.at)
        taken = { at: step.at, queued: false }
        continue
      }
      const record = { at: step.at }
      if (step.resume) this.#halted.delete(id)
      if (
        (step.launch !== undefined || step.resume) &&
        !this.#subagents.start(id, { ...start, ...record }, record)
      )
        this.#subagents.run(id, step.at, record)
      if (step.answer !== undefined) this.#agentAnswered(id, step.answer, step.outcome, step.at)
      const notice = step.notice
      const news = notice?.element === undefined ? notice?.queued : !told.has(notice.element)
      if (notice !== undefined && news) {
        if (notice.element !== undefined) told.add(notice.element)
        this.#noticeEnd(id, step.at, notice)
      }
      const now = shown()
      if (now?.state === "running") taken = undefined
      else if (notice !== undefined && this.#subagents.ended(id))
        taken = { at: step.at, queued: notice.queued }
      else if (now?.state !== state || now?.endedAt !== was?.endedAt)
        taken = { at: step.at, queued: false }
    }
    if (taken !== undefined)
      this.#subagents.endsIn(id, this.#endingOf(taken, Number.POSITIVE_INFINITY))
    this.#changed = changed || JSON.stringify(this.#subagents.list()) !== before
  }

  #endingOf({ at, queued }: Taken, now: number): number {
    const history = this.#historyAt
    if (queued && (history === undefined || at > history || now <= history))
      return Number.POSITIVE_INFINITY
    const from = queued ? (history ?? at) : at
    return this.#turns.findLast((turn) => turn.at <= from)?.ending ?? Number.NEGATIVE_INFINITY
  }

  #turned(at: number | undefined, start: boolean, killed = false): void {
    if (at === undefined) return
    this.#turns.push({ at, ending: this.#subagents.endingTurn(), killed, start })
    if (this.#turns.length > WORK_ROWS_MAX) this.#turns.shift()
    for (const [id, heard] of this.#heard)
      if (heard.some((step) => step.at > at)) this.#rebuild(this.#resumes.get(id) ?? id)
  }

  #assistant(row: Fields, at: number | undefined, child = false): void {
    for (const use of claudeResponseRow(row)?.blocks ?? []) {
      if (use["type"] !== "tool_use") continue
      const id = text(use["id"])
      const name = text(use["name"])
      if (id === undefined || name === undefined || !WATCHED_TOOLS.has(name)) continue
      const input = fields(use["input"])
      const launch = name === "Agent" || (name === "Task" && typeof input?.["prompt"] === "string")
      if (child && !launch && name !== "SendMessage") continue
      rememberBoundedEntry(this.#calls, id, { input, name }, WORK_ROWS_MAX)
      if (!launch) continue
      const agent = text(input?.["subagent_type"])
      const title = text(input?.["description"]) ?? text(input?.["name"]) ?? agent ?? id
      rememberBoundedEntry(this.#launches, id, { agent, title }, WORK_ROWS_MAX)
      if (child) {
        this.#placed += 1
        this.#hear(id, at, { launch: { agent, place: this.#placed, title } })
      } else this.#mark(this.#subagents.start(id, { agent, at, title }, { at }))
      for (const [agentId, useId] of this.#waiting) {
        if (useId === id && !this.#agents.has(agentId)) {
          this.#waiting.delete(agentId)
          rememberBoundedEntry(this.#agents, agentId, id, WORK_ROWS_MAX)
          this.#mark(true)
        }
      }
    }
  }

  #user(row: Fields, at: number | undefined): void {
    const content = fields(row["message"])?.["content"]
    const results = Array.isArray(content)
      ? content.flatMap((block) => {
          const part = fields(block)
          return part?.["type"] === "tool_result" ? [part] : []
        })
      : []
    if (results.length > 0) {
      const outcome = results.length === 1 ? fields(row["toolUseResult"]) : undefined
      const denied = results.length === 1 && text(row["toolDenialKind"]) !== undefined
      for (const result of results) this.#result(result, outcome, denied, at)
      return
    }
    if (row["isMeta"] === true || row["isCompactSummary"] === true) return
    const prompt = promptText(content)
    if (prompt === undefined) return
    if (INTERRUPTION.test(prompt.trim())) {
      this.#subagents.turnEnded()
      this.#turned(at, false)
      return
    }
    if (row["turnOrigin"] === undefined && prompt.trimStart().startsWith(COMMAND_OPEN)) return
    this.#subagents.turnEnded()
    this.#turned(at, true)
    this.#notified(prompt, at)
    this.#mark(this.#subagents.turnStarted())
    this.#change({ kind: "turn" }, at)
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
    switch (call.name) {
      case "TaskCreate":
      case "TaskUpdate": {
        const before = taskPlan(this.#state.tasks)
        if (call.name === "TaskCreate") this.#created(outcome, at)
        else this.#updated(call.input, outcome, at)
        const update = { after: taskPlan(this.#state.tasks), before }
        rememberBoundedEntry(this.#planUpdates, id, update, WORK_ROWS_MAX)
        break
      }
      case "TaskList":
        this.#listed(outcome, at)
        break
      case "TaskStop":
        this.#stopped(call.input, outcome, at)
        break
      case "TodoWrite":
        this.#wrote(outcome, at)
        break
      case "SendMessage":
        this.#resumed(id, outcome, at)
        break
    }
  }

  #agentAnswered(
    id: string,
    answer: "answered" | "denied" | "failed",
    outcome: Fields | undefined,
    at: number | undefined,
  ): void {
    if (answer !== "answered") {
      this.#mark(
        this.#subagents.end(id, answer === "denied" ? "incomplete" : "failed", at, {}, { at }),
      )
      return
    }
    const agentId = text(outcome?.["agentId"]) ?? text(outcome?.["taskId"])
    if (agentId !== undefined) rememberBoundedEntry(this.#agents, agentId, id, WORK_ROWS_MAX)
    if (outcome?.["status"] !== "completed") return
    this.#mark(
      this.#subagents.end(
        id,
        "completed",
        at,
        {
          agent: text(outcome["agentType"]),
          toolCount: count(outcome["totalToolUseCount"]),
        },
        { at },
      ),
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
      if (state === undefined) continue
      const element = notification.split(NOTIFICATION_CLOSE, 1)[0] ?? notification
      const notice = createHash("sha256").update(element).digest("base64")
      const told = { queued, state, toolCount: notifiedToolCount(notification) }
      if (id === undefined || this.#heard.get(id)?.some((step) => step.launch !== undefined)) {
        const key = id ?? named
        const heard = { ...told, element: named === undefined ? undefined : notice }
        if (key !== undefined) this.#hear(key, at, { notice: heard })
        continue
      }
      if (!this.#subagents.has(id)) continue
      const news = named === undefined ? queued : !this.#notices.has(notice)
      if (news) {
        if (named !== undefined) rememberBounded(this.#notices, notice, WORK_ROWS_MAX)
        this.#noticeEnd(id, at, told)
      }
      if (queued) this.#subagents.queued(id)
      else this.#subagents.delivered(id)
    }
  }

  #noticeEnd(id: string, at: number | undefined, { state, toolCount }: Notice): void {
    if (state === "incomplete") rememberBounded(this.#halted, id, WORK_ROWS_MAX)
    const record = state === "incomplete" ? undefined : { at }
    this.#mark(this.#subagents.end(id, state, at, { toolCount }, record))
  }

  #stopped(input: Fields | undefined, outcome: Fields | undefined, at: number | undefined): void {
    const taskId =
      text(outcome?.["task_id"]) ?? text(input?.["task_id"]) ?? text(input?.["shell_id"])
    const id = taskId === undefined ? undefined : this.#agents.get(taskId)
    if (id === undefined) return
    rememberBounded(this.#halted, id, WORK_ROWS_MAX)
    if (!this.#subagents.ended(id)) this.#mark(this.#subagents.end(id, "incomplete", at))
  }

  #resumed(useId: string, outcome: Fields | undefined, at: number | undefined): void {
    if (outcome?.["success"] !== true) return
    const agentId = text(outcome["resumedAgentId"])
    const id = agentId === undefined ? undefined : this.#agents.get(agentId)
    const launch = id === undefined ? undefined : this.#launches.get(id)
    if (id === undefined || launch === undefined) return
    rememberBoundedEntry(this.#resumes, useId, id, WORK_ROWS_MAX)
    this.#halted.delete(id)
    const record = { at }
    this.#mark(
      this.#subagents.start(id, { ...launch, at }, record) || this.#subagents.run(id, at, record),
    )
  }

  #created(outcome: Fields | undefined, at: number | undefined): void {
    const task = fields(outcome?.["task"])
    const id = text(task?.["id"])
    const subject = text(task?.["subject"])
    if (id !== undefined && subject !== undefined)
      this.#change({ id, kind: "created", subject }, at)
  }

  #updated(input: Fields | undefined, outcome: Fields | undefined, at: number | undefined): void {
    if (outcome?.["success"] !== true) return
    const id = text(input?.["taskId"]) ?? text(outcome["taskId"])
    if (id !== undefined) this.#change({ id, input, kind: "updated" }, at)
  }

  #listed(outcome: Fields | undefined, at: number | undefined): void {
    const listed = taskList(outcome?.["tasks"])
    if (listed !== undefined) this.#change({ kind: "listed", tasks: listed }, at)
  }

  #wrote(outcome: Fields | undefined, at: number | undefined): void {
    const todos = todoList(outcome?.["newTodos"])
    if (todos !== undefined) this.#change({ kind: "wrote", todos }, at)
  }
}
