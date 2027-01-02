import {
  type AgentStreamDiff,
  type AgentStreamDiffFile,
  type AgentStreamDiffHunk,
  type AgentStreamDiffLine,
  type AgentStreamPlanEntry,
  type AgentStreamToolCallView,
  type AgentStreamToolKind,
  type AgentStreamToolResultView,
  capAgentStreamDiff,
  capAgentStreamToolText,
} from "@legion/contracts"
import {
  type AgentStreamToolDescriber,
  type AgentStreamWorkEnd,
  agentStreamPlan,
  agentStreamPlanUpdate,
} from "@legion/pi-shared/agent-stream-tools"
import { fields, firstLine, planFinished, text } from "../agent-work"
import { rememberBoundedEntry } from "../bounded-set"
import type { CodexNestedCall } from "./codex-rows"
import {
  type CodexFileChange,
  type CodexTranscriptEvent,
  commandLine,
  PROCESS_RUNNING,
} from "./codex-transcript"
import { planOf } from "./codex-work"

export const CODEX_CALLS_KEPT = 16_384
export const CODEX_DETAILS_KEPT = 256

const DEFAULT_NAMESPACES: ReadonlySet<string | undefined> = new Set([undefined, "", "functions"])

const SUBAGENT_NAMESPACES: ReadonlySet<string | undefined> = new Set([
  "collaboration",
  "multi_agent_v1",
])

const SUBAGENT_TOOLS: ReadonlySet<string> = new Set([
  "close_agent",
  "followup_task",
  "interrupt_agent",
  "list_agents",
  "resume_agent",
  "send_input",
  "send_message",
  "spawn_agent",
  "wait_agent",
])

const KINDS: Readonly<Record<string, AgentStreamToolKind>> = {
  apply_patch: "edit",
  exec: "execute",
  exec_command: "execute",
  local_shell: "execute",
  tool_search: "search",
  update_plan: "plan",
  view_image: "read",
  web_search: "fetch",
  write_stdin: "execute",
}

export function codexToolKind(name: string, namespace: string | undefined): AgentStreamToolKind {
  if (SUBAGENT_NAMESPACES.has(namespace)) return SUBAGENT_TOOLS.has(name) ? "subagent" : "other"
  if (!DEFAULT_NAMESPACES.has(namespace)) return "other"
  if (SUBAGENT_TOOLS.has(name)) return "subagent"
  return (Object.hasOwn(KINDS, name) && KINDS[name]) || "other"
}

interface PlanUpdate {
  readonly before: readonly AgentStreamPlanEntry[]
  readonly after: readonly AgentStreamPlanEntry[]
}

export interface CodexCallFacts {
  readonly name: string
  readonly namespace: string | undefined
  readonly plan?: PlanUpdate
  readonly startedAt?: number
  readonly endedAt?: number
  readonly exitCode?: number
  readonly ran?: boolean
  readonly recordedAt?: number
  readonly diff?: AgentStreamDiff
}

const HUNK_HEADER = /^@@ -(\d+)(?:,\d+)? \+(\d+)(?:,\d+)? @@/

function contentLines(content: string): string[] {
  const lines = content.split("\n")
  if (lines.at(-1) === "") lines.pop()
  return lines
}

function unifiedHunks(diff: string): AgentStreamDiffHunk[] {
  const hunks: { oldStart: number; newStart: number; lines: AgentStreamDiffLine[] }[] = []
  for (const line of contentLines(diff)) {
    const header = HUNK_HEADER.exec(line)
    if (header !== null) {
      hunks.push({ lines: [], newStart: Number(header[2]), oldStart: Number(header[1]) })
      continue
    }
    const hunk = hunks.at(-1)
    const mark = line[0]
    const kind = mark === "+" ? "added" : mark === "-" ? "removed" : mark === " " ? "context" : null
    if (hunk !== undefined && kind !== null) hunk.lines.push({ kind, text: line.slice(1) })
  }
  return hunks
}

function changeDiff(changes: readonly CodexFileChange[]): AgentStreamDiff | undefined {
  return capAgentStreamDiff(
    changes.map(({ change, path, text: written }): AgentStreamDiffFile => {
      if (change === "update") return { hunks: unifiedHunks(written), path }
      const kind = change === "add" ? "added" : "removed"
      const lines = contentLines(written).map((line): AgentStreamDiffLine => ({ kind, text: line }))
      return {
        hunks: [{ lines, newStart: change === "add" ? 1 : 0, oldStart: change === "add" ? 0 : 1 }],
        path,
      }
    }),
  )
}

