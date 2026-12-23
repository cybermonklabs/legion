// The one to-do list of a Claude Code session: its task tools' updates, the session's and each
// subagent's, folded in the order Claude Code applied them, and the list Claude Code keeps itself.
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

/** One task as Claude Code keeps it in its store, `tasks/<sessionId>/<id>.json`. */
export interface ClaudeStoredTask {
  readonly id: string
  readonly subject: string
  readonly description: string | undefined
  readonly activeForm: string | undefined
  /** `pending`, `in_progress`, `completed` or `deleted`, as Claude Code writes it. */
  readonly status: string
}

/** What one task tool did to the list. */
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
  /** `TodoWrite`'s whole list. */
  | { readonly kind: "replace"; readonly entries: readonly AgentStreamPlanEntry[] }

interface TaskEvent {
  readonly at: number
  /** The order the event was added in, which breaks a tie of `at`. */
  readonly order: number
  readonly toolCallId: string
  readonly change: ClaudeTaskChange
  /** The whole list the oldest updates made, folded into one (`#compact`). */
  readonly folded?: true
}

/** The most updates the list keeps one by one; the oldest are then folded into one whole list,
 *  after which a result of theirs names no list of its own (`after`). */
const TASK_EVENTS_MAX = 1_000

/** A task id as Claude Code writes it: a string, or a number where a model wrote one. */
export function taskId(value: unknown): string | undefined {
  if (typeof value === "number" && Number.isSafeInteger(value)) return String(value)
  return stringOf(value)
}

/** Claude Code's store of the session's list, oldest task first, or undefined where it keeps no
 *  store for the session. */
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
  // Claude Code numbers its tasks in the order it creates them.
  return tasks.sort((left, right) => {
    const byNumber = Number(left.id) - Number(right.id)
    return Number.isNaN(byNumber) || byNumber === 0 ? left.id.localeCompare(right.id) : byNumber
  })
}

/** The store's tasks as the list a viewer pins. */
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

/** How many updates drawn from their calls' arguments before their rows were read the list keeps
 *  (`preview`); the oldest goes first. */
const PREVIEWS_MAX = 64

/** Applies one update to the list `entries`, by each entry's id. */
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

/** The session's list as its task tools' updates make it, each update at the time of its result's
 *  row, in the order Claude Code applied them. */
export class ClaudeTaskList {
  #events: TaskEvent[] = []
  #added = 0
  /** The updates whose results were drawn from their calls' arguments before their rows were read
   *  (`preview`), in the order they were drawn, each until its row's own update is added. */
  #previewed: { readonly toolCallId: string; readonly change: ClaudeTaskChange }[] = []
  /** Where each call that read the list and changed nothing read it, among the updates
   *  (`read`), its newest `TASK_EVENTS_MAX`. */
  readonly #reads = new Map<string, { readonly at: number; readonly order: number }>()

  /** Takes one update, at `at` (undefined: after every update so far). */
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

  /** Takes a read of the list by the call `toolCallId`, at `at` (undefined: after every update so
   *  far), which changed nothing. */
  read(at: number | undefined, toolCallId: string): void {
    const place = { at: at ?? this.#events.at(-1)?.at ?? 0, order: this.#added }
    this.#added += 1
    rememberBoundedEntry(this.#reads, toolCallId, place, TASK_EVENTS_MAX)
  }

  /** The list the call `toolCallId` read: the one every update dated before its read makes, an
   *  update added after the read among them (a subagent's create, whose id the task store gives
   *  later), and the updates the list folded (`#compact`) always; undefined for a call whose read
   *  it does not hold. */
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

  /**
   * The list right before and right after the update `change` the call `toolCallId` makes, where
   * its result is drawn before its row is read, as a result the mod reports can be: on the list
   * every update read so far makes, and each update drawn so before it, in the order they were
   * drawn. Kept until the row's own update is added, which then says it.
   */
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

  /** Whether the newest update is `TodoWrite`'s, whose list Claude Code keeps in no task store. */
  get written(): boolean {
    return this.#events.at(-1)?.change.kind === "replace"
  }

  /** When the newest update the list holds was made, the time of its result's row. */
  get updatedAt(): number | undefined {
    return this.#events.at(-1)?.at
  }

  /** The ids of the tasks the updates created. */
  createdIds(): Set<string> {
    const ids = new Set<string>()
    for (const { change } of this.#events) if (change.kind === "create") ids.add(change.id)
    return ids
  }

  /** The list after every update, and the call of the newest one. */
  latest(): { readonly plan: AgentStreamPlan; readonly toolCallId: string | undefined } {
    return {
      plan: capAgentStreamPlan(this.#fold(this.#events.length)),
      toolCallId: this.#events.at(-1)?.toolCallId,
    }
  }

  /** The list right before and right after the update the call `toolCallId` made, or undefined
   *  for a call that made none this list still holds. */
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

  /** The list the first `count` updates make, by each entry's id. */
  #entries(count: number): Map<string, AgentStreamPlanEntry> {
    const entries = new Map<string, AgentStreamPlanEntry>()
    for (const { change } of this.#events.slice(0, count)) applyChange(entries, change)
    return entries
  }

  #fold(count: number): AgentStreamPlanEntry[] {
    return [...this.#entries(count).values()]
  }

  /** Folds the oldest half of the updates into one whole list, at the time of the newest of them. */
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
