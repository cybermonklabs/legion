import {
  AGENT_STREAM_TOOL_LIMITS,
  type AgentStreamDiff,
  type AgentStreamDiffHunk,
  type AgentStreamDiffLine,
  type AgentStreamPlanEntry,
  type AgentStreamPlanStatus,
  type AgentStreamQuestion,
  type AgentStreamStartedChild,
  type AgentStreamToolCallView,
  type AgentStreamToolKind,
  type AgentStreamToolResultView,
  agentStreamChildrenView,
  agentStreamFirstLine,
  agentStreamQuestion,
  agentStreamQuestionView,
  capAgentStreamDiff,
  capAgentStreamLine,
  capAgentStreamPlan,
  capAgentStreamText,
} from "@legion/contracts"
import type {
  AgentStreamHostImage,
  AgentStreamToolCallFields,
  AgentStreamToolDescriber,
} from "@legion/pi-shared/agent-stream"
import type { AgentWorkResult } from "@legion/pi-shared/agent-work"
import { rememberBoundedEntry } from "@legion/pi-shared/bounded-set"

const PLAN_CALLS_MAX = 512

const KINDS: Readonly<Record<string, AgentStreamToolKind>> = {
  Agent: "subagent",
  AskUserQuestion: "question",
  Bash: "execute",
  Edit: "edit",
  Glob: "search",
  Grep: "search",
  MultiEdit: "edit",
  NotebookEdit: "edit",
  Read: "read",
  SendMessage: "subagent",
  Task: "subagent",
  TaskCreate: "plan",
  TaskGet: "plan",
  TaskList: "plan",
  TaskUpdate: "plan",
  TodoWrite: "plan",
  WebFetch: "fetch",
  WebSearch: "fetch",
  Write: "edit",
}

export function isClaudeSubagentTool(name: string | undefined): boolean {
  return name === "Agent" || name === "Task"
}

export const CLAUDE_MONITOR_TOOL = "Monitor"

export function claudeToolKind(name: string | undefined): AgentStreamToolKind {
  return name !== undefined && Object.hasOwn(KINDS, name) ? (KINDS[name] ?? "other") : "other"
}

export function fieldsOf(value: unknown): Record<string, unknown> | undefined {
  return typeof value === "object" && value !== null && !Array.isArray(value)
    ? (value as Record<string, unknown>)
    : undefined
}

export function stringOf(value: unknown): string | undefined {
  return typeof value === "string" && value !== "" ? value : undefined
}

export function firstLine(value: unknown): string | undefined {
  return typeof value === "string" ? agentStreamFirstLine(value) || undefined : undefined
}

export function claudePlanStatus(value: unknown): AgentStreamPlanStatus | undefined {
  return value === "pending" || value === "in_progress" || value === "completed" ? value : undefined
}

export function planEntry(entry: {
  readonly id?: string | undefined
  readonly content: string
  readonly status: AgentStreamPlanStatus
  readonly activeForm?: string | undefined
}): AgentStreamPlanEntry {
  return {
    ...(entry.id === undefined ? {} : { id: entry.id }),
    content: entry.content,
    status: entry.status,
    ...(entry.activeForm === undefined ? {} : { activeForm: entry.activeForm }),
  }
}

export function todoWriteEntries(input: unknown): AgentStreamPlanEntry[] | undefined {
  const todos = fieldsOf(input)?.["todos"]
  if (!Array.isArray(todos)) return undefined
  return todos.flatMap((todo) => {
    const item = fieldsOf(todo)
    const content = stringOf(item?.["content"])
    const status = claudePlanStatus(item?.["status"])
    if (content === undefined || status === undefined) return []
    return [planEntry({ activeForm: stringOf(item?.["activeForm"]), content, status })]
  })
}

function linesOf(text: string): string[] {
  if (text === "") return []
  const split = text.split("\n")
  if (split.at(-1) === "") split.pop()
  return split
}

