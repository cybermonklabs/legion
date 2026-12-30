import type { AgentStreamPlanEntry, AgentStreamSubagentState } from "@legion/contracts"
import {
  fields,
  firstLine,
  planFinished,
  type SubagentRecord,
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
  codexAgentStatus,
  UNDATED_LINE_AT,
} from "./codex-transcript"

const PLAN_STATUSES = new Map<unknown, AgentStreamPlanEntry["status"]>([
  ["pending", "pending"],
  ["in_progress", "in_progress"],
  ["completed", "completed"],
])

const ACTIVITY_ENDS = new Map<unknown, AgentStreamSubagentState>([
  ["completed", "completed"],
  ["interrupted", "incomplete"],
])

const REPORTED: Readonly<
  Record<CodexAgentStatus, AgentStreamSubagentState | "shutdown" | undefined>
> = {
  completed: "completed",
  errored: "failed",
  interrupted: "incomplete",
  not_found: undefined,
  pending_init: undefined,
  running: "running",
  shutdown: "shutdown",
}

function givenWork(tool: string | undefined, status: CodexAgentStatus): boolean {
  if (tool === "send_input") return status !== "not_found" && status !== "shutdown"
  return tool === "spawn_agent" && status === "pending_init"
}

function parsed(json: string): unknown {
  try {
    return JSON.parse(json)
  } catch {
    return undefined
  }
}

export function planOf(argumentsText: string): AgentStreamPlanEntry[] | undefined {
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
        this.#turnStarted()
        break
      case "turn-ended":
        this.#subagents.turnEnded()
        break
      case "tool-call":
        if (event.name === "update_plan") this.#planned(event.arguments)
        else if (event.name === "followup_task") {
          rememberBounded(this.#followups, event.callId, WORK_ROWS_MAX)
        }
        break
      case "subagent": {
        const record = { at: dated(event.at) }
        const started = event.startedAt ?? record.at
        const ended = event.endedAt ?? record.at
        this.#subagent(event.item, started, ended, record)
        break
      }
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
    if (!this.#changed) return
    this.#changed = false
    this.publish()
  }

  child(id: string, event: CodexTranscriptEvent): void {
    if (event.kind !== "turn-started" && event.kind !== "turn-ended") return
    const heard = this.#subagents.heard(id)
    const record = { at: dated(event.at), own: true }
    const changed =
      event.kind === "turn-started"
        ? this.#subagents.run(id, record.at, record)
        : this.#subagents.end(id, event.outcome, record.at, {}, record)
    if (changed || heard) this.publish()
  }

  unheard(id: string, since: number): void {
    if (this.#subagents.unheard(id, since)) this.publish()
  }

  listed(): string[] {
    return this.#subagents.list().map(({ id }) => id)
  }

  publish(): void {
    this.#deps.publish(this.#plan, this.#subagents.list())
  }

  stop(at: number): void {
    if (this.#subagents.stop(at)) this.publish()
  }

  reset(): void {
    this.#paths.clear()
    this.#followups.clear()
    this.#plan = []
    this.#subagents.clear()
    this.#changed = false
    this.publish()
  }

  #mark(changed: boolean): void {
    if (changed) this.#changed = true
  }

  #turnStarted(): void {
    this.#mark(this.#subagents.turnStarted())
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

  #subagent(
    item: CodexSubagentItem,
    started: number | undefined,
    ended: number | undefined,
    record: SubagentRecord,
  ): void {
    if (item.type === "activity") {
      this.#activity(item, started, ended, record)
      return
    }
    if (item.type === "result") {
      const id = this.#paths.get(item.path)
      if (id === undefined) return
      if (this.#subagents.ended(id)) this.#subagents.note(id, record)
      else this.#report(id, item.status, ended, record)
      return
    }
    if (item.tool === "spawn_agent" && !item.failed) {
      for (const agent of item.receivers) {
        const title = text(agent.nickname) ?? firstLine(item.prompt) ?? agent.id
        const launch = { agent: text(agent.role), at: started, title, toolCallId: item.call }
        this.#mark(this.#subagents.start(agent.id, launch, record))
      }
    }
    for (const { id, status } of item.states) {
      const reported = givenWork(item.tool, status) ? "running" : status
      if (!this.#subagents.has(id) && REPORTED[reported] === "running") {
        this.#mark(this.#subagents.back(id, started, record))
      } else this.#report(id, reported, ended, record)
    }
  }

  #activity(
    item: Extract<CodexSubagentItem, { type: "activity" }>,
    started: number | undefined,
    ended: number | undefined,
    record: SubagentRecord,
  ): void {
    const { id, path } = item
    if (path !== undefined) rememberBoundedEntry(this.#paths, path, id, WORK_ROWS_MAX)
    if (item.activity === "started" || this.#followedUp(item.activity, item.call)) {
      const title = pathName(path) ?? id
      const fresh = item.activity === "started"
      const toolCallId = fresh ? item.call : undefined
      this.#mark(
        (!fresh && this.#subagents.back(id, started, record)) ||
          this.#subagents.start(id, { at: started, title, toolCallId }, record) ||
          this.#subagents.run(id, started, record),
      )
      return
    }
    const state = ACTIVITY_ENDS.get(item.activity)
    if (state !== undefined) this.#mark(this.#subagents.end(id, state, ended, {}, record))
  }

  #followedUp(activity: string | undefined, call: string | undefined): boolean {
    return activity === "interacted" && call !== undefined && this.#followups.has(call)
  }

  #notified(notice: string | undefined, at: number | undefined): void {
    if (notice === undefined) return
    const notification = fields(parsed(notice))
    const path = text(notification?.["agent_path"])
    const status = codexAgentStatus(notification?.["status"])
    if (path === undefined || status === undefined) return
    const id = this.#subagents.has(path) ? path : this.#paths.get(path)
    if (id !== undefined) this.#report(id, status, at, { at })
  }

  #report(
    id: string,
    status: CodexAgentStatus,
    at: number | undefined,
    record: SubagentRecord,
  ): void {
    if (!this.#subagents.has(id)) return
    const state = REPORTED[status]
    if (state === "running") this.#mark(this.#subagents.run(id, at, record))
    else if (state === "shutdown") {
      if (this.#subagents.ended(id)) this.#subagents.note(id, record)
      else this.#mark(this.#subagents.end(id, "incomplete", at, {}, record))
    } else if (state !== undefined) this.#mark(this.#subagents.end(id, state, at, {}, record))
  }
}
