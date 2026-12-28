import {
  type AgentStreamPlanEntry,
  type AgentStreamSubagent,
  type AgentStreamSubagentState,
  agentStreamSubagentEnded,
} from "@legion/contracts"

export const WORK_ROWS_MAX = 256

export interface WorkDeps {
  readonly startedAt: number
  readonly publish: (
    plan: readonly AgentStreamPlanEntry[],
    subagents: readonly AgentStreamSubagent[],
  ) => void
}

export type Fields = Readonly<Record<string, unknown>>

export function fields(value: unknown): Fields | undefined {
  return value !== null && typeof value === "object" && !Array.isArray(value)
    ? (value as Fields)
    : undefined
}

export function text(value: unknown): string | undefined {
  return typeof value === "string" && value.trim() !== "" ? value : undefined
}

export function timeOf(value: unknown): number | undefined {
  if (typeof value === "number") return Number.isFinite(value) ? value : undefined
  if (typeof value !== "string") return undefined
  const time = Date.parse(value)
  return Number.isNaN(time) ? undefined : time
}

export function firstLine(value: unknown): string | undefined {
  return text(text(value)?.trim().split("\n", 1)[0])
}

export function planFinished(plan: readonly AgentStreamPlanEntry[]): boolean {
  return (
    plan.length > 0 &&
    plan.every(({ status }) => status === "completed" || status === "abandoned")
  )
}

export interface SubagentStart {
  readonly title: string
  readonly agent?: string | undefined
  readonly at: number | undefined
}

export interface SubagentEnd {
  readonly agent?: string | undefined
  readonly toolCount?: number | undefined
}

export class Subagents {
  readonly #startedAt: number
  readonly #rows = new Map<string, AgentStreamSubagent>()

  constructor(startedAt: number) {
    this.#startedAt = startedAt
  }

  list(): AgentStreamSubagent[] {
    return [...this.#rows.values()]
  }

  has(id: string): boolean {
    return this.#rows.has(id)
  }

  ended(id: string): boolean {
    const row = this.#rows.get(id)
    return row !== undefined && agentStreamSubagentEnded(row)
  }

  clear(): void {
    this.#rows.clear()
  }

  start(id: string, { agent, at, title }: SubagentStart): boolean {
    if (this.#rows.has(id)) return false
    this.#rows.set(id, {
      id,
      title,
      state: this.#live(at) ? "running" : "incomplete",
      ...(agent !== undefined && { agent }),
      ...(at !== undefined && { startedAt: at }),
    })
    this.#bound()
    return true
  }

  run(id: string, at: number | undefined): boolean {
    const row = this.#rows.get(id)
    if (row === undefined || row.state === "running" || !this.#live(at)) return false
    const { endedAt: _endedAt, ...rest } = row
    this.#rows.set(id, { ...rest, state: "running" })
    return true
  }

  end(
    id: string,
    state: AgentStreamSubagentState,
    at: number | undefined,
    detail: SubagentEnd = {},
  ): boolean {
    const row = this.#rows.get(id)
    if (row === undefined) return false
    const kept = agentStreamSubagentEnded(row) && row.state === state ? row.endedAt : at
    const { endedAt: _endedAt, ...rest } = row
    const next: AgentStreamSubagent = {
      ...rest,
      state,
      ...(kept !== undefined && { endedAt: kept }),
      ...(detail.agent !== undefined && { agent: detail.agent }),
      ...(detail.toolCount !== undefined && { toolCount: detail.toolCount }),
    }
    if (JSON.stringify(next) === JSON.stringify(row)) return false
    this.#rows.set(id, next)
    return true
  }

  #live(at: number | undefined): boolean {
    return at !== undefined && at >= this.#startedAt
  }

  #bound(): void {
    while (this.#rows.size > WORK_ROWS_MAX) {
      const oldest =
        [...this.#rows.values()].find(agentStreamSubagentEnded) ?? this.#rows.values().next().value
      if (oldest === undefined) return
      this.#rows.delete(oldest.id)
    }
  }
}
