import { readdir, readFile } from "node:fs/promises"
import { join } from "node:path"
import {
  type AgentStreamPlan,
  type AgentStreamPlanEntry,
  capAgentStreamPlan,
} from "@legion/contracts"
import { rememberBoundedEntry } from "@legion/pi-shared/bounded-set"
import { isNativeClaudeSessionId } from "./claude-session"
import { claudePlanStatus, fieldsOf, planEntry, stringOf } from "./claude-tool-kinds"

export interface ClaudeStoredTask {
  readonly id: string
  readonly subject: string
  readonly description: string | undefined
  readonly activeForm: string | undefined
  readonly status: string
}

export type ClaudeTaskChange =
  | {
      readonly kind: "create"
      readonly id: string
      readonly content: string
      readonly activeForm: string | undefined
    }
  | {
      readonly kind: "update"
      readonly id: string
      readonly status: string | undefined
      readonly content: string | undefined
      readonly activeForm: string | undefined
    }
  | { readonly kind: "replace"; readonly entries: readonly AgentStreamPlanEntry[] }

interface TaskEvent {
  readonly at: number
  readonly order: number
  readonly toolCallId: string
  readonly change: ClaudeTaskChange
  readonly folded?: true
}

const TASK_EVENTS_MAX = 1_000

export function taskId(value: unknown): string | undefined {
  if (typeof value === "number" && Number.isSafeInteger(value)) return String(value)
  return stringOf(value)
}

export async function readClaudeTaskStore(
  configDir: string,
  sessionId: string,
): Promise<ClaudeStoredTask[] | undefined> {
  if (!isNativeClaudeSessionId(sessionId)) return undefined
  const directory = join(configDir, "tasks", sessionId)
  const names = await readdir(directory).catch(() => undefined)
  if (names === undefined) return undefined
  const tasks: ClaudeStoredTask[] = []
  for (const name of names) {
    if (!/^[\w-]+\.json$/.test(name)) continue
    const body = await readFile(join(directory, name), "utf8").catch(() => undefined)
    let parsed: unknown
    try {
      parsed = body === undefined ? undefined : JSON.parse(body)
    } catch {
      continue
    }
    const task = fieldsOf(parsed)
    const id = taskId(task?.["id"])
    const { activeForm, description, status, subject } = task ?? {}
    if (id === undefined || typeof subject !== "string" || typeof status !== "string") continue
    tasks.push({
      activeForm: stringOf(activeForm),
      description: typeof description === "string" ? description : undefined,
      id,
      status,
      subject,
    })
  }
  return tasks.sort((left, right) => {
    const byNumber = Number(left.id) - Number(right.id)
    return Number.isNaN(byNumber) || byNumber === 0 ? left.id.localeCompare(right.id) : byNumber
  })
}

export function storedPlan(tasks: readonly ClaudeStoredTask[]): AgentStreamPlan {
  return capAgentStreamPlan(
    tasks.flatMap((task) => {
      const status = claudePlanStatus(task.status)
      return status === undefined
        ? []
        : [planEntry({ activeForm: task.activeForm, content: task.subject, id: task.id, status })]
    }),
  )
}

const PREVIEWS_MAX = 64

function applyChange(entries: Map<string, AgentStreamPlanEntry>, change: ClaudeTaskChange): void {
  if (change.kind === "replace") {
    entries.clear()
    change.entries.forEach((entry, index) => {
      entries.set(entry.id ?? `#${index}`, entry)
    })
    return
  }
  if (change.kind === "create") {
    entries.set(
      change.id,
      planEntry({
        activeForm: change.activeForm,
        content: change.content,
        id: change.id,
        status: "pending",
      }),
    )
    return
  }
  const entry = entries.get(change.id)
  if (entry === undefined) return
  if (change.status === "deleted") {
    entries.delete(change.id)
    return
  }
  entries.set(
    change.id,
    planEntry({
      activeForm: change.activeForm ?? entry.activeForm,
      content: change.content ?? entry.content,
      id: change.id,
      status: claudePlanStatus(change.status) ?? entry.status,
    }),
  )
}

