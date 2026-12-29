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

export class WorkHold {
  readonly #send: WorkDeps["publish"]
  readonly #holds = new Set<object>()
  #lists: Parameters<WorkDeps["publish"]> | undefined

  constructor(send: WorkDeps["publish"]) {
    this.#send = send
  }

  readonly publish: WorkDeps["publish"] = (plan, subagents) => {
    if (this.#holds.size > 0) this.#lists = [plan, subagents]
    else this.#send(plan, subagents)
  }

  hold(): () => void {
    const read = {}
    this.#holds.add(read)
    return () => {
      if (this.#holds.delete(read) && this.#holds.size === 0) this.#flush()
    }
  }

  restart(): () => void {
    this.#holds.clear()
    return this.hold()
  }

  release(): void {
    this.#holds.clear()
    this.#flush()
  }

  #flush(): void {
    const lists = this.#lists
    this.#lists = undefined
    if (lists !== undefined) this.#send(...lists)
  }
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
    plan.length > 0 && plan.every(({ status }) => status === "completed" || status === "abandoned")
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
  #startedAt: number
  readonly #rows = new Map<string, AgentStreamSubagent>()
  readonly #endedIn = new Map<string, number>()
  #turn = 0
  #turnRunning = false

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
    return row !== undefined && agentStreamSubagentEnded(row) && row.endedAt !== undefined
  }

  clear(startedAt = this.#startedAt): void {
    this.#startedAt = startedAt
    this.#rows.clear()
    this.#endedIn.clear()
    this.#turn = 0
    this.#turnRunning = false
  }

  turnStarted(): boolean {
    this.#turn += 1
    this.#turnRunning = true
    let removed = false
    for (const [id, turn] of this.#endedIn) {
      if (turn >= this.#turn) continue
      this.#rows.delete(id)
      this.#endedIn.delete(id)
      removed = true
    }
    return removed
  }

  turnEnded(): void {
    this.#turnRunning = false
  }

  start(id: string, { agent, at, title }: SubagentStart): boolean {
    if (this.#rows.has(id)) return false
    const live = this.#live(at)
    this.#rows.set(id, {
      id,
      title,
      state: live ? "running" : "incomplete",
      ...(agent !== undefined && { agent }),
      ...(at !== undefined && { startedAt: at }),
    })
    if (!live) this.#endedNow(id)
    this.#bound()
    return true
  }

  run(id: string, at: number | undefined): boolean {
    const row = this.#rows.get(id)
    if (row === undefined || row.state === "running" || !this.#live(at)) return false
    const { endedAt: _endedAt, ...rest } = row
    this.#rows.set(id, { ...rest, state: "running" })
    this.#endedIn.delete(id)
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
    const repeated = this.ended(id) && row.state === state
    const kept = repeated ? row.endedAt : at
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
    if (!repeated) this.#endedNow(id)
    return true
  }

  queued(id: string): void {
    if (this.ended(id)) this.#endedIn.set(id, Number.POSITIVE_INFINITY)
  }

  historyRead(): void {
    for (const [id, turn] of this.#endedIn)
      if (turn === Number.POSITIVE_INFINITY) this.#endedNow(id)
  }

  delivered(id: string): void {
    if (this.ended(id)) this.#endedNow(id)
  }

  stop(at: number): boolean {
    let stopped = false
    for (const row of this.#rows.values()) {
      if (agentStreamSubagentEnded(row)) continue
      this.#rows.set(row.id, { ...row, state: "incomplete", endedAt: at })
      this.#endedNow(row.id)
      stopped = true
    }
    return stopped
  }

  #endedNow(id: string): void {
    this.#endedIn.set(id, this.#turnRunning ? this.#turn : this.#turn + 1)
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
      this.#endedIn.delete(oldest.id)
    }
  }
}