function replacementHunk(before: string, after: string): AgentStreamDiffHunk {
  const old = linesOf(before)
  const next = linesOf(after)
  let head = 0
  while (head < old.length && head < next.length && old[head] === next[head]) head += 1
  let tail = 0
  while (
    tail < old.length - head &&
    tail < next.length - head &&
    old[old.length - 1 - tail] === next[next.length - 1 - tail]
  ) {
    tail += 1
  }
  const context = (text: string): AgentStreamDiffLine => ({ kind: "context", text })
  return {
    lines: [
      ...old.slice(0, head).map(context),
      ...old.slice(head, old.length - tail).map((text) => ({ kind: "removed" as const, text })),
      ...next.slice(head, next.length - tail).map((text) => ({ kind: "added" as const, text })),
      ...old.slice(old.length - tail).map(context),
    ],
    newStart: 1,
    oldStart: 1,
  }
}

function argumentDiff(path: string, input: Record<string, unknown>): AgentStreamDiff | undefined {
  const replacements = Array.isArray(input["edits"]) ? input["edits"] : [input]
  const hunks: AgentStreamDiffHunk[] = []
  for (const replacement of replacements) {
    const edit = fieldsOf(replacement)
    const before = edit?.["old_string"]
    const after = edit?.["new_string"]
    if (typeof before !== "string" || typeof after !== "string") return undefined
    hunks.push(replacementHunk(before, after))
  }
  return capAgentStreamDiff([{ hunks, path }])
}

function questionOf(value: unknown): AgentStreamQuestion | undefined {
  const asked = fieldsOf(value)
  const question = stringOf(asked?.["question"])
  if (asked === undefined || question === undefined) return undefined
  const options = Array.isArray(asked["options"]) ? asked["options"] : []
  return agentStreamQuestion({
    choices: options.flatMap(
      (option) => stringOf(fieldsOf(option)?.["label"]) ?? stringOf(option) ?? [],
    ),
    multiple: typeof asked["multiSelect"] === "boolean" ? asked["multiSelect"] : undefined,
    question,
  })
}

export function claudeCallFields(
  name: string,
  args: unknown,
): Pick<AgentStreamToolCallFields, "kind" | "title" | "view"> {
  const kind = claudeToolKind(name)
  const input = fieldsOf(args)
  if (input === undefined) return { kind }
  const titled = (
    title: string | undefined,
    view?: AgentStreamToolCallView,
  ): Pick<AgentStreamToolCallFields, "kind" | "title" | "view"> => ({
    kind,
    ...(title === undefined ? {} : { title }),
    ...(view === undefined ? {} : { view }),
  })
  switch (name) {
    case "Read": {
      const path = stringOf(input["file_path"])
      if (path === undefined) return { kind }
      const [from, limit] = [input["offset"], input["limit"]].map((value) =>
        typeof value === "number" && Number.isSafeInteger(value) && value > 0 ? value : undefined,
      )
      return titled(path, {
        kind: "read",
        path: capAgentStreamLine(path),
        ...(from === undefined ? {} : { line: from }),
        ...(limit === undefined ? {} : { limit }),
      })
    }
    case "Write":
    case "Edit":
    case "MultiEdit":
    case "NotebookEdit": {
      const path = stringOf(input[name === "NotebookEdit" ? "notebook_path" : "file_path"])
      if (path === undefined) return { kind }
      const diff = name === "Edit" || name === "MultiEdit" ? argumentDiff(path, input) : undefined
      return titled(path, {
        kind: "edit",
        path: capAgentStreamLine(path),
        ...(diff === undefined ? {} : { diff }),
      })
    }
    case "Bash": {
      const command = stringOf(input["command"])
      if (command === undefined) return { kind }
      return titled(firstLine(input["description"]) ?? firstLine(command), {
        command: capAgentStreamLine(command),
        kind: "execute",
      })
    }
    case "Grep":
    case "Glob": {
      const pattern = stringOf(input["pattern"])
      if (pattern === undefined) return { kind }
      const path = stringOf(input["path"])
      return titled(firstLine(pattern), {
        kind: "search",
        query: capAgentStreamLine(pattern),
        ...(path === undefined ? {} : { path: capAgentStreamLine(path) }),
      })
    }
    case "WebFetch":
    case "WebSearch": {
      const url = stringOf(input[name === "WebFetch" ? "url" : "query"])
      return url === undefined
        ? { kind }
        : titled(firstLine(url), { kind: "fetch", url: capAgentStreamLine(url) })
    }
    case "TodoWrite": {
      const entries = todoWriteEntries(input)
      return titled(undefined, {
        kind: "plan",
        ...(entries === undefined ? {} : { plan: capAgentStreamPlan(entries) }),
      })
    }
    case "TaskCreate":
    case "TaskUpdate":
    case "TaskList":
    case "TaskGet":
      return titled(firstLine(input["subject"]), { kind: "plan" })
    case "Task":
    case "Agent": {
      const title = firstLine(input["description"]) ?? firstLine(input["prompt"])
      if (title === undefined) return { kind }
      const agent = stringOf(input["subagent_type"])
      return titled(title, {
        kind: "subagent",
        tasks: [
          {
            title: capAgentStreamText(title, AGENT_STREAM_TOOL_LIMITS.entryChars),
            ...(agent === undefined ? {} : { agent: capAgentStreamLine(agent) }),
          },
        ],
      })
    }
    case "SendMessage":
      return titled(firstLine(input["summary"]) ?? firstLine(input["message"]))
    case "AskUserQuestion": {
      const asked = Array.isArray(input["questions"]) ? input["questions"] : []
      const view = agentStreamQuestionView(asked.flatMap((value) => questionOf(value) ?? []))
      return view === undefined ? { kind } : titled(firstLine(view.question.question), view)
    }
    default:
      return { kind }
  }
}

