import { createHash } from "node:crypto"
import {
  AGENT_STREAM_WORK_LIMITS,
  type AgentStreamPlanEntry,
  type AgentStreamSubagent,
  type AgentStreamSubagentState,
  readAgentStreamToolEnd,
} from "@legion/contracts"
import { activeSubagentsFirst } from "@legion/pi-shared/agent-stream"
import type { AgentStreamWorkEnd } from "@legion/pi-shared/agent-stream-tools"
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
import { claudeResponseRow, taskNotificationText } from "./claude-transcript-events"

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
  ["stopped", "incomplete"],
])

const NOTIFICATION_CLOSE = "</task-notification>"
const NOTIFICATION = /<task-notification>([\s\S]*?)(?:<\/task-notification>|$)/g
const QUEUED_HEAD =
  /^<task-notification>(?:\n<task-id>[^<\n]+<\/task-id>)*(?:\n<tool-use-id>[^<\n]+<\/tool-use-id>)?(?:\n<task-type>[^<\n]+<\/task-type>)?(?:\n<output-file>[^<\n]+<\/output-file>)?\n<status>[^<\n]+<\/status>/
const ELEMENT_OPEN = /\n<([\w-]+)>/y
const NOTIFIED_TOOL_USE = /^<tool-use-id>([^<\n]+)<\/tool-use-id>$/m
const NOTIFIED_TASK = /^<task-id>([^<\n]+)<\/task-id>$/gm
const NOTIFIED_STATUS = /^<status>([^<\n]+)<\/status>$/m
const NOTIFIED_TOOL_USES = /<tool_uses>(\d+)<\/tool_uses>/g
const AGENT_TASK = /^agentId: ([\w-]{1,128})/m
const RESUMED = /^\{(?=.*"success":true)(?=.*"resumedAgentId":"([\w-]{1,128})")/
const INTERRUPTION = /^\[Request interrupted by user[^\]\n]*\]$/
const CLOSED_BY_CLAUDE =
  /^(\[(Request interrupted|Tool call (interrupted|did not complete|skipped|not completed|result not in this copy))|The user doesn't want to take this action right now)/
const SYNTHETIC_MODEL = "<synthetic>"
const COMMAND_OPEN = "<command-name>"

function isOneNotice(content: string): boolean {
  const last = content.length - NOTIFICATION_CLOSE.length
  if (content.indexOf(NOTIFICATION_CLOSE) !== last) return false
  let at = QUEUED_HEAD.exec(content)?.[0].length ?? -1
  while (at !== -1 && at !== last - 1) {
    ELEMENT_OPEN.lastIndex = at
    const close = `</${ELEMENT_OPEN.exec(content)?.[1] ?? ""}>`
    const closes = content.indexOf(`${close}\n`, at)
    at = closes === -1 ? -1 : closes + close.length
  }
  return at !== -1 && content[at] === "\n"
}

function taskStatus(value: unknown): TaskStatus | undefined {
  return TASK_STATUSES.find((status) => status === value)
}

function count(value: unknown): number | undefined {
  return Number.isSafeInteger(value) && (value as number) >= 0 ? (value as number) : undefined
}

function ids(value: unknown): string[] {
  return Array.isArray(value) ? value.filter((id): id is string => text(id) !== undefined) : []
}

interface Notice {
  readonly digest: string
  readonly status: string
  readonly tasks: readonly string[]
  readonly toolCount: number | undefined
  readonly toolUse: string | undefined
}

interface AwayNotice {
  readonly at: number
  readonly notice: Notice
  readonly queued: boolean
}

function notices(prompt: string): Notice[] {
  return [...prompt.matchAll(NOTIFICATION)].map(([, element = ""]) => {
    const status = NOTIFIED_STATUS.exec(element)
    const head = element.slice(0, status?.index ?? 0)
    const toolUses = [...element.matchAll(NOTIFIED_TOOL_USES)].at(-1)?.[1]
    return {
      digest: createHash("sha256").update(element).digest("base64"),
      status: status?.[1]?.trim() ?? "",
      tasks: [...head.matchAll(NOTIFIED_TASK)].flatMap((match) => match[1]?.trim() ?? []),
      toolCount: toolUses === undefined ? undefined : count(Number(toolUses)),
      toolUse: NOTIFIED_TOOL_USE.exec(head)?.[1]?.trim(),
    }
  })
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

interface Nested extends SubagentStart {
  readonly at: number
  readonly background: boolean
  readonly parent: string
}

interface Fact {
  readonly at: number
  readonly state: AgentStreamSubagentState
  readonly toolCount?: number | undefined
  readonly kind?: "kill" | "own"
  readonly id?: string
}

function keptLatest<T>(kept: Map<string, T>, key: string, value: T, older: Order<T>): void {
  kept.set(key, value)
  if (kept.size > WORK_ROWS_MAX) kept.delete([...kept].sort(older)[0]?.[0] ?? key)
}

type Order<T> = (a: [string, T], b: [string, T]) => number
const launchedFirst: Order<Nested> = ([a, x], [b, y]) => x.at - y.at || a.localeCompare(b)

function earlier(a: Fact, b: Fact): number {
  const rank = ({ kind, state }: Fact) => (kind === "kill" ? 2 : state === "running" ? 0 : 1)
  return a.at - b.at || rank(a) - rank(b) || JSON.stringify(a).localeCompare(JSON.stringify(b))
}

function folded(facts: Fact[], startedAt: number) {
  let state: AgentStreamSubagentState = "incomplete"
  let endedAt = Number.NEGATIVE_INFINITY
  let ran = Number.NEGATIVE_INFINITY
  let latest = Number.NEGATIVE_INFINITY
  let toolCount: number | undefined
  const applied = new Set<string | undefined>()
  for (const fact of facts.sort(earlier)) {
    if (fact.id !== undefined && applied.has(fact.id)) continue
    applied.add(fact.id)
    const killed =
      fact.kind === "kill" && state === "running" && !(ran < startedAt && startedAt <= fact.at)
    if (fact.kind !== "kill" || killed) latest = Math.max(latest, fact.at)
    if (fact.kind === "kill" ? !killed : fact.kind === "own" && state === "incomplete") continue
    if (fact.state === "running") ran = fact.at
    else if (fact.state !== state) endedAt = fact.at
    state = fact.state
    toolCount = fact.toolCount ?? toolCount
  }
  const lapsed = state === "running" && ran < startedAt
  return {
    latest,
    state: lapsed ? "incomplete" : state,
    ...(lapsed
      ? { endedAt: startedAt }
      : state !== "running" && Number.isFinite(endedAt) && { endedAt }),
    ...(toolCount !== undefined && { toolCount }),
  }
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
  readonly ended?: (ends: readonly AgentStreamWorkEnd[]) => void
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
  #stoppedAt: number | undefined
  #state = noTasks()
  #changes: LoggedChange[] = []
  #changed = false
  readonly #nested = new Map<string, Nested>()
  readonly #nestedRecorded = new Set<string>()
  readonly #childSends = new Set<string>()
  readonly #named = new Map<string, string>()
  readonly #facts = new Map<string, Map<string, Fact>>()
  readonly #kills = new Map<string, number>()
  readonly #away = new Map<string, readonly AwayNotice[]>()
  #startedAt: number
  #shown = ""
  #batch = 0
  #following: string[] = []

  constructor(deps: ClaudeWorkDeps) {
    this.#deps = deps
    this.#startedAt = deps.startedAt
    this.#subagents = new Subagents(deps.startedAt)
  }

  get startedAt(): number {
    return this.#startedAt
  }

  row(raw: Fields): void {
    const row = fields(raw)
    if (row === undefined || isSubagentRow(row)) return
    const at = timeOf(row["timestamp"])
    switch (row["type"]) {
      case "assistant":
        this.#assistant(row, at)
        break
      case "user":
        this.#user(row, at)
        break
      case "attachment":
        this.#notified(notices(taskNotificationText(row, false) ?? ""), at)
        break
      case "system":
        if (row["subtype"] === "agents_killed" && at !== undefined) {
          this.#subagents.turnEnded()
          for (const { id, state } of this.#subagents.list()) {
            if (state === "running") rememberBounded(this.#halted, id, WORK_ROWS_MAX)
          }
          this.#stoppedAt = at
          keptLatest(this.#kills, String(at), at, ([, a], [, b]) => a - b)
          this.#mark(this.#subagents.stop(at))
        }
        break
      case "queue-operation": {
        const content = text(row["content"])?.trim() ?? ""
        const queued = row["operation"] === "enqueue"
        if (!queued && row["operation"] !== "remove") break
        if (isOneNotice(content)) this.#notified(notices(content), at, queued)
        break
      }
    }
    if (!this.#changed && !this.#moved()) return
    this.#changed = false
    this.publish()
  }

  publish(): void {
    const rows = this.#subagentRows()
    this.#shown = JSON.stringify(rows)
    this.#deps.publish(this.#plan(), rows)
  }

  #subagentRows(): AgentStreamSubagent[] {
    const own = this.#subagents.list()
    const nested = this.#nestedView(own).rows
    const rows: AgentStreamSubagent[] = []
    for (const row of own) {
      const at = row.startedAt
      while (at !== undefined && (nested[0]?.startedAt ?? Number.POSITIVE_INFINITY) <= at)
        rows.push(...nested.splice(0, 1))
      const lapsed =
        row.state === "incomplete" &&
        row.endedAt === undefined &&
        (at ?? this.#startedAt) < this.#startedAt
      rows.push({ ...row, ...(lapsed && { endedAt: this.#startedAt }), toolCallId: row.id })
    }
    rows.push(...nested)
    const mint = this.#deps.transcriptCursor
    if (mint === undefined) return rows
    const named = new Map<string, string>()
    for (const [agentId, id] of this.#agents) {
      if (this.#recorded.has(agentId) || this.#nestedRecorded.has(agentId)) named.set(id, agentId)
    }
    for (const [id, agentId] of this.#named)
      if (this.#nested.has(id) && this.#nestedRecorded.has(agentId)) named.set(id, agentId)
    return rows.map((row) => {
      const agentId = named.get(row.id)
      const cursor = agentId === undefined ? undefined : mint(agentId)
      return cursor === undefined ? row : { ...row, transcriptCursor: cursor }
    })
  }

  historyRead(): void {
    this.#subagents.historyRead()
  }

  followed(): string[] {
    const own = this.#subagents.list()
    const listed = new Set(own.map(({ id }) => id))
    const ids = [...this.#agents].flatMap(([agentId, id]) => (listed.has(id) ? [agentId] : []))
    if (this.#batch === 0) this.#following = this.#nestedView(own).follow
    return [...ids, ...this.#following]
  }

  batch(): () => void {
    this.#batch += 1
    return () => {
      this.#batch -= 1
      if (this.#moved()) this.publish()
    }
  }

  linkChild(agentId: string, toolUseId: string): boolean {
    this.#named.set(toolUseId, agentId)
    if (this.#agents.has(agentId)) return false
    if (!this.#subagents.has(toolUseId)) {
      rememberBoundedEntry(this.#waiting, agentId, toolUseId, WORK_ROWS_MAX)
      if (!this.#moved()) return false
      this.publish()
      return true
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
    this.#childFacts(agentId, row)
    if (row["agentId"] === agentId && id === undefined) this.#nestedRecorded.add(agentId)
    if (row["agentId"] === agentId && id !== undefined && !this.#recorded.has(agentId)) {
      rememberBounded(this.#recorded, agentId, WORK_ROWS_MAX)
      changed = true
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
    if (changed || this.#moved()) this.publish()
  }

  childTasks(raw: Fields): void {
    const row = fields(raw)
    if (row !== undefined && this.#childTasks(row)) this.publish()
  }

  stop(at: number): void {
    keptLatest(this.#kills, String(at), at, ([, a], [, b]) => a - b)
    if (this.#subagents.stop(at) || this.#moved()) this.publish()
  }

  reset(startedAt?: number): void {
    this.#startedAt = startedAt ?? this.#startedAt
    this.#following = []
    for (const kept of [this.#nested, this.#named, this.#facts, this.#kills]) kept.clear()
    for (const kept of [this.#nestedRecorded, this.#childSends]) kept.clear()
    this.#calls.clear()
    this.#notices.clear()
    this.#agents.clear()
    this.#waiting.clear()
    this.#recorded.clear()
    this.#resumes.clear()
    this.#halted.clear()
    this.#stoppedAt = undefined
    this.#launches.clear()
    this.#planUpdates.clear()
    this.#childCalls.clear()
    this.#childApplied.clear()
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

  #childFacts(agentId: string, row: Fields): void {
    const at = timeOf(row["timestamp"])
    if (at === undefined) return
    if (childRuns(row)) this.#fact(agentId, `own ${at}`, { at, kind: "own", state: "running" })
    for (const use of claudeResponseRow(row)?.blocks ?? []) {
      const id = text(use["id"])
      const input = fields(use["input"])
      const name = use["type"] === "tool_use" ? text(use["name"]) : undefined
      if (id !== undefined && name === "SendMessage") this.#childSends.add(id)
      const launched =
        name === "Agent" || (name === "Task" && typeof input?.["prompt"] === "string")
      if (id === undefined || !launched) continue
      const agent = text(input?.["subagent_type"])
      const title = text(input?.["description"]) ?? text(input?.["name"]) ?? agent ?? id
      const launch = { agent, at, background: input?.["run_in_background"] === true, title }
      keptLatest(this.#nested, id, { ...launch, parent: agentId }, launchedFirst)
    }
    const content = row["type"] === "user" ? fields(row["message"])?.["content"] : undefined
    this.#told(notices(taskNotificationText(row, true) ?? ""), at)
    for (const block of Array.isArray(content) ? content : []) {
      const result = fields(block)
      const id = text(result?.["tool_use_id"])
      if (result?.["type"] !== "tool_result" || id === undefined) continue
      const launch = this.#nested.get(id)
      const sent = this.#childSends.delete(id)
      if (launch === undefined && !sent) continue
      const words = rowTexts(result["content"]).join("\n")
      const named = (sent ? RESUMED : AGENT_TASK).exec(words)?.[1]
      if (named !== undefined) this.#named.set(id, named)
      if (sent && named !== undefined) this.#fact(id, "resume", { at, state: "running" })
      const failed = result["is_error"] === true ? "failed" : "completed"
      const state = text(row["toolDenialKind"]) === undefined ? failed : "incomplete"
      if (launch !== undefined && !(launch.background && state === "completed"))
        this.#fact(id, "result", { at, state })
    }
  }

  #told(found: readonly Notice[], at: number | undefined): void {
    for (const { digest, status, tasks, toolCount, toolUse } of found) {
      const [task] = tasks
      if (toolUse !== undefined && task !== undefined) this.#named.set(toolUse, task)
      const state = NOTIFIED_ENDS.get(status)
      if (state === undefined || at === undefined) continue
      const kind = status === "stopped" ? "kill" : undefined
      for (const key of toolUse === undefined ? tasks : [toolUse])
        this.#fact(key, digest, { at, state, toolCount, ...(kind && { kind }) })
    }
  }

  #fact(key: string, id: string, fact: Fact): void {
    const facts = this.#facts.get(key) ?? new Map<string, Fact>()
    keptLatest(facts, `${id} ${fact.at}`, { ...fact, id }, ([, a], [, b]) => earlier(a, b))
    this.#facts.set(key, facts)
  }

  #moved(): boolean {
    if (this.#batch > 0 || this.#nested.size === 0) return false
    return JSON.stringify(this.#subagentRows()) !== this.#shown
  }

  #nestedView(own: readonly AgentStreamSubagent[]) {
    const keys = new Map<string, string[]>()
    const nestedOf = new Map<string, string>()
    for (const [key, agentId] of this.#named) {
      keys.set(agentId, [...(keys.get(agentId) ?? [agentId]), key])
      if (this.#nested.has(key)) nestedOf.set(agentId, key)
    }
    const kills = [...this.#kills.values()].map(
      (at): Fact => ({ at, kind: "kill", state: "incomplete" }),
    )
    const shown = new Map<string, AgentStreamSubagent | undefined>()
    const above = new Map<string, string>()
    const follow: string[] = []
    const show = (id: string, launch: Nested): AgentStreamSubagent | undefined => {
      if (shown.has(id)) return shown.get(id)
      shown.set(id, undefined)
      const parentId = this.#agents.get(launch.parent) ?? nestedOf.get(launch.parent) ?? ""
      const nestedParent = this.#nested.get(parentId)
      const parent =
        own.find((row) => row.id === parentId) ?? (nestedParent && show(parentId, nestedParent))
      const agentId = this.#named.get(id) ?? ""
      if (parent === undefined) return undefined
      if (agentId !== "") follow.push(agentId)
      const facts = (keys.get(agentId) ?? [id]).flatMap((key) => [
        ...(this.#facts.get(key)?.values() ?? []),
      ])
      const started: Fact = { at: launch.at, state: "running" }
      const { latest, ...row } = folded([started, ...facts, ...kills], this.#startedAt)
      if (latest < (parent.startedAt ?? Number.NEGATIVE_INFINITY)) return undefined
      const { agent, at, title } = launch
      const listed = { id, title, ...(agent && { agent }), startedAt: at, ...row, toolCallId: id }
      shown.set(id, listed)
      above.set(id, parentId)
      return listed
    }
    const rows = [...this.#nested]
      .sort(launchedFirst)
      .flatMap(([id, launch]) => show(id, launch) ?? [])
    const room = AGENT_STREAM_WORK_LIMITS.subagents - own.length
    const kept = new Set<string>()
    for (const row of activeSubagentsFirst(rows)) {
      const path: string[] = []
      for (let id = row.id; above.has(id) && !kept.has(id); id = above.get(id) ?? "") path.push(id)
      if (kept.size + path.length <= room) for (const id of path) kept.add(id)
    }
    return { follow, rows: rows.filter(({ id }) => kept.has(id)) }
  }

  #assistant(row: Fields, at: number | undefined): void {
    for (const use of claudeResponseRow(row)?.blocks ?? []) {
      if (use["type"] !== "tool_use") continue
      const id = text(use["id"])
      const name = text(use["name"])
      if (id === undefined || name === undefined || !WATCHED_TOOLS.has(name)) continue
      const input = fields(use["input"])
      rememberBoundedEntry(this.#calls, id, { input, name }, WORK_ROWS_MAX)
      if (name !== "Agent" && (name !== "Task" || typeof input?.["prompt"] !== "string")) continue
      const agent = text(input?.["subagent_type"])
      const title = text(input?.["description"]) ?? text(input?.["name"]) ?? agent ?? id
      rememberBoundedEntry(this.#launches, id, { agent, title }, WORK_ROWS_MAX)
      this.#mark(this.#subagents.start(id, { agent, at, title }, { at }))
      for (const told of this.#away.get(id) ?? [])
        this.#notified([told.notice], told.at, told.queued)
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
      return
    }
    if (row["turnOrigin"] === undefined && prompt.trimStart().startsWith(COMMAND_OPEN)) return
    this.#subagents.turnEnded()
    this.#notified(notices(taskNotificationText(row, false) ?? ""), at)
    this.#mark(this.#subagents.turnStarted())
    this.#change({ kind: "turn" }, at)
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

  #notified(found: readonly Notice[], at: number | undefined, queued = false): void {
    this.#told(found, at)
    const ends = found.flatMap(({ status, tasks }) => {
      const end = readAgentStreamToolEnd(NOTIFIED_ENDS.get(status))
      return end === undefined || at === undefined
        ? []
        : tasks.map((id) => ({ at, id, status: end }))
    })
    if (ends.length > 0) this.#deps.ended?.(ends)
    for (const notice of found) {
      const { digest, status, tasks, toolCount, toolUse } = notice
      const ids =
        toolUse === undefined
          ? tasks.map((task) => this.#agents.get(task))
          : [this.#subagents.has(toolUse) ? toolUse : this.#resumes.get(toolUse)]
      for (const id of ids) {
        if (id === undefined || !this.#subagents.has(id)) {
          if (toolUse !== undefined && at !== undefined)
            this.#heardAway(toolUse, { at, notice, queued })
          continue
        }
        const stale =
          status === "stopped" &&
          !this.#subagents.list().some((row) => row.id === id && row.state === "running")
        const state = stale ? undefined : NOTIFIED_ENDS.get(status)
        if (state === undefined) continue
        const news = toolUse === undefined ? queued : !this.#notices.has(digest)
        if (news) {
          if (toolUse !== undefined) rememberBounded(this.#notices, digest, WORK_ROWS_MAX)
          if (state === "incomplete") rememberBounded(this.#halted, id, WORK_ROWS_MAX)
          const record = state === "incomplete" ? undefined : { at }
          this.#mark(this.#subagents.end(id, state, at, { toolCount }, record))
        }
        if (queued) this.#subagents.queued(id)
        else this.#subagents.delivered(id)
      }
    }
  }

  #heardAway(toolUse: string, heard: AwayNotice): void {
    const known = this.#away.get(toolUse) ?? []
    const same = ({ notice, queued }: AwayNotice) =>
      notice.digest === heard.notice.digest && queued === heard.queued
    if (!known.some(same))
      rememberBoundedEntry(this.#away, toolUse, [...known, heard], WORK_ROWS_MAX)
  }

  #stopped(input: Fields | undefined, outcome: Fields | undefined, at: number | undefined): void {
    const taskId =
      text(outcome?.["task_id"]) ?? text(input?.["task_id"]) ?? text(input?.["shell_id"])
    if (taskId !== undefined && at !== undefined)
      this.#deps.ended?.([{ at, id: taskId, status: "incomplete" }])
    const id = taskId === undefined ? undefined : this.#agents.get(taskId)
    if (id === undefined) return
    rememberBounded(this.#halted, id, WORK_ROWS_MAX)
    if (!this.#subagents.ended(id)) this.#mark(this.#subagents.end(id, "incomplete", at))
  }

  #resumed(useId: string, outcome: Fields | undefined, at: number | undefined): void {
    if (outcome?.["success"] !== true) return
    const agentId = text(outcome["resumedAgentId"])
    if (agentId !== undefined) this.#named.set(useId, agentId)
    if (at !== undefined) this.#fact(useId, "resume", { at, state: "running" })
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
