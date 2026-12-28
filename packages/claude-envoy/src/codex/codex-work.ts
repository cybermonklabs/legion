import type { AgentStreamPlanEntry, AgentStreamSubagentState } from "@legion/contracts"
import {
  type Fields,
  fields,
  firstLine,
  planFinished,
  Subagents,
  text,
  timeOf,
  WORK_ROWS_MAX,
  type WorkDeps,
} from "../agent-work"
import { rememberBoundedEntry } from "../bounded-set"

const MARKERS = [
  '"update_plan"',
  '"task_started"',
  '"task_complete"',
  '"turn_aborted"',
  '"CollabAgentToolCall"',
  '"SubAgentActivity"',
  "<subagent_notification>",
]

const PLAN_STATUSES = new Map<unknown, AgentStreamPlanEntry["status"]>([
  ["pending", "pending"],
  ["in_progress", "in_progress"],
  ["completed", "completed"],
])

const ACTIVITY_ENDS = new Map<unknown, AgentStreamSubagentState>([
  ["completed", "completed"],
  ["interrupted", "incomplete"],
])

const NOTIFICATION = /<subagent_notification>([\s\S]*?)<\/subagent_notification>/g

function parsed(json: string): unknown {
  try {
    return JSON.parse(json)
  } catch {
    return undefined
  }
}

function planOf(argumentsText: unknown): AgentStreamPlanEntry[] | undefined {
  if (typeof argumentsText !== "string") return undefined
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

function reported(status: unknown): AgentStreamSubagentState | "shutdown" | undefined {
  switch (status) {
    case "pending_init":
    case "running":
      return "running"
    case "interrupted":
      return "incomplete"
    case "shutdown":
      return "shutdown"
  }
  const ended = fields(status)
  if (ended === undefined) return undefined
  if ("completed" in ended) return "completed"
  if ("errored" in ended) return "failed"
  return undefined
}

function pathName(path: string | undefined): string | undefined {
  return text(
    path
      ?.split("/")
      .filter((part) => part !== "")
      .at(-1),
  )
}

export class CodexWork {
  readonly #deps: WorkDeps
  readonly #subagents: Subagents
  readonly #paths = new Map<string, string>()
  #plan: readonly AgentStreamPlanEntry[] = []
  #changed = false

  constructor(deps: WorkDeps) {
    this.#deps = deps
    this.#subagents = new Subagents(deps.startedAt)
  }

  line(raw: string): void {
    if (!MARKERS.some((marker) => raw.includes(marker))) return
    const entry = fields(parsed(raw))
    const payload = fields(entry?.["payload"])
    if (entry === undefined || payload === undefined) return
    const at = timeOf(entry["timestamp"])
    if (entry["type"] === "event_msg") this.#event(payload, at)
    else if (entry["type"] === "response_item") this.#item(payload, at)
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
    this.#plan = []
    this.#subagents.clear()
    this.#changed = false
    this.publish()
  }

  #mark(changed: boolean): void {
    if (changed) this.#changed = true
  }

  #event(payload: Fields, at: number | undefined): void {
    if (payload["type"] === "task_started") {
      this.#mark(this.#subagents.turnStarted())
      if (!planFinished(this.#plan)) return
      this.#plan = []
      this.#changed = true
      return
    }
    if (payload["type"] === "task_complete" || payload["type"] === "turn_aborted") {
      this.#subagents.turnEnded()
      return
    }
    if (payload["type"] !== "item_completed") return
    const item = fields(payload["item"])
    const started = timeOf(payload["started_at_ms"]) ?? at
    const ended = timeOf(payload["completed_at_ms"]) ?? at
    if (item?.["type"] === "CollabAgentToolCall") this.#collab(item, started, ended)
    else if (item?.["type"] === "SubAgentActivity") this.#activity(item, started, ended)
  }

  #item(payload: Fields, at: number | undefined): void {
    if (payload["type"] === "function_call" && payload["name"] === "update_plan") {
      const plan = planOf(payload["arguments"])
      if (plan === undefined) return
      this.#plan = plan
      this.#changed = true
      return
    }
    if (payload["type"] !== "message" || payload["role"] !== "user") return
    const content = payload["content"]
    if (!Array.isArray(content)) return
    for (const part of content) {
      const said = fields(part)?.["text"]
      if (typeof said === "string") this.#notified(said, at)
    }
  }

  #collab(item: Fields, started: number | undefined, ended: number | undefined): void {
    if (item["tool"] === "spawn_agent" && item["status"] !== "failed") {
      const receivers = item["receiver_agents"]
      for (const receiver of Array.isArray(receivers) ? receivers : []) {
        const agent = fields(receiver)
        const id = text(agent?.["thread_id"])
        if (id === undefined) continue
        const title = text(agent?.["agent_nickname"]) ?? firstLine(item["prompt"]) ?? id
        const role = text(agent?.["agent_role"])
        this.#mark(this.#subagents.start(id, { agent: role, at: started, title }))
      }
    }
    for (const [id, status] of Object.entries(fields(item["agents_states"]) ?? {})) {
      this.#report(id, status, ended)
    }
  }

  #activity(item: Fields, started: number | undefined, ended: number | undefined): void {
    const id = text(item["agent_thread_id"])
    if (id === undefined) return
    const path = text(item["agent_path"])
    if (path !== undefined) rememberBoundedEntry(this.#paths, path, id, WORK_ROWS_MAX)
    if (item["kind"] === "started") {
      const title = pathName(path) ?? id
      this.#mark(
        this.#subagents.start(id, { at: started, title }) || this.#subagents.run(id, started),
      )
      return
    }
    const state = ACTIVITY_ENDS.get(item["kind"])
    if (state !== undefined) this.#mark(this.#subagents.end(id, state, ended))
  }

  #notified(said: string, at: number | undefined): void {
    if (!said.includes("<subagent_notification>")) return
    for (const match of said.matchAll(NOTIFICATION)) {
      const notification = fields(parsed(match[1] ?? ""))
      const path = text(notification?.["agent_path"])
      if (path === undefined) continue
      const id = this.#subagents.has(path) ? path : this.#paths.get(path)
      if (id !== undefined) this.#report(id, notification?.["status"], at)
    }
  }

  #report(id: string, status: unknown, at: number | undefined): void {
    if (!this.#subagents.has(id)) return
    const state = reported(status)
    if (state === "running") this.#mark(this.#subagents.run(id, at))
    else if (state === "shutdown") {
      if (!this.#subagents.ended(id)) this.#mark(this.#subagents.end(id, "incomplete", at))
    } else if (state !== undefined) this.#mark(this.#subagents.end(id, state, at))
  }
}
