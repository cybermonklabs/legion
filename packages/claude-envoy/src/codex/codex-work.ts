import type { AgentStreamPlanEntry, AgentStreamSubagentState } from "@legion/contracts"
import {
  fields,
  firstLine,
  planFinished,
  type SubagentStart,
  Subagents,
  text,
  WORK_ROWS_MAX,
  type WorkDeps,
} from "../agent-work"
import { rememberBounded, rememberBoundedEntry } from "../bounded-set"
import {
  type CodexAgentStatus,
  type CodexSubagentItem,
  type CodexTranscriptEvent,
  type CodexTurnOutcome,
  codexAgentStatus,
  UNDATED_LINE_AT,
} from "./codex-transcript"

const PLAN_STATUSES = new Map<unknown, AgentStreamPlanEntry["status"]>([
  ["pending", "pending"],
  ["in_progress", "in_progress"],
  ["completed", "completed"],
])

const OUTCOMES: Readonly<Record<CodexTurnOutcome, AgentStreamSubagentState>> = {
  completed: "completed",
  failed: "failed",
  incomplete: "incomplete",
}

const REPORTED_ENDS: Partial<Record<CodexAgentStatus, AgentStreamSubagentState>> = {
  completed: "completed",
  errored: "failed",
  interrupted: "incomplete",
}

const ACTIVITY_ENDS = new Map<unknown, AgentStreamSubagentState>([
  ["completed", "completed"],
  ["interrupted", "incomplete"],
])

type Launch = Omit<SubagentStart, "at">

interface Want {
  readonly at: number
  readonly given: boolean
  readonly until: number | undefined
}

interface Wanted {
  readonly launch: Launch
  readonly wants: readonly Want[]
}

interface Own {
  readonly at: number
  readonly running: boolean
}

const WANTS_MAX = 8

function parsed(json: string): unknown {
  try {
    return JSON.parse(json)
  } catch {
    return undefined
  }
}

function planOf(argumentsText: string): AgentStreamPlanEntry[] | undefined {
  const plan = fields(parsed(argumentsText))?.["plan"]
  if (!Array.isArray(plan)) return undefined
  const entries: AgentStreamPlanEntry[] = []
  for (const item of plan) {
    const step = fields(item)
    const content = text(step?.["step"])
    const status = PLAN_STATUSES.get(step?.["status"])
    if (content === undefined || status === undefined) return undefined
    entries.push({ content, status })
  }
  return entries
}

function pathName(path: string | undefined): string | undefined {
  return text(
    path
      ?.split("/")
      .filter((part) => part !== "")
      .at(-1),
  )
}

function dated(at: number): number | undefined {
  return at === UNDATED_LINE_AT ? undefined : at
}

export class CodexWork {
  readonly #deps: WorkDeps
  readonly #subagents: Subagents
  readonly #paths = new Map<string, string>()
  readonly #spawned = new Map<string, Launch>()
  readonly #wanted = new Map<string, Wanted>()
  readonly #own = new Map<string, Own>()
  readonly #followups = new Set<string>()
  #plan: readonly AgentStreamPlanEntry[] = []
  #changed = false

  constructor(deps: WorkDeps) {
    this.#deps = deps
    this.#subagents = new Subagents(deps.startedAt)
  }

  event(event: CodexTranscriptEvent): void {
    switch (event.kind) {
      case "turn-started":
        this.#turnStarted(dated(event.at))
        break
      case "turn-ended":
        this.#subagents.turnEnded(dated(event.at))
        break
      case "tool-call":
        if (event.name === "update_plan") this.#planned(event.arguments)
        else if (event.name === "followup_task") {
          rememberBounded(this.#followups, event.callId, WORK_ROWS_MAX)
        }
        break
      case "subagent":
        this.#subagent(
          event.item,
          event.startedAt ?? dated(event.at),
          event.endedAt ?? dated(event.at),
        )
        break
      case "event":
        this.#notified(event.notice, dated(event.at))
        break
      case "attachment-notes":
        for (const item of event.items) {
          if (item.kind === "event") this.#notified(item.notice, dated(item.at))
        }
        break
      default:
        break
    }
    this.#publishChanges()
  }

