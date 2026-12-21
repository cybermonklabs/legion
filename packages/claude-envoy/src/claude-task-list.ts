// The one to-do list of a Claude Code session: its task tools' updates, the session's and each
// subagent's, folded in the order Claude Code applied them, and the list Claude Code keeps itself.
import { readdir, readFile } from "node:fs/promises"
import { join } from "node:path"
import {
  type AgentStreamPlan,
  type AgentStreamPlanEntry,
  capAgentStreamPlan,
} from "@legion/contracts"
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

/** The session's list as its task tools' updates make it, each update at the time of its result's
 *  row, in the order Claude Code applied them. */
export class ClaudeTaskList {
  #events: TaskEvent[] = []
  #added = 0

  /** Takes one update, at `at` (undefined: after every update so far). */
  add(at: number | undefined, toolCallId: string, change: ClaudeTaskChange): void {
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

  #fold(count: number): AgentStreamPlanEntry[] {
    const entries = new Map<string, AgentStreamPlanEntry>()
    for (const { change } of this.#events.slice(0, count)) {
      if (change.kind === "replace") {
        entries.clear()
        change.entries.forEach((entry, index) => {
          entries.set(entry.id ?? `#${index}`, entry)
        })
      } else if (change.kind === "create") {
        entries.set(
          change.id,
          planEntry({
            activeForm: change.activeForm,
            content: change.content,
            id: change.id,
            status: "pending",
          }),
        )
      } else {
        const entry = entries.get(change.id)
        if (entry === undefined) continue
        if (change.status === "deleted") {
          entries.delete(change.id)
          continue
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
    }
    return [...entries.values()]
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