type CodexCallDetails = Pick<CodexCallFacts, "plan" | "diff">

export class CodexToolFacts {
  readonly #calls = new Map<string, Omit<CodexCallFacts, keyof CodexCallDetails>>()
  readonly #details = new Map<string, CodexCallDetails>()
  #plan: readonly AgentStreamPlanEntry[] = []

  event(event: CodexTranscriptEvent): void {
    if (event.kind === "tool-call") this.#called(event)
    else if (event.kind === "tool-item") this.#ran(event)
    else if (event.kind === "turn-started" && planFinished(this.#plan)) this.#plan = []
  }

  nested(event: CodexNestedCall): void {
    const { call, callId } = event
    this.#calls.delete(callId)
    this.#details.delete(callId)
    rememberBoundedEntry(
      this.#calls,
      callId,
      { name: call.name, namespace: call.namespace },
      CODEX_CALLS_KEPT,
    )
    this.#ran(event)
  }

  get(callId: string): CodexCallFacts | undefined {
    const known = this.#calls.get(callId)
    if (known === undefined) return undefined
    const details = this.#details.get(callId)
    return details === undefined ? known : { ...known, ...details }
  }

  clear(): void {
    this.#calls.clear()
    this.#details.clear()
    this.#plan = []
  }

  #detail(callId: string, details: CodexCallDetails): void {
    const known = this.#details.get(callId)
    this.#details.delete(callId)
    rememberBoundedEntry(this.#details, callId, { ...known, ...details }, CODEX_DETAILS_KEPT)
  }

  #called(event: Extract<CodexTranscriptEvent, { kind: "tool-call" }>): void {
    const known = this.#calls.get(event.callId)
    if (known?.name === event.name && known.namespace === event.namespace) return
    const after =
      codexToolKind(event.name, event.namespace) === "plan" ? planOf(event.arguments) : undefined
    const plan = after === undefined ? undefined : { after, before: this.#plan }
    if (after !== undefined) this.#plan = after
    this.#calls.delete(event.callId)
    this.#details.delete(event.callId)
    rememberBoundedEntry(
      this.#calls,
      event.callId,
      { name: event.name, namespace: event.namespace },
      CODEX_CALLS_KEPT,
    )
    if (plan !== undefined) this.#detail(event.callId, { plan })
  }

  #ran(event: Extract<CodexTranscriptEvent, { kind: "tool-item" }>): void {
    const known = this.#calls.get(event.callId)
    if (known === undefined) return
    const diff = event.changes === undefined ? undefined : changeDiff(event.changes)
    this.#calls.set(event.callId, {
      ...known,
      ran: event.exitCode !== CODEX_ENDED_IT,
      recordedAt: event.at,
      ...(event.startedAt === undefined ? {} : { startedAt: event.startedAt }),
      ...(event.endedAt === undefined ? {} : { endedAt: event.endedAt }),
      ...(event.exitCode === undefined ? {} : { exitCode: event.exitCode }),
    })
    if (diff !== undefined) this.#detail(event.callId, { diff })
  }
}

const PATCH_HEADER = /^\*\*\* (?:Add|Update|Delete) File: (.+)$/m

function execute(command: string | undefined, cwd: unknown): AgentStreamToolCallView | undefined {
  if (command === undefined) return undefined
  const directory = text(cwd)
  return {
    command: capAgentStreamToolText(command),
    kind: "execute",
    ...(directory === undefined ? {} : { cwd: capAgentStreamToolText(directory) }),
  }
}