function patchHunk(value: unknown): AgentStreamDiffHunk | undefined {
  const hunk = fieldsOf(value)
  const { lines, newStart, oldStart } = hunk ?? {}
  const count = (start: unknown): start is number =>
    typeof start === "number" && Number.isSafeInteger(start) && start >= 0
  if (!count(oldStart) || !count(newStart) || !Array.isArray(lines)) return undefined
  const kinds = { " ": "context", "+": "added", "-": "removed" } as const
  return {
    lines: lines.flatMap((text) => {
      if (typeof text !== "string") return []
      const lead = text[0]
      return lead === " " || lead === "+" || lead === "-"
        ? [{ kind: kinds[lead], text: text.slice(1) }]
        : []
    }),
    newStart,
    oldStart,
  }
}

export function claudeResultView(
  toolName: string | undefined,
  toolUseResult: unknown,
): AgentStreamToolResultView | undefined {
  const record = fieldsOf(toolUseResult)
  if (record === undefined) return undefined
  switch (claudeToolKind(toolName)) {
    case "edit": {
      const path = stringOf(record["filePath"])
      const patch = record["structuredPatch"]
      if (path === undefined || !Array.isArray(patch)) return undefined
      const hunks = patch.flatMap((hunk) => patchHunk(hunk) ?? [])
      const diff = capAgentStreamDiff([{ hunks, path }])
      return diff === undefined ? undefined : { diff, kind: "edit" }
    }
    case "subagent": {
      const agentId = isClaudeSubagentTool(toolName) ? stringOf(record["agentId"]) : undefined
      return agentId === undefined ? undefined : agentStreamChildrenView([agentId])
    }
    default:
      return undefined
  }
}

export interface ClaudeImageRow {
  readonly agentId?: string
  readonly uuid: string
}

export function claudeImages(
  row: ClaudeImageRow,
  toolCallId: string | undefined,
  content: unknown,
): AgentStreamHostImage[] | undefined {
  if (!Array.isArray(content)) return undefined
  const at = row.agentId === undefined ? row.uuid : `s:${row.agentId}:${row.uuid}`
  const images: AgentStreamHostImage[] = []
  for (const value of content) {
    const source = imageSource(value)
    if (source === undefined) continue
    const { data, mimeType } = source
    const padding = data.endsWith("==") ? 2 : data.endsWith("=") ? 1 : 0
    images.push({
      bytes: Math.max(0, Math.floor((data.length * 3) / 4) - padding),
      locator: `${at}:${toolCallId ?? ""}:${images.length}`,
      mimeType,
    })
  }
  return images.length === 0 ? undefined : images
}

export function readClaudeImageLocator(locator: string):
  | {
      readonly row: ClaudeImageRow
      readonly toolCallId: string | undefined
      readonly index: number
    }
  | undefined {
  const parts = locator.split(":")
  const agentId = parts[0] === "s" ? parts[1] : undefined
  const [uuid, toolCallId, indexText, ...extra] = agentId === undefined ? parts : parts.slice(2)
  const index = Number(indexText)
  if (
    agentId === "" ||
    uuid === undefined ||
    uuid === "" ||
    toolCallId === undefined ||
    extra.length > 0 ||
    !Number.isSafeInteger(index) ||
    index < 0 ||
    String(index) !== indexText
  ) {
    return undefined
  }
  return {
    index,
    row: agentId === undefined ? { uuid } : { agentId, uuid },
    toolCallId: toolCallId === "" ? undefined : toolCallId,
  }
}