  child(id: string, event: CodexTranscriptEvent): void {
    if (event.kind === "turn-started") {
      const at = dated(event.at)
      this.#passed(id, at)
      this.#heard(id, at, true)
      this.#childStarted(id, at)
    } else if (event.kind === "turn-ended") {
      const at = dated(event.at)
      this.#passed(id, at)
      const own = this.#own.get(id)
      const newest = at !== undefined && (own === undefined || at > own.at)
      this.#heard(id, at, false)
      const state = OUTCOMES[event.outcome]
      this.#mark(
        newest && this.#subagents.ended(id)
          ? this.#subagents.settle(id, state, at)
          : this.#subagents.end(id, state, at),
      )
    }
    this.#publishChanges()
  }

  followed(): string[] {
    const ids = new Set(this.#subagents.list().map(({ id }) => id))
    for (const id of this.#wanted.keys()) ids.add(id)
    for (const id of this.#subagents.unended()) ids.add(id)
    return [...ids]
  }

  publish(): void {
    this.#deps.publish(this.#plan, this.#subagents.list())
  }

  stop(at: number): void {
    if (this.#subagents.stop(at)) this.publish()
  }

  reset(): void {
    this.#paths.clear()
    this.#spawned.clear()
    this.#wanted.clear()
    this.#own.clear()
    this.#followups.clear()
    this.#plan = []
    this.#subagents.clear()
    this.#changed = false
    this.publish()
  }

  #publishChanges(): void {
    if (!this.#changed) return
    this.#changed = false
    this.publish()
  }

  #mark(changed: boolean): void {
    if (changed) this.#changed = true
  }

  #turnStarted(at: number | undefined): void {
    for (const [id, { launch, wants }] of this.#wanted) {
      const kept = wants.flatMap((want) =>
        want.given || want.until !== undefined
          ? [want]
          : at === undefined
            ? []
            : [{ ...want, until: at }],
      )
      if (kept.length === 0) this.#wanted.delete(id)
      else this.#wanted.set(id, { launch, wants: kept })
    }
    this.#mark(this.#subagents.turnStarted(at))
    if (!planFinished(this.#plan)) return
    this.#plan = []
    this.#changed = true
  }

  #planned(argumentsText: string): void {
    const plan = planOf(argumentsText)
    if (plan === undefined) return
    this.#plan = plan
    this.#changed = true
  }

  #childStarted(id: string, at: number | undefined): void {
    const launch = this.#claimed(id, at)
    if (this.#subagents.has(id)) {
      this.#mark(this.#subagents.working(id, at))
      return
    }
    if (launch !== undefined) this.#mark(this.#subagents.start(id, { ...launch, at }))
  }

  #claimed(id: string, at: number | undefined): Launch | undefined {
    const wanted = this.#wanted.get(id)
    if (wanted === undefined || at === undefined) return undefined
    const claimed = wanted.wants.findIndex((want) => want.at <= at)
    if (claimed === -1) return undefined
    this.#keep(id, wanted.launch, wanted.wants.toSpliced(claimed, 1))
    return wanted.launch
  }

  #passed(id: string, at: number | undefined): void {
    const wanted = this.#wanted.get(id)
    if (wanted === undefined || at === undefined) return
    this.#keep(
      id,
      wanted.launch,
      wanted.wants.filter((want) => want.until === undefined || want.until > at),
    )
  }

  #keep(id: string, launch: Launch, wants: readonly Want[]): void {
    if (wants.length === 0) this.#wanted.delete(id)
    else rememberBoundedEntry(this.#wanted, id, { launch, wants }, WORK_ROWS_MAX)
  }

  #heard(id: string, at: number | undefined, running: boolean): void {
    if (at === undefined) return
    const own = this.#own.get(id)
    if (own === undefined || at >= own.at) {
      rememberBoundedEntry(this.#own, id, { at, running }, WORK_ROWS_MAX)
    }
  }

  #reported(id: string, state: AgentStreamSubagentState | undefined, at: number | undefined): void {
    if (state === undefined || !this.#subagents.has(id)) return
    const own = this.#own.get(id)
    if (own !== undefined && (own.running || at === undefined || own.at > at)) return
    this.#mark(this.#subagents.end(id, state, at))
  }

  #subagent(item: CodexSubagentItem, started: number | undefined, at: number | undefined): void {
    if (item.type === "activity") {
      this.#activity(item, started, at)
      return
    }
    if (item.type === "shutdown") {
      this.#shutDown(this.#pathId(item.path), at)
      return
    }
    if (item.tool === "spawn_agent" && !item.failed) {
      for (const agent of item.receivers) {
        const title = text(agent.nickname) ?? firstLine(item.prompt) ?? agent.id
        const launch = { agent: text(agent.role), title }
        rememberBoundedEntry(this.#spawned, agent.id, launch, WORK_ROWS_MAX)
        this.#mark(this.#subagents.start(agent.id, { ...launch, at: started }))
      }
    }
    for (const { id, status } of item.states) {
      if (status === "shutdown") this.#shutDown(id, at)
      else if (status !== "not_found") {
        const given = item.tool === "send_input" && !item.failed
        this.#want(id, this.#spawned.get(id), started, given)
        if (item.tool === "send_input") {
          if (given) this.#mark(this.#subagents.given(id, started))
        } else this.#reported(id, REPORTED_ENDS[status], at)
      }
    }
  }

  #activity(
    item: Extract<CodexSubagentItem, { type: "activity" }>,
    started: number | undefined,
    at: number | undefined,
  ): void {
    const { id, path } = item
    if (path !== undefined) rememberBoundedEntry(this.#paths, path, id, WORK_ROWS_MAX)
    const launch = this.#spawned.get(id) ?? { title: pathName(path) ?? id }
    if (item.activity === "started") {
      rememberBoundedEntry(this.#spawned, id, launch, WORK_ROWS_MAX)
      this.#mark(this.#subagents.start(id, { ...launch, at: started }))
    } else if (item.activity === "interacted") {
      const given = item.call !== undefined && this.#followups.has(item.call)
      this.#want(id, launch, started, given)
      if (given) this.#mark(this.#subagents.given(id, started))
    } else this.#reported(id, ACTIVITY_ENDS.get(item.activity), at)
  }

  #want(id: string, launch: Launch | undefined, at: number | undefined, given: boolean): void {
    if (launch === undefined || at === undefined) return
    const wants = this.#wanted.get(id)?.wants ?? []
    this.#keep(id, launch, [...wants.slice(1 - WANTS_MAX), { at, given, until: undefined }])
  }

  #notified(notice: string | undefined, at: number | undefined): void {
    if (notice === undefined) return
    const notification = fields(parsed(notice))
    const path = text(notification?.["agent_path"])
    const status = codexAgentStatus(notification?.["status"])
    if (path === undefined || status === undefined) return
    if (status === "shutdown") this.#shutDown(this.#pathId(path), at)
    else this.#reported(this.#pathId(path), REPORTED_ENDS[status], at)
  }

  #pathId(path: string): string {
    return this.#subagents.has(path) ? path : (this.#paths.get(path) ?? path)
  }

  #shutDown(id: string, at: number | undefined): void {
    if (this.#subagents.has(id) && !this.#subagents.ended(id)) {
      this.#mark(this.#subagents.end(id, "incomplete", at))
    }
  }
}
