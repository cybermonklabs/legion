import {
  type AgentStreamPlanEntry,
  type AgentStreamSubagent,
  type AgentStreamSubagentState,
  agentStreamSubagentEnded,
} from "@legion/contracts"
import { rememberBoundedEntry } from "./bounded-set"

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

interface TurnBounds {
  readonly turn: number
  readonly startedAt: number | undefined
  readonly endedAt: number | undefined
}

interface Unended {
  readonly row: AgentStreamSubagent
  readonly changedAt: number | undefined
}

export class Subagents {
  #startedAt: number
  readonly #rows = new Map<string, AgentStreamSubagent>()
  readonly #endedIn = new Map<string, number>()
  readonly #changedAt = new Map<string, number>()
  readonly #unended = new Map<string, Unended>()
  #turns: TurnBounds[] = []
  #turn = 0
  #turnRunning = false

  constructor(startedAt: number) {
    this.#startedAt = startedAt
  }

  list(): AgentStreamSubagent[] {
    return [...this.#rows.values()]
  }

  unended(): string[] {
    return [...this.#unended.keys()]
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
    this.#changedAt.clear()
    this.#unended.clear()
    this.#turns = []
    this.#turn = 0
    this.#turnRunning = false
  }

  turnStarted(at?: number): boolean {
    this.#turn += 1
    this.#turnRunning = true
    this.#turns = [
      ...this.#turns.slice(1 - WORK_ROWS_MAX),
      { endedAt: undefined, startedAt: at, turn: this.#turn },
    ]
    let removed = false
    for (const [id, turn] of this.#endedIn) {
      if (turn >= this.#turn) continue
      this.#leave(id)
      removed = true
    }
    return removed
  }

  turnEnded(at?: number): void {
    this.#turnRunning = false
    const last = this.#turns.at(-1)
    if (last?.turn === this.#turn) this.#turns[this.#turns.length - 1] = { ...last, endedAt: at }
  }

  start(id: string, { agent, at, title }: SubagentStart): boolean {
    if (this.#rows.has(id)) return false
    this.#unended.delete(id)
    const live = this.#live(at)
    this.#rows.set(id, {
      id,
      title,
      state: live ? "running" : "incomplete",
      ...(agent !== undefined && { agent }),
      ...(at !== undefined && { startedAt: at }),
    })
    if (!live) this.#endedNow(id)
    this.#changed(id, at)
    this.#bound()
    return true
  }

  run(id: string, at: number | undefined): boolean {
    const row = this.#rows.get(id)
    if (row === undefined || row.state === "running" || !this.#live(at) || this.#older(id, at)) {
      return false
    }
    const { endedAt: _endedAt, ...rest } = row
    this.#rows.set(id, { ...rest, state: "running" })
    this.#endedIn.delete(id)
    this.#changed(id, at)
    return true
  }

  given(id: string, at: number | undefined): boolean {
    if (at === undefined || !this.#live(at)) return false
    const row = this.#rows.get(id)
    if (row !== undefined) {
      return row.state === "incomplete" && row.endedAt === undefined && this.run(id, at)
    }
    const left = this.#unended.get(id)
    if (left === undefined || (left.changedAt !== undefined && at < left.changedAt)) return false
    this.#unended.delete(id)
    this.#rows.set(id, { ...left.row, state: "running" })
    this.#changed(id, at)
    this.#bound()
    return true
  }

  working(id: string, at: number | undefined): boolean {
    if (this.#live(at)) return this.run(id, at)
    const row = this.#rows.get(id)
    if (row === undefined || this.#older(id, at)) return false
    const { endedAt: _endedAt, ...rest } = row
    this.#rows.set(id, { ...rest, state: "incomplete" })
    this.#changed(id, at)
    this.#endedNow(id, at)
    return true
  }

  end(
    id: string,
    state: AgentStreamSubagentState,
    at: number | undefined,
    detail: SubagentEnd = {},
  ): boolean {
    const row = this.#rows.get(id) ?? this.#returned(id, at)
    if (row === undefined || this.#older(id, at)) return false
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
    this.#changed(id, at)
    if (!repeated) this.#endedNow(id, at)
    return true
  }

  settle(id: string, state: AgentStreamSubagentState, at: number): boolean {
    const row = this.#rows.get(id)
    if (row === undefined || !this.ended(id)) return false
    if (row.state === state && row.endedAt === at) return false
    this.#rows.set(id, { ...row, endedAt: at, state })
    this.#changed(id, at)
    this.#endedNow(id, at)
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

  #endedNow(id: string, at?: number): void {
    const turn = this.#datedTurn(at) ?? (this.#turnRunning ? this.#turn : this.#turn + 1)
    if (turn >= this.#turn) this.#endedIn.set(id, turn)
    else this.#leave(id)
  }

  #datedTurn(at: number | undefined): number | undefined {
    if (at === undefined) return undefined
    let within: TurnBounds | undefined
    for (const bounds of this.#turns) {
      if (bounds.startedAt === undefined) return undefined
      if (bounds.startedAt > at) break
      within = bounds
    }
    if (within === undefined) return this.#turns[0]?.turn
    return within.endedAt === undefined || within.endedAt > at ? within.turn : within.turn + 1
  }

  #returned(id: string, at: number | undefined): AgentStreamSubagent | undefined {
    const left = this.#unended.get(id)
    const turn = this.#datedTurn(at)
    if (left === undefined || at === undefined || turn === undefined) return undefined
    if (left.changedAt !== undefined && at < left.changedAt) return undefined
    this.#unended.delete(id)
    if (turn < this.#turn) return undefined
    this.#rows.set(id, left.row)
    this.#bound()
    return this.#rows.get(id)
  }

  #leave(id: string): void {
    const row = this.#rows.get(id)
    if (row?.state === "incomplete" && row.endedAt === undefined) {
      const changedAt = this.#changedAt.get(id)
      rememberBoundedEntry(this.#unended, id, { changedAt, row }, WORK_ROWS_MAX)
    }
    this.#forget(id)
  }

  #forget(id: string): void {
    this.#rows.delete(id)
    this.#endedIn.delete(id)
    this.#changedAt.delete(id)
  }

  #live(at: number | undefined): boolean {
    return at !== undefined && at >= this.#startedAt
  }

  #older(id: string, at: number | undefined): boolean {
    const changedAt = this.#changedAt.get(id)
    return at !== undefined && changedAt !== undefined && at < changedAt
  }

  #changed(id: string, at: number | undefined): void {
    if (at !== undefined) this.#changedAt.set(id, at)
  }

  #bound(): void {
    while (this.#rows.size > WORK_ROWS_MAX) {
      const oldest =
        [...this.#rows.values()].find(agentStreamSubagentEnded) ?? this.#rows.values().next().value
      if (oldest === undefined) return
      this.#forget(oldest.id)
    }
  }
}