export class ClaudeTaskList {
  #events: TaskEvent[] = []
  #added = 0
  #previewed: { readonly toolCallId: string; readonly change: ClaudeTaskChange }[] = []
  readonly #reads = new Map<string, { readonly at: number; readonly order: number }>()

  add(at: number | undefined, toolCallId: string, change: ClaudeTaskChange): void {
    this.#previewed = this.#previewed.filter((drawn) => drawn.toolCallId !== toolCallId)
    const event: TaskEvent = {
      at: at ?? this.#events.at(-1)?.at ?? 0,
      change,
      order: this.#added,
      toolCallId,
    }
    this.#added += 1
    let index = this.#events.length
    while (index > 0 && (this.#events[index - 1]?.at ?? 0) > event.at) index -= 1
    this.#events.splice(index, 0, event)
    if (this.#events.length > TASK_EVENTS_MAX) this.#compact()
  }

  read(at: number | undefined, toolCallId: string): void {
    const place = { at: at ?? this.#events.at(-1)?.at ?? 0, order: this.#added }
    this.#added += 1
    rememberBoundedEntry(this.#reads, toolCallId, place, TASK_EVENTS_MAX)
  }

  readList(toolCallId: string): AgentStreamPlan | undefined {
    const read = this.#reads.get(toolCallId)
    if (read === undefined) return undefined
    const after = this.#events.findIndex(
      (event) =>
        event.folded !== true &&
        (event.at > read.at || (event.at === read.at && event.order > read.order)),
    )
    return capAgentStreamPlan(this.#fold(after === -1 ? this.#events.length : after))
  }

  preview(
    toolCallId: string,
    change: ClaudeTaskChange,
  ): { readonly previous: AgentStreamPlan; readonly plan: AgentStreamPlan } {
    let index = this.#previewed.findIndex((drawn) => drawn.toolCallId === toolCallId)
    if (index === -1) {
      this.#previewed.push({ change, toolCallId })
      if (this.#previewed.length > PREVIEWS_MAX) this.#previewed.shift()
      index = this.#previewed.length - 1
    }
    const entries = this.#entries(this.#events.length)
    for (const drawn of this.#previewed.slice(0, index)) applyChange(entries, drawn.change)
    const previous = capAgentStreamPlan([...entries.values()])
    applyChange(entries, change)
    return { plan: capAgentStreamPlan([...entries.values()]), previous }
  }

  get empty(): boolean {
    return this.#events.length === 0
  }

  get written(): boolean {
    return this.#events.at(-1)?.change.kind === "replace"
  }

  get updatedAt(): number | undefined {
    return this.#events.at(-1)?.at
  }

  createdIds(): Set<string> {
    const ids = new Set<string>()
    for (const { change } of this.#events) if (change.kind === "create") ids.add(change.id)
    return ids
  }

  latest(): { readonly plan: AgentStreamPlan; readonly toolCallId: string | undefined } {
    return {
      plan: capAgentStreamPlan(this.#fold(this.#events.length)),
      toolCallId: this.#events.at(-1)?.toolCallId,
    }
  }

  update(
    toolCallId: string,
  ): { readonly previous: AgentStreamPlan; readonly plan: AgentStreamPlan } | undefined {
    const index = this.#events.findLastIndex((event) => event.toolCallId === toolCallId)
    if (index === -1) return undefined
    return {
      plan: capAgentStreamPlan(this.#fold(index + 1)),
      previous: capAgentStreamPlan(this.#fold(index)),
    }
  }

  #entries(count: number): Map<string, AgentStreamPlanEntry> {
    const entries = new Map<string, AgentStreamPlanEntry>()
    for (const { change } of this.#events.slice(0, count)) applyChange(entries, change)
    return entries
  }

  #fold(count: number): AgentStreamPlanEntry[] {
    return [...this.#entries(count).values()]
  }

  #compact(): void {
    const folded = Math.floor(this.#events.length / 2)
    const last = this.#events[folded - 1]
    if (last === undefined) return
    const base: TaskEvent = {
      at: last.at,
      change: { entries: this.#fold(folded), kind: "replace" },
      folded: true,
      order: last.order,
      toolCallId: "",
    }
    this.#events = [base, ...this.#events.slice(folded)]
  }
}
