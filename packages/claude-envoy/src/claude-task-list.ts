// The one to-do list of a Claude Code session: its task tools' updates, the session's and each
// subagent's, folded in the order Claude Code applied them, and the list Claude Code keeps itself.
import { readdirSync, readFileSync } from "node:fs"
import { readdir, readFile } from "node:fs/promises"
import { join } from "node:path"
import {
  type AgentStreamPlan,
  type AgentStreamPlanEntry,
  capAgentStreamPlan,
} from "@legion/contracts"
import { rememberBounded } from "@legion/pi-shared/bounded-set"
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
}

/** The most updates the list keeps one by one; the oldest are then folded into one whole list,
 *  after which a result of theirs names no list of its own (`after`). */
const TASK_EVENTS_MAX = 1_000

/** A task id as Claude Code writes it: a string, or a number where a model wrote one. */
export function taskId(value: unknown): string | undefined {
  if (typeof value === "number" && Number.isSafeInteger(value)) return String(value)
  return stringOf(value)
}

/** The names Claude Code gives the task files of its store. */
const TASK_FILE = /^[\w-]+\.json$/

/** The task a file of Claude Code's store holds, from its `body`, or undefined for none. */
function storedTask(body: string | undefined): ClaudeStoredTask | undefined {
  let parsed: unknown
  try {
    parsed = body === undefined ? undefined : JSON.parse(body)
  } catch {
    return undefined
  }
  const task = fieldsOf(parsed)
  const id = taskId(task?.["id"])
  const { activeForm, description, status, subject } = task ?? {}
  if (id === undefined || typeof subject !== "string" || typeof status !== "string")
    return undefined
  return {
    activeForm: stringOf(activeForm),
    description: typeof description === "string" ? description : undefined,
    id,
    status,
    subject,
  }
}

/** Claude Code numbers its tasks in the order it creates them. */
function byCreation(left: ClaudeStoredTask, right: ClaudeStoredTask): number {
  const byNumber = Number(left.id) - Number(right.id)
  return Number.isNaN(byNumber) || byNumber === 0 ? left.id.localeCompare(right.id) : byNumber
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
    if (!TASK_FILE.test(name)) continue
    const task = storedTask(await readFile(join(directory, name), "utf8").catch(() => undefined))
    if (task !== undefined) tasks.push(task)
  }
  return tasks.sort(byCreation)
}

/** `readClaudeTaskStore` read before it returns, for a frame the publisher builds in one pass. */
export function readClaudeTaskStoreNow(
  configDir: string,
  sessionId: string,
): ClaudeStoredTask[] | undefined {
  if (!isNativeClaudeSessionId(sessionId)) return undefined
  const directory = join(configDir, "tasks", sessionId)
  let names: string[]
  try {
    names = readdirSync(directory)
  } catch {
    return undefined
  }
  const tasks: ClaudeStoredTask[] = []
  for (const name of names) {
    if (!TASK_FILE.test(name)) continue
    let body: string | undefined
    try {
      body = readFileSync(join(directory, name), "utf8")
    } catch {
      body = undefined
    }
    const task = storedTask(body)
    if (task !== undefined) tasks.push(task)
  }
  return tasks.sort(byCreation)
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
   *  (`preview`), in the order they were drawn, each until its row's own update is added or its
   *  row says Claude Code refused it (`refuse`). */
  #previewed: { readonly toolCallId: string; readonly change: ClaudeTaskChange }[] = []
  /** The calls whose updates Claude Code refused, which no preview draws, their newest
   *  `TASK_EVENTS_MAX`. */
  readonly #refused = new Set<string>()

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

  /** Claude Code refused the update of the call `toolCallId`, so it changed nothing: its preview
   *  goes, and the call draws none again. */
  refuse(toolCallId: string): void {
    this.#previewed = this.#previewed.filter((drawn) => drawn.toolCallId !== toolCallId)
    rememberBounded(this.#refused, toolCallId, TASK_EVENTS_MAX)
  }

  /**
   * The list right before and right after the update the call `toolCallId` makes, where its result
   * is drawn before its row is read, as a result the mod reports can be: on the list every update
   * read so far makes, and each update drawn so before it, in the order they were drawn. `draw`
   * gives the update at the call's first preview, which each later one keeps; undefined where it
   * gives none, or for a call whose update Claude Code refused. Kept until the row's own update is
   * added, which then says it.
   */
  preview(
    toolCallId: string,
    draw: () => ClaudeTaskChange | undefined,
  ): { readonly previous: AgentStreamPlan; readonly plan: AgentStreamPlan } | undefined {
    if (this.#refused.has(toolCallId)) return undefined
    let own = this.#previewed.find((drawn) => drawn.toolCallId === toolCallId)
    if (own === undefined) {
      const change = draw()
      if (change === undefined) return undefined
      own = { change, toolCallId }
      this.#previewed.push(own)
      if (this.#previewed.length > PREVIEWS_MAX) this.#previewed.shift()
    }
    const entries = this.#entries(this.#events.length)
    for (const drawn of this.#previewed) {
      if (drawn === own) break
      applyChange(entries, drawn.change)
    }
    const previous = capAgentStreamPlan([...entries.values()])
    applyChange(entries, own.change)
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

  /** The ids of the tasks the updates created, and with `previewed` also those of the creates
   *  drawn before their rows were read (`preview`). */
  createdIds(previewed = false): Set<string> {
    const ids = new Set<string>()
    const drawn = previewed ? this.#previewed : []
    for (const { change } of [...this.#events, ...drawn]) {
      if (change.kind === "create") ids.add(change.id)
    }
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
      order: last.order,
      toolCallId: "",
    }
    this.#events = [base, ...this.#events.slice(folded)]
  }
}