function callView(
  kind: AgentStreamToolKind,
  name: string,
  args: unknown,
): AgentStreamToolCallView | undefined {
  const given = fields(args)
  switch (kind) {
    case "execute":
      if (name === "exec") return execute(text(args), undefined)
      if (name === "local_shell") {
        return execute(commandLine(given?.["command"]), given?.["working_directory"])
      }
      return name === "exec_command" ? execute(text(given?.["cmd"]), given?.["workdir"]) : undefined
    case "edit": {
      const patch = typeof args === "string" ? args : text(given?.["input"])
      const path = text(patch === undefined ? undefined : PATCH_HEADER.exec(patch)?.[1]?.trim())
      return path === undefined ? undefined : { kind: "edit", path: capAgentStreamToolText(path) }
    }
    case "plan": {
      const entries = planOf(typeof args === "string" ? args : JSON.stringify(args ?? null))
      return entries === undefined
        ? { kind: "plan" }
        : { kind: "plan", plan: agentStreamPlan(entries) }
    }
    case "subagent": {
      if (name !== "spawn_agent") return undefined
      const task = firstLine(given?.["task_name"]) ?? firstLine(given?.["message"])
      if (task === undefined) return undefined
      const agent = text(given?.["agent_type"])
      return {
        kind: "subagent",
        tasks: [
          {
            title: capAgentStreamToolText(task),
            ...(agent === undefined ? {} : { agent: capAgentStreamToolText(agent) }),
          },
        ],
      }
    }
    case "fetch": {
      const query = text(given?.["query"])
      const url = text(given?.["url"])
      if (url !== undefined) {
        return {
          kind: "fetch",
          url: capAgentStreamToolText(url),
          ...(query === undefined ? {} : { query: capAgentStreamToolText(query) }),
        }
      }
      return query === undefined
        ? undefined
        : { kind: "fetch", query: capAgentStreamToolText(query) }
    }
    case "search": {
      const query = text(fields(given?.["arguments"])?.["query"])
      return query === undefined
        ? undefined
        : { kind: "search", query: capAgentStreamToolText(query) }
    }
    case "read": {
      const path = text(given?.["path"])
      return path === undefined ? undefined : { kind: "read", path: capAgentStreamToolText(path) }
    }
    default:
      return undefined
  }
}

function resultView(
  kind: AgentStreamToolKind,
  facts: CodexCallFacts,
  failed: boolean,
): AgentStreamToolResultView | undefined {
  switch (kind) {
    case "execute":
      return facts.exitCode === undefined ? undefined : { exitCode: facts.exitCode, kind }
    case "edit":
      return facts.diff === undefined ? undefined : { diff: facts.diff, kind }
    case "plan":
      return facts.plan === undefined || failed
        ? undefined
        : agentStreamPlanUpdate(facts.plan.before, facts.plan.after)
    default:
      return undefined
  }
}

const CODEX_ENDED_IT = -1

const STOPPED_OUTPUT =
  /^(?:aborted by user after \d+\.\ds|Wall time: \d+\.\d seconds\naborted by user|aborted before dispatch)$/

function resultText(content: unknown): string {
  const output = Array.isArray(content) && content.length === 1 ? content[0] : undefined
  return text(fields(output)?.["text"]) ?? ""
}

export function codexCommandEnd(
  callId: string,
  facts: CodexCallFacts | undefined,
  resultAt: number,
): AgentStreamWorkEnd | undefined {
  if (facts?.recordedAt === undefined) return undefined
  return {
    at: Math.max(facts.recordedAt, resultAt),
    id: callId,
    status: facts.exitCode === 0 ? "completed" : "failed",
    ...(facts.endedAt === undefined ? {} : { endedAt: facts.endedAt }),
  }
}

export function codexToolDescriber(
  lookup: (callId: string) => CodexCallFacts | undefined,
): AgentStreamToolDescriber {
  const facts = (callId: string, name: string): CodexCallFacts | undefined => {
    const found = lookup(callId)
    return found?.name === name ? found : undefined
  }
  return {
    call: ({ arguments: args, id, name }) => {
      const found = facts(id, name)
      if (found === undefined) return {}
      const kind = codexToolKind(found.name, found.namespace)
      const view = callView(kind, name, args)
      return { kind, ...(view === undefined ? {} : { view }) }
    },
    result: ({ content, isError, toolCallId, toolName }) => {
      const found = facts(toolCallId, toolName)
      const stopped =
        found !== undefined && found.ran !== true && STOPPED_OUTPUT.test(resultText(content))
      const view =
        found === undefined
          ? undefined
          : resultView(codexToolKind(found.name, found.namespace), found, isError)
      return {
        ...(stopped && { status: "incomplete" as const }),
        ...(found?.endedAt === undefined ? {} : { endedAt: found.endedAt }),
        ...(view === undefined ? {} : { view }),
      }
    },
    work: ({ content, timestamp, toolCallId, toolName }) => {
      const found = facts(toolCallId, toolName)
      if (
        found === undefined ||
        found.name !== "exec_command" ||
        codexToolKind(found.name, found.namespace) !== "execute" ||
        !PROCESS_RUNNING.test(resultText(content))
      ) {
        return {}
      }
      const end =
        typeof timestamp === "number" ? codexCommandEnd(toolCallId, found, timestamp) : undefined
      return { work: [toolCallId], ...(end === undefined ? {} : { ends: [end] }) }
    },
    started: (callId) => lookup(callId)?.startedAt,
  }
}
