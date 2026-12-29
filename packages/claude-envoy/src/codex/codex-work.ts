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

const NOTIFICATION = /<subagent_notification>([\s\S]*?)<\/subagent_notification>/g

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
  readonly #spawned = new Map<string, Omit<SubagentStart, "at">>()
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
        const started = event.startedAt ?? dated(event.at)
        const ended = event.endedAt ?? dated(event.at)
        this.#subagent(event.item, started, ended)
        break
      }
      case "event":
        this.#notified(event.content, dated(event.at))
        break
      case "attachment-notes":
        for (const item of event.items) {
          if (item.kind === "event") this.#notified(item.content, dated(item.at))
        }
        break
      default:
        break
    }
    if (!this.#changed) return
    this.#changed = false
    this.publish()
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

  #subagent(item: CodexSubagentItem, started: number | undefined, ended: number | undefined): void {
    if (item.type === "activity") {
      this.#activity(item, started, ended)
      return
    }
    if (item.type === "result") {
      const id = this.#paths.get(item.path)
      if (id !== undefined && !this.#subagents.ended(id)) this.#report(id, item.status, ended)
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
      const reported = givenWork(item.tool, status) ? "running" : status
      const launch = this.#subagents.has(id) ? undefined : this.#spawned.get(id)
      if (launch !== undefined && REPORTED[reported] === "running") {
        this.#mark(this.#subagents.start(id, { ...launch, at: started }))
      } else this.#report(id, reported, ended)
    }
  }

  #activity(
    item: Extract<CodexSubagentItem, { type: "activity" }>,
    started: number | undefined,
    ended: number | undefined,
  ): void {
    const { id, path } = item
    if (path !== undefined) rememberBoundedEntry(this.#paths, path, id, WORK_ROWS_MAX)
    if (item.activity === "started" || this.#followedUp(item.activity, item.call)) {
      const title = pathName(path) ?? id
      this.#mark(
        this.#subagents.start(id, { at: started, title }) || this.#subagents.run(id, started),
      )
      return
    }
    const state = ACTIVITY_ENDS.get(item.activity)
    if (state !== undefined) this.#mark(this.#subagents.end(id, state, ended))
  }

  #followedUp(activity: string | undefined, call: string | undefined): boolean {
    return activity === "interacted" && call !== undefined && this.#followups.has(call)
  }

  #notified(said: string | undefined, at: number | undefined): void {
    if (said === undefined || !said.includes("<subagent_notification>")) return
    for (const match of said.matchAll(NOTIFICATION)) {
      const notification = fields(parsed(match[1] ?? ""))
      const path = text(notification?.["agent_path"])
      const status = codexAgentStatus(notification?.["status"])
      if (path === undefined || status === undefined) continue
      const id = this.#subagents.has(path) ? path : this.#paths.get(path)
      if (id !== undefined) this.#report(id, status, at)
    }
  }

  #report(id: string, status: CodexAgentStatus, at: number | undefined): void {
    if (!this.#subagents.has(id)) return
    const state = REPORTED[status]
    if (state === "running") this.#mark(this.#subagents.run(id, at))
    else if (state === "shutdown") {
      if (!this.#subagents.ended(id)) this.#mark(this.#subagents.end(id, "incomplete", at))
    } else if (state !== undefined) this.#mark(this.#subagents.end(id, state, at))
  }
}