export function imageSource(value: unknown): { data: string; mimeType: string } | undefined {
  const block = fieldsOf(value)
  if (block?.["type"] !== "image") return undefined
  const source = fieldsOf(block["source"])
  const data = source?.["data"]
  const mimeType = stringOf(source?.["media_type"])
  return source?.["type"] === "base64" && typeof data === "string" && mimeType !== undefined
    ? { data, mimeType }
    : undefined
}

export function holdsImage(content: readonly unknown[]): boolean {
  return content.some((value) => {
    if (imageSource(value) !== undefined) return true
    const inner = fieldsOf(value)?.["content"]
    return Array.isArray(inner) && inner.some((block) => imageSource(block) !== undefined)
  })
}

export interface ClaudeToolRecords {
  readonly resultView: (toolCallId: string) => AgentStreamToolResultView | undefined
  readonly planView: (
    toolCallId: string,
    call?: { readonly name: string; readonly input: unknown },
  ) => AgentStreamToolResultView | undefined
  readonly result: (toolCallId: string, own: AgentWorkResult) => AgentWorkResult
  readonly startedChild: (id: string) => AgentStreamStartedChild | undefined
  readonly callStartedAt: (toolCallId: string) => number | undefined
  readonly resultEndedAt: (toolCallId: string) => number | undefined
}

interface DescribedMessage {
  readonly timestamp?: unknown
  readonly toolCallId?: unknown
  readonly toolName?: unknown
  readonly isError?: unknown
  readonly resultView?: AgentStreamToolResultView
  readonly images?: readonly AgentStreamHostImage[]
}

export function claudeToolDescriber(records: ClaudeToolRecords): AgentStreamToolDescriber {
  const at = (message: DescribedMessage): number | undefined =>
    typeof message.timestamp === "number" && Number.isFinite(message.timestamp)
      ? message.timestamp
      : undefined
  const planCalls = new Map<string, { readonly name: string; readonly input: unknown }>()
  return {
    call: (call, _message, streaming) => {
      const read = fieldsOf(call.part)?.["startedAt"]
      const started = typeof read === "number" ? read : records.callStartedAt(call.id)
      if (claudeToolKind(call.name) === "plan") {
        rememberBoundedEntry(
          planCalls,
          call.id,
          { input: call.arguments, name: call.name },
          PLAN_CALLS_MAX,
        )
      }
      return {
        ...claudeCallFields(call.name, call.arguments),
        status: streaming ? "pending" : "in_progress",
        ...(started === undefined ? {} : { startedAt: started }),
      }
    },
    result: (raw) => {
      const message = raw as DescribedMessage
      const toolCallId = typeof message.toolCallId === "string" ? message.toolCallId : undefined
      const toolName = typeof message.toolName === "string" ? message.toolName : undefined
      const recorded =
        toolCallId === undefined
          ? undefined
          : claudeToolKind(toolName) === "plan"
            ? records.planView(
                toolCallId,
                message.isError === true ? undefined : planCalls.get(toolCallId),
              )
            : (message.resultView ?? records.resultView(toolCallId))
      const view =
        recorded?.kind === "subagent"
          ? { ...recorded, ...agentStreamChildrenView(recorded.children, records.startedChild) }
          : recorded
      const ended =
        (toolCallId === undefined ? undefined : records.resultEndedAt(toolCallId)) ?? at(message)
      const own: AgentWorkResult = {
        status: message.isError === true ? "failed" : "completed",
        ...(ended === undefined ? {} : { endedAt: ended }),
      }
      const { endedAt, status } = toolCallId === undefined ? own : records.result(toolCallId, own)
      return {
        status,
        ...(endedAt === undefined ? {} : { endedAt }),
        ...(view === undefined ? {} : { view }),
        ...(message.images === undefined ? {} : { images: message.images }),
      }
    },
    images: (raw) => (raw as DescribedMessage).images,
  }
}
