import { createHash } from "node:crypto"
import type { AgentStreamSubagent, AgentStreamSubagentState } from "@legion/contracts"
import {
  type Fields,
  fields,
  type SubagentStart,
  Subagents,
  text,
  timeOf,
  WORK_ROWS_MAX,
  type WorkDeps,
} from "./agent-work"
import { rememberBounded, rememberBoundedEntry } from "./bounded-set"
import { ClaudePlan, claudePromptTurn, type PlanView, toolResults, workText } from "./claude-plan"
import { type ClaudeToolRecord, claudeToolRecord } from "./claude-tool-kinds"
import { claudeResponseRow } from "./claude-transcript-events"

interface Call {
  readonly name: string
  readonly stops?: string
}

const WATCHED_TOOLS = new Set(["Agent", "SendMessage", "Task", "TaskStop"])

const NOTIFIED_ENDS = new Map<string, AgentStreamSubagentState>([
  ["completed", "completed"],
  ["failed", "failed"],
  ["killed", "incomplete"],
])

const NOTIFICATION_OPEN = "<task-notification>"
const NOTIFICATION_CLOSE = "</task-notification>"
const NOTIFIED_TOOL_USE = /^<tool-use-id>([^<\n]+)<\/tool-use-id>$/m
const NOTIFIED_TASK = /^<task-id>([^<\n]+)<\/task-id>$/m
const NOTIFIED_STATUS = /^<status>([^<\n]+)<\/status>$/m
const NOTIFIED_TOOL_USES = /<tool_uses>(\d+)<\/tool_uses>/g
const CLOSED_BY_CLAUDE =
  /^(\[(Request interrupted|Tool call (interrupted|did not complete|skipped|not completed|result not in this copy))|The user doesn't want to take this action right now)/
const SYNTHETIC_MODEL = "<synthetic>"

function count(value: unknown): number | undefined {
  return Number.isSafeInteger(value) && (value as number) >= 0 ? (value as number) : undefined
}

function rowTexts(content: unknown): string[] {
  if (typeof content === "string") return [content]
  if (!Array.isArray(content)) return []
  return content.flatMap((block) => {
    const part = fields(block)
    if (part?.["type"] === "tool_result") return rowTexts(part["content"])
    return part?.["type"] === "text" && typeof part["text"] === "string" ? [part["text"]] : []
  })
}

function childRuns(row: Fields): boolean {
  const message = fields(row["message"])
  if (row["type"] === "assistant") {
    return (
      message?.["stop_reason"] !== "end_turn" &&
      message?.["model"] !== SYNTHETIC_MODEL &&
      row["isApiErrorMessage"] !== true
    )
  }
  if (row["isCompactSummary"] === true || row["isVisibleInTranscriptOnly"] === true) return false
  const texts = row["type"] === "user" ? rowTexts(message?.["content"]) : undefined
  return texts !== undefined && !texts.every((words) => CLOSED_BY_CLAUDE.test(words.trim()))
}

export interface ClaudeWorkDeps extends WorkDeps {
  readonly transcriptCursor?: (agentId: string) => string | undefined
}

export function isSubagentRow(row: Fields): boolean {
  return row["isSidechain"] === true || row["agentId"] !== undefined
}

export class ClaudeWork {
  readonly #deps: ClaudeWorkDeps
  readonly #subagents: Subagents
  readonly #calls = new Map<string, Call>()
  readonly #agents = new Map<string, string>()
  readonly #waiting = new Map<string, string>()
  readonly #recorded = new Set<string>()
  readonly #resumes = new Map<string, string>()
  readonly #notices = new Set<string>()
  readonly #launches = new Map<string, Omit<SubagentStart, "at">>()
  readonly #halted = new Set<string>()
  #plan = new ClaudePlan()
  #stoppedAt: number | undefined
  #changed = false

  constructor(deps: ClaudeWorkDeps) {
    this.#deps = deps
    this.#subagents = new Subagents(deps.startedAt)
  }

  row(raw: Fields): ClaudeToolRecord | undefined {
    const row = fields(raw)
    if (row === undefined || isSubagentRow(row)) return undefined
    const views = new Map<string, PlanView>()
    const planned = this.#plan.row(row, (id, view) => {
      if (view !== undefined) views.set(id, view)
    })
    this.#mark(planned)
    const at = timeOf(row["timestamp"])
    switch (row["type"]) {
      case "assistant":
        this.#assistant(row, at)
        break
      case "user":
        this.#user(row, at)
        break
      case "attachment":
        this.#attachment(row, at)
        break
      case "system":
        if (row["subtype"] === "agents_killed" && at !== undefined) {
          this.#subagents.turnEnded()
          for (const { id, state } of this.#subagents.list()) {
            if (state === "running") rememberBounded(this.#halted, id, WORK_ROWS_MAX)
          }
          this.#stoppedAt = at
          this.#mark(this.#subagents.stop(at))
        }
        break
      case "queue-operation":
        if (row["operation"] === "enqueue") this.#notified(text(row["content"]) ?? "", at, true)
        if (row["operation"] === "remove") this.#notified(text(row["content"]) ?? "", at)
        break
    }
    if (this.#changed) {
      this.#changed = false
      this.publish()
    }
    return claudeToolRecord(row, (id) => views.get(id))
  }

  publish(): void {
    this.#deps.publish(this.#plan.entries(), this.#subagentRows())
  }

  #subagentRows(): AgentStreamSubagent[] {
    const rows = this.#subagents.list()
    const mint = this.#deps.transcriptCursor
    if (mint === undefined) return rows
    const named = new Map<string, string>()
    for (const [agentId, id] of this.#agents) {
      if (this.#recorded.has(agentId)) named.set(id, agentId)
    }
    return rows.map((row) => {
      const agentId = named.get(row.id)
      const cursor = agentId === undefined ? undefined : mint(agentId)
      return cursor === undefined ? row : { ...row, transcriptCursor: cursor }
    })
  }

  historyRead(): void {
    this.#subagents.historyRead()
  }

  followed(): string[] {
    const listed = new Set(this.#subagents.list().map(({ id }) => id))
    return [...this.#agents].flatMap(([agentId, id]) => (listed.has(id) ? [agentId] : []))
  }

  linkChild(agentId: string, toolUseId: string): boolean {
    if (this.#agents.has(agentId)) return false
    if (!this.#subagents.has(toolUseId)) {
      rememberBoundedEntry(this.#waiting, agentId, toolUseId, WORK_ROWS_MAX)
      return false
    }
    this.#waiting.delete(agentId)
    rememberBoundedEntry(this.#agents, agentId, toolUseId, WORK_ROWS_MAX)
    this.publish()
    return true
  }

  child(agentId: string, raw: Fields): void {
    const row = fields(raw)
    if (row === undefined) return
    const id = this.#agents.get(agentId)
    let changed = false
    if (row["agentId"] === agentId && !this.#recorded.has(agentId)) {
      rememberBounded(this.#recorded, agentId, WORK_ROWS_MAX)
      changed = id !== undefined
    }
    if (id !== undefined && !this.#halted.has(id) && childRuns(row)) {
      const at = timeOf(row["timestamp"])
      if (this.#subagents.run(id, at, { at, own: true })) {
        changed = true
        const stoppedAt = this.#stoppedAt
        if (at !== undefined && stoppedAt !== undefined && at <= stoppedAt) {
          rememberBounded(this.#halted, id, WORK_ROWS_MAX)
          this.#subagents.end(id, "incomplete", stoppedAt)
        }
      }
    }
    if (changed) this.publish()
  }

  stop(at: number): void {
    if (this.#subagents.stop(at)) this.publish()
  }

  reset(startedAt?: number): void {
    this.#calls.clear()
    this.#notices.clear()
    this.#agents.clear()
    this.#waiting.clear()
    this.#recorded.clear()
    this.#resumes.clear()
    this.#halted.clear()
    this.#stoppedAt = undefined
    this.#launches.clear()
    this.#plan = new ClaudePlan()
    this.#subagents.clear(startedAt)
    this.#changed = false
    this.publish()
  }

  #mark(changed: boolean): void {
    if (changed) this.#changed = true
  }

  #assistant(row: Fields, at: number | undefined): void {
    for (const use of claudeResponseRow(row)?.blocks ?? []) {
      if (use["type"] !== "tool_use") continue
      const id = text(use["id"])
      const name = text(use["name"])
      if (id === undefined || name === undefined || !WATCHED_TOOLS.has(name)) continue
      const input = fields(use["input"])
      const stops =
        name === "TaskStop" ? (text(input?.["task_id"]) ?? text(input?.["shell_id"])) : undefined
      rememberBoundedEntry(
        this.#calls,
        id,
        stops === undefined ? { name } : { name, stops },
        WORK_ROWS_MAX,
      )
      if (name !== "Agent" && (name !== "Task" || typeof input?.["prompt"] !== "string")) continue
      const named = text(input?.["subagent_type"])
      const agent = named === undefined ? undefined : workText(named)
      const title = workText(text(input?.["description"]) ?? text(input?.["name"]) ?? agent ?? id)
      rememberBoundedEntry(this.#launches, id, { agent, title }, WORK_ROWS_MAX)
      this.#mark(this.#subagents.start(id, { agent, at, title }, { at }))
      for (const [agentId, useId] of this.#waiting) {
        if (useId === id && !this.#agents.has(agentId)) {
          this.#waiting.delete(agentId)
          rememberBoundedEntry(this.#agents, agentId, id, WORK_ROWS_MAX)
          this.#mark(true)
        }
      }
    }
  }

  #user(row: Fields, at: number | undefined): void {
    const results = toolResults(row)
    if (results.length > 0) {
      const outcome = results.length === 1 ? fields(row["toolUseResult"]) : undefined
      const denied = results.length === 1 && text(row["toolDenialKind"]) !== undefined
      for (const result of results) this.#result(result, outcome, denied, at)
      return
    }
    const prompted = claudePromptTurn(row)
    if (prompted === undefined) return
    this.#subagents.turnEnded()
    if (prompted.turn === "interrupted") return
    this.#notified(prompted.prompt, at)
    this.#mark(this.#subagents.turnStarted())
  }

  #attachment(row: Fields, at: number | undefined): void {
    const attachment = fields(row["attachment"])
    if (attachment?.["type"] !== "queued_command") return
    if (attachment["commandMode"] !== "task-notification") return
    const prompt = text(attachment["prompt"])
    if (prompt !== undefined) this.#notified(prompt, at)
  }

  #result(
    block: Fields,
    outcome: Fields | undefined,
    denied: boolean,
    at: number | undefined,
  ): void {
    const id = text(block["tool_use_id"])
    const call = id === undefined ? undefined : this.#calls.get(id)
    if (id === undefined || call === undefined) return
    this.#calls.delete(id)
    const failed = block["is_error"] === true
    if (this.#subagents.has(id)) {
      this.#agentAnswered(id, denied ? "denied" : failed ? "failed" : "answered", outcome, at)
      return
    }
    if (failed) return
    switch (call.name) {
      case "TaskStop":
        this.#stopped(call.stops, outcome, at)
        break
      case "SendMessage":
        this.#resumed(id, outcome, at)
        break
    }
  }

  #agentAnswered(
    id: string,
    answer: "answered" | "denied" | "failed",
    outcome: Fields | undefined,
    at: number | undefined,
  ): void {
    if (answer !== "answered") {
      this.#mark(
        this.#subagents.end(id, answer === "denied" ? "incomplete" : "failed", at, {}, { at }),
      )
      return
    }
    const agentId = text(outcome?.["agentId"]) ?? text(outcome?.["taskId"])
    if (agentId !== undefined) rememberBoundedEntry(this.#agents, agentId, id, WORK_ROWS_MAX)
    if (outcome?.["status"] !== "completed") return
    this.#mark(
      this.#subagents.end(
        id,
        "completed",
        at,
        {
          agent: text(outcome["agentType"]),
          toolCount: count(outcome["totalToolUseCount"]),
        },
        { at },
      ),
    )
  }

  #notified(prompt: string, at: number | undefined, queued = false): void {
    if (!prompt.includes(NOTIFICATION_OPEN)) return
    for (const notification of prompt.split(NOTIFICATION_OPEN).slice(1)) {
      const named = NOTIFIED_TOOL_USE.exec(notification)?.[1]?.trim()
      const id =
        named === undefined
          ? this.#agents.get(NOTIFIED_TASK.exec(notification)?.[1]?.trim() ?? "")
          : this.#subagents.has(named)
            ? named
            : this.#resumes.get(named)
      const state = NOTIFIED_ENDS.get(NOTIFIED_STATUS.exec(notification)?.[1]?.trim() ?? "")
      if (id === undefined || state === undefined || !this.#subagents.has(id)) continue
      const element = notification.split(NOTIFICATION_CLOSE, 1)[0] ?? notification
      const notice = createHash("sha256").update(element).digest("base64")
      const news = named === undefined ? queued : !this.#notices.has(notice)
      if (news) {
        if (named !== undefined) rememberBounded(this.#notices, notice, WORK_ROWS_MAX)
        const toolUses = [...notification.matchAll(NOTIFIED_TOOL_USES)].at(-1)?.[1]
        const detail = { toolCount: toolUses === undefined ? undefined : count(Number(toolUses)) }
        if (state === "incomplete") rememberBounded(this.#halted, id, WORK_ROWS_MAX)
        const record = state === "incomplete" ? undefined : { at }
        this.#mark(this.#subagents.end(id, state, at, detail, record))
      }
      if (queued) this.#subagents.queued(id)
      else this.#subagents.delivered(id)
    }
  }

  #stopped(stops: string | undefined, outcome: Fields | undefined, at: number | undefined): void {
    const taskId = text(outcome?.["task_id"]) ?? stops
    const id = taskId === undefined ? undefined : this.#agents.get(taskId)
    if (id === undefined) return
    rememberBounded(this.#halted, id, WORK_ROWS_MAX)
    if (!this.#subagents.ended(id)) this.#mark(this.#subagents.end(id, "incomplete", at))
  }

  #resumed(useId: string, outcome: Fields | undefined, at: number | undefined): void {
    if (outcome?.["success"] !== true) return
    const agentId = text(outcome["resumedAgentId"])
    const id = agentId === undefined ? undefined : this.#agents.get(agentId)
    const launch = id === undefined ? undefined : this.#launches.get(id)
    if (id === undefined || launch === undefined) return
    rememberBoundedEntry(this.#resumes, useId, id, WORK_ROWS_MAX)
    this.#halted.delete(id)
    const record = { at }
    this.#mark(
      this.#subagents.start(id, { ...launch, at }, record) || this.#subagents.run(id, at, record),
    )
  }
}
