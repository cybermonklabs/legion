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
  readonly #send: (...lists: [...Parameters<WorkDeps["publish"]>, kept: boolean]) => void
  #holds = new Set<object>()
  #firstRead = false
  #lists: Parameters<WorkDeps["publish"]> | undefined

  constructor(send: (...lists: [...Parameters<WorkDeps["publish"]>, kept: boolean]) => void) {
    this.#send = send
  }

  readonly publish: WorkDeps["publish"] = (plan, subagents) => {
    if (this.#holds.size > 0) this.#lists = [plan, subagents]
    else this.#send(plan, subagents, false)
  }

  holdFirstRead(): () => void {
    this.#firstRead = true
    return this.hold()
  }

  hold(): () => void {
    const holds = this.#holds
    const token = {}
    holds.add(token)
    return () => {
      if (holds.delete(token) && holds.size === 0 && holds === this.#holds) this.#flush()
    }
  }

  release(): void {
    this.#holds = new Set()
    this.#flush()
  }

  #flush(): void {
    const lists = this.#lists
    const kept = this.#firstRead
    this.#lists = undefined
    this.#firstRead = false
    if (lists !== undefined) this.#send(...lists, kept)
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
  readonly toolCallId?: string | undefined
  readonly place?: number | undefined
}

export interface SubagentEnd {
  readonly agent?: string | undefined
  readonly toolCount?: number | undefined
}

export interface SubagentRecord {
  readonly at: number | undefined
  readonly own?: boolean
}

interface Child {
  readonly row: AgentStreamSubagent
  readonly at: number | undefined
  readonly own: boolean
  readonly place?: number | undefined
}

function newer(child: Child, record: SubagentRecord | undefined): boolean {
  if (record?.at === undefined || child.at === undefined) return true
  return record.at > child.at || (record.at === child.at && (record.own === true || !child.own))
}

function recorded(
  row: AgentStreamSubagent,
  before: Child | undefined,
  record: SubagentRecord | undefined,
): Child {
  return record?.at === undefined
    ? { at: before?.at, own: before?.own ?? false, place: before?.place, row }
    : { at: record.at, own: record.own === true, place: before?.place, row }
}

function precedes(child: Child, other: Child): boolean {
  const at = child.row.startedAt
  const started = other.row.startedAt
  if (at === undefined || started === undefined) return false
  if (child.place === undefined && other.place === undefined) return false
  if (started !== at) return started > at
  return child.place !== undefined && (other.place === undefined || other.place > child.place)
}

export class Subagents {
  #startedAt: number
  readonly #rows = new Map<string, Child>()
  readonly #left = new Map<string, AgentStreamSubagent>()
  readonly #endedIn = new Map<string, number>()
  readonly #unheard = new Map<string, Child>()
  #turn = 0
  #turnRunning = false

  constructor(startedAt: number) {
    this.#startedAt = startedAt
  }

  list(): AgentStreamSubagent[] {
    return [...this.#rows.values()].map(({ row }) => row)
  }

  has(id: string): boolean {
    return this.#rows.has(id)
  }

  ended(id: string): boolean {
    const row = this.#rows.get(id)?.row
    return row !== undefined && agentStreamSubagentEnded(row) && row.endedAt !== undefined
  }

  clear(startedAt = this.#startedAt): void {
    this.#startedAt = startedAt
    this.#rows.clear()
    this.#left.clear()
    this.#endedIn.clear()
    this.#unheard.clear()
    this.#turn = 0
    this.#turnRunning = false
  }

  turnStarted(): boolean {
    this.#turn += 1
    this.#turnRunning = true
    let removed = false
    for (const [id, turn] of this.#endedIn) {
      if (turn >= this.#turn) continue
      this.#leave(id)
      removed = true
    }
    return removed
  }

  turnEnded(): void {
    this.#turnRunning = false
  }

  start(
    id: string,
    { agent, at, place, title, toolCallId }: SubagentStart,
    record?: SubagentRecord,
  ): boolean {
    if (this.#rows.has(id)) return false
    this.#left.delete(id)
    const live = this.#live(at)
    const row: AgentStreamSubagent = {
      id,
      title,
      state: live ? "running" : "incomplete",
      ...(agent !== undefined && { agent }),
      ...(at !== undefined && { startedAt: at }),
      ...(toolCallId !== undefined && { toolCallId }),
    }
    this.#insert(id, { ...recorded(row, undefined, record), place })
    if (!live) this.#endedNow(id)
    this.#bound()
    return true
  }

  back(id: string, at: number | undefined, record?: SubagentRecord): boolean {
    const row = this.#left.get(id)
    if (row === undefined) return false
    const { agent, title, toolCallId } = row
    return this.start(id, { agent, at, title, toolCallId }, record)
  }

  run(id: string, at: number | undefined, record?: SubagentRecord): boolean {
    const child = this.#rows.get(id)
    const live = this.#live(at)
    if (child === undefined || !newer(child, record)) return false
    if (!(live || record?.own)) {
      this.note(id, record)
      return false
    }
    const { endedAt: _endedAt, ...rest } = child.row
    const running = child.row.state === "running"
    const row: AgentStreamSubagent = running
      ? child.row
      : { ...rest, state: live ? "running" : "incomplete" }
    if (!this.#put(id, recorded(row, child, record), child)) return false
    if (live) this.#endedIn.delete(id)
    else this.#endedNow(id)
    return true
  }

  end(
    id: string,
    state: AgentStreamSubagentState,
    at: number | undefined,
    detail: SubagentEnd = {},
    record?: SubagentRecord,
  ): boolean {
    const child = this.#rows.get(id)
    if (child === undefined || !newer(child, record)) return false
    const { row } = child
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
    if (!this.#put(id, recorded(next, child, record), child)) return false
    if (!repeated) this.#endedNow(id)
    return true
  }

  note(id: string, record?: SubagentRecord): void {
    const child = this.#rows.get(id)
    if (child === undefined || !newer(child, record)) return
    this.#rows.set(id, recorded(child.row, child, record))
  }

  forget(id: string): void {
    this.#rows.delete(id)
    this.#endedIn.delete(id)
  }

  endingTurn(): number {
    return this.#turnRunning ? this.#turn : this.#turn + 1
  }

  endsIn(id: string, turn: number): void {
    if (this.#rows.has(id)) this.#endedIn.set(id, turn)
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
    for (const child of this.#rows.values()) {
      const { row } = child
      if (agentStreamSubagentEnded(row)) continue
      this.#rows.set(row.id, { ...child, row: { ...row, state: "incomplete", endedAt: at } })
      this.#endedNow(row.id)
      stopped = true
    }
    return stopped
  }

  unheard(id: string, since: number): boolean {
    const child = this.#rows.get(id)
    if (child?.row.state !== "running" || child.at === undefined || child.at >= since) return false
    const doubted: Child = { ...child, row: { ...child.row, state: "incomplete" } }
    this.#rows.set(id, doubted)
    rememberBoundedEntry(this.#unheard, id, doubted, WORK_ROWS_MAX)
    this.#endedNow(id)
    return true
  }

  heard(id: string): boolean {
    const doubted = this.#unheard.get(id)
    this.#unheard.delete(id)
    if (doubted === undefined || this.#rows.get(id) !== doubted) return false
    this.#rows.set(id, { ...doubted, row: { ...doubted.row, state: "running" } })
    this.#endedIn.delete(id)
    return true
  }

  #insert(id: string, child: Child): void {
    const rows = [...this.#rows]
    rows.splice(rows.findLastIndex(([, other]) => !precedes(child, other)) + 1, 0, [id, child])
    this.#rows.clear()
    for (const [key, value] of rows) this.#rows.set(key, value)
  }

  #put(id: string, next: Child, before: Child): boolean {
    this.#rows.set(id, next)
    return JSON.stringify(next.row) !== JSON.stringify(before.row)
  }

  #leave(id: string): void {
    const child = this.#rows.get(id)
    if (child !== undefined) rememberBoundedEntry(this.#left, id, child.row, WORK_ROWS_MAX)
    this.#rows.delete(id)
    this.#endedIn.delete(id)
  }

  #endedNow(id: string): void {
    this.#endedIn.set(id, this.endingTurn())
  }

  #live(at: number | undefined): boolean {
    return at !== undefined && at >= this.#startedAt
  }

  #bound(): void {
    while (this.#rows.size > WORK_ROWS_MAX) {
      const oldest =
        [...this.#rows.values()].find(({ row }) => agentStreamSubagentEnded(row)) ??
        this.#rows.values().next().value
      if (oldest === undefined) return
      this.#leave(oldest.row.id)
    }
  }
}
