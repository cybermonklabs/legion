import {
  AGENT_STREAM_LIMITS,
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
  agentStreamPlan,
  agentStreamPlanUpdate,
} from "@legion/pi-shared/agent-stream-tools"
import { fields, firstLine, text } from "../agent-work"
import { rememberBoundedEntry } from "../bounded-set"
import type { CodexFileChange, CodexTranscriptEvent } from "./codex-transcript"
import { planOf } from "./codex-work"

export const CODEX_CALLS_KEPT = AGENT_STREAM_LIMITS.historyMessages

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

export class CodexToolFacts {
  readonly #calls = new Map<string, CodexCallFacts>()
  #plan: readonly AgentStreamPlanEntry[] = []

  event(event: CodexTranscriptEvent): void {
    if (event.kind === "tool-call") this.#called(event)
    else if (event.kind === "tool-item") this.#ran(event)
  }

  get(callId: string): CodexCallFacts | undefined {
    return this.#calls.get(callId)
  }

  clear(): void {
    this.#calls.clear()
    this.#plan = []
  }

  #called(event: Extract<CodexTranscriptEvent, { kind: "tool-call" }>): void {
    const known = this.#calls.get(event.callId)
    if (known?.name === event.name && known.namespace === event.namespace) return
    const after =
      codexToolKind(event.name, event.namespace) === "plan" ? planOf(event.arguments) : undefined
    const plan = after === undefined ? undefined : { after, before: this.#plan }
    if (after !== undefined) this.#plan = after
    this.#calls.delete(event.callId)
    rememberBoundedEntry(
      this.#calls,
      event.callId,
      { name: event.name, namespace: event.namespace, ...(plan === undefined ? {} : { plan }) },
      CODEX_CALLS_KEPT,
    )
  }

  #ran(event: Extract<CodexTranscriptEvent, { kind: "tool-item" }>): void {
    const known = this.#calls.get(event.callId)
    if (known === undefined) return
    const diff = event.changes === undefined ? undefined : changeDiff(event.changes)
    this.#calls.set(event.callId, {
      ...known,
      ...(event.startedAt === undefined ? {} : { startedAt: event.startedAt }),
      ...(event.endedAt === undefined ? {} : { endedAt: event.endedAt }),
      ...(event.exitCode === undefined ? {} : { exitCode: event.exitCode }),
      ...(diff === undefined ? {} : { diff }),
    })
  }
}

const PATCH_HEADER = /^\*\*\* (?:Add|Update|Delete) File: (.+)$/m

function commandLine(argv: unknown): string | undefined {
  if (!Array.isArray(argv) || !argv.every((arg) => typeof arg === "string")) return undefined
  const [, flag, script] = argv
  if (argv.length === 3 && (flag === "-c" || flag === "-lc")) return text(script)
  return text(argv.join(" "))
}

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
  facts: CodexCallFacts,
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
    case "plan":
      return facts.plan === undefined
        ? { kind: "plan" }
        : { kind: "plan", plan: agentStreamPlan(facts.plan.after) }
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
      const view = callView(kind, name, args, found)
      return { kind, ...(view === undefined ? {} : { view }) }
    },
    result: ({ isError, toolCallId, toolName }) => {
      const found = facts(toolCallId, toolName)
      if (found === undefined) return {}
      const view = resultView(codexToolKind(found.name, found.namespace), found, isError)
      return {
        ...(found.endedAt === undefined ? {} : { endedAt: found.endedAt }),
        ...(view === undefined ? {} : { view }),
      }
    },
    started: (callId) => lookup(callId)?.startedAt,
  }
}
