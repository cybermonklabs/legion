import {
  AGENT_STREAM_TOOL_LIMITS,
  type AgentStreamDiffHunk,
  type AgentStreamDiffLine,
  type AgentStreamQuestion,
  type AgentStreamToolCallView,
  type AgentStreamToolKind,
  type AgentStreamToolResultView,
  capAgentStreamDiff,
  capAgentStreamList,
  capAgentStreamToolText,
  readAgentStreamToolTime,
} from "@legion/contracts"
import {
  type AgentStreamToolDescriber,
  type AgentStreamToolOutcome,
  agentStreamPlan,
  agentStreamPlanUpdate,
} from "@legion/pi-shared/agent-stream-tools"
import { type Fields, fields, firstLine, text } from "./agent-work"
import { rememberBoundedEntry } from "./bounded-set"
import { type PlanUpdate, taskList, taskPlan, todoList } from "./claude-work"

export const CLAUDE_TOOL_RECORDS_MAX = 256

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

const DIFF_LINE_KINDS: Readonly<Record<string, AgentStreamDiffLine["kind"]>> = {
  " ": "context",
  "+": "added",
  "-": "removed",
}

export function claudeToolKind(name: string): AgentStreamToolKind {
  return (Object.hasOwn(KINDS, name) && KINDS[name]) || "other"
}

function rowOf(value: unknown): number | undefined {
  return typeof value === "number" && Number.isSafeInteger(value) && value > 0 ? value : undefined
}

function questionsOf(value: unknown): AgentStreamQuestion[] {
  if (!Array.isArray(value)) return []
  return value.flatMap((raw) => {
    const asked = fields(raw)
    const question = text(asked?.["question"])
    if (asked === undefined || question === undefined) return []
    const options = Array.isArray(asked["options"]) ? asked["options"] : []
    const choices = capAgentStreamList(
      options.flatMap((option) => text(fields(option)?.["label"]) ?? text(option) ?? []),
      AGENT_STREAM_TOOL_LIMITS.questionChoices,
    )
    return [
      {
        choices: choices.items.map(capAgentStreamToolText),
        question: capAgentStreamToolText(question),
        ...(asked["multiSelect"] === true && { multiple: true }),
        ...(choices.omitted !== undefined && { omitted: choices.omitted }),
      },
    ]
  })
}

function questionView(value: unknown): AgentStreamToolCallView | undefined {
  const asked = capAgentStreamList(questionsOf(value), AGENT_STREAM_TOOL_LIMITS.questions)
  const [question, ...more] = asked.items
  if (question === undefined) return undefined
  return {
    kind: "question",
    question,
    ...(more.length > 0 && { more }),
    ...(asked.omitted !== undefined && { omitted: asked.omitted }),
  }
}

function subagentView(input: Fields): AgentStreamToolCallView | undefined {
  const title = firstLine(input["description"]) ?? firstLine(input["prompt"])
  if (title === undefined) return undefined
  const agent = text(input["subagent_type"])
  return {
    kind: "subagent",
    tasks: [
      {
        title: capAgentStreamToolText(title),
        ...(agent !== undefined && { agent: capAgentStreamToolText(agent) }),
      },
    ],
  }
}

export function claudeCallView(name: string, raw: unknown): AgentStreamToolCallView | undefined {
  const input = fields(raw)
  if (input === undefined) return undefined
  const path = text(input["file_path"])
  switch (name) {
    case "Read": {
      if (path === undefined) return undefined
      const line = rowOf(input["offset"])
      const limit = rowOf(input["limit"])
      return {
        kind: "read",
        path: capAgentStreamToolText(path),
        ...(line !== undefined && { line }),
        ...(limit !== undefined && { limit }),
      }
    }
    case "Edit":
    case "MultiEdit":
    case "NotebookEdit":
    case "Write": {
      const edited = name === "NotebookEdit" ? text(input["notebook_path"]) : path
      return edited === undefined
        ? undefined
        : { kind: "edit", path: capAgentStreamToolText(edited) }
    }
    case "Bash": {
      const command = text(input["command"])
      return command === undefined
        ? undefined
        : { command: capAgentStreamToolText(command), kind: "execute" }
    }
    case "Glob":
    case "Grep": {
      const query = text(input["pattern"])
      if (query === undefined) return undefined
      const scope = text(input["path"])
      return {
        kind: "search",
        query: capAgentStreamToolText(query),
        ...(scope !== undefined && { path: capAgentStreamToolText(scope) }),
      }
    }
    case "WebFetch": {
      const url = text(input["url"])
      return url === undefined ? undefined : { kind: "fetch", url: capAgentStreamToolText(url) }
    }
    case "WebSearch": {
      const query = text(input["query"])
      return query === undefined
        ? undefined
        : { kind: "fetch", query: capAgentStreamToolText(query) }
    }
    case "TodoWrite": {
      const entries = todoList(input["todos"])
      return { kind: "plan", ...(entries !== undefined && { plan: agentStreamPlan(entries) }) }
    }
    case "TaskCreate":
    case "TaskGet":
    case "TaskList":
    case "TaskUpdate":
      return { kind: "plan" }
    case "Agent":
    case "Task":
      return subagentView(input)
    case "AskUserQuestion":
      return questionView(input["questions"])
    default:
      return undefined
  }
}

function patchHunk(value: unknown): AgentStreamDiffHunk | undefined {
  const hunk = fields(value)
  const lines = hunk?.["lines"]
  const oldStart = hunk?.["oldStart"]
  const newStart = hunk?.["newStart"]
  const at = (start: unknown): start is number =>
    typeof start === "number" && Number.isSafeInteger(start) && start >= 0
  if (!at(oldStart) || !at(newStart) || !Array.isArray(lines)) return undefined
  return {
    lines: lines.flatMap((line) => {
      if (typeof line !== "string") return []
      const kind = DIFF_LINE_KINDS[line.charAt(0)]
      return kind === undefined ? [] : [{ kind, text: line.slice(1) }]
    }),
    newStart,
    oldStart,
  }
}

const VIEW_TOOLS: Readonly<Record<string, readonly string[]>> = {
  edit: ["Edit", "MultiEdit", "NotebookEdit", "Write"],
  taskEdits: ["TaskCreate", "TaskUpdate"],
  tasks: ["TaskList"],
  todo: ["TodoWrite"],
}

function groupView(group: string, raw: unknown): AgentStreamToolResultView | undefined {
  const record = fields(raw)
  if (record === undefined) return undefined
  switch (group) {
    case "edit": {
      const path = text(record["filePath"])
      const patch = record["structuredPatch"]
      if (path === undefined || !Array.isArray(patch)) return undefined
      const diff = capAgentStreamDiff([
        { hunks: patch.flatMap((hunk) => patchHunk(hunk) ?? []), path },
      ])
      return diff === undefined ? undefined : { diff, kind: "edit" }
    }
    case "todo": {
      const after = todoList(record["newTodos"])
      return after === undefined
        ? undefined
        : agentStreamPlanUpdate(todoList(record["oldTodos"]) ?? [], after)
    }
    case "tasks": {
      const listed = taskList(record["tasks"])
      return listed === undefined
        ? undefined
        : { kind: "plan", plan: agentStreamPlan(taskPlan(listed)) }
    }
    default:
      return undefined
  }
}

function groupOf(name: string): string | undefined {
  for (const [group, names] of Object.entries(VIEW_TOOLS)) {
    if (names.includes(name)) return group
  }
  return undefined
}

export function claudeResultView(
  name: string,
  raw: unknown,
): AgentStreamToolResultView | undefined {
  const group = groupOf(name)
  return group === undefined ? undefined : groupView(group, raw)
}

export interface ClaudeToolRecord {
  readonly toolCallId: string
  readonly endedAt?: number
  readonly group?: string
  readonly view?: AgentStreamToolResultView
  readonly denied?: true
  readonly work?: string
  readonly subagent?: true
}

export function claudeToolRecord(
  row: Fields,
  planUpdate?: (toolCallId: string) => PlanUpdate | undefined,
): ClaudeToolRecord | undefined {
  if (row["type"] !== "user") return undefined
  const content = fields(row["message"])?.["content"]
  const results = Array.isArray(content)
    ? content.flatMap((block) => text(fields(block)?.["tool_use_id"]) ?? [])
    : []
  const toolCallId = results.length === 1 ? results[0] : undefined
  if (toolCallId === undefined) return undefined
  const denied = text(row["toolDenialKind"]) !== undefined
  const outcome = row["toolUseResult"]
  let described: { group: string; view: AgentStreamToolResultView } | undefined
  for (const group of Object.keys(VIEW_TOOLS)) {
    const view = groupView(group, outcome)
    if (view !== undefined) {
      described = { group, view }
      break
    }
  }
  const update = described === undefined ? planUpdate?.(toolCallId) : undefined
  if (update !== undefined) {
    described = { group: "taskEdits", view: agentStreamPlanUpdate(update.before, update.after) }
  }
  const stamp = text(row["timestamp"])
  const result = fields(outcome)
  const shell =
    typeof result?.["stdout"] === "string"
      ? text(result["backgroundTaskId"])
      : typeof result?.["timeoutMs"] === "number"
        ? text(result["taskId"])
        : undefined
  const subagent = result?.["status"] === "async_launched" && text(result["agentId"]) !== undefined
  const endedAt = stamp === undefined ? Number.NaN : Date.parse(stamp)
  return {
    ...(denied && { denied: true }),
    ...(Number.isFinite(endedAt) && { endedAt }),
    ...(described !== undefined && { group: described.group, view: described.view }),
    ...(shell !== undefined && { work: shell }),
    ...(subagent && { subagent: true, work: toolCallId }),
    toolCallId,
  }
}

export function claudeToolRecords(): {
  readonly clear: () => void
  readonly keep: (record: ClaudeToolRecord) => void
  readonly read: (toolCallId: string) => ClaudeToolRecord | undefined
} {
  const kept = new Map<string, ClaudeToolRecord>()
  return {
    clear: () => kept.clear(),
    keep: (record) =>
      rememberBoundedEntry(kept, record.toolCallId, record, CLAUDE_TOOL_RECORDS_MAX),
    read: (toolCallId) => kept.get(toolCallId),
  }
}

export function claudeToolDescriber(
  live?: (toolCallId: string) => ClaudeToolRecord | undefined,
  startedAt?: () => number,
): AgentStreamToolDescriber {
  const records = ({ details, toolCallId }: AgentStreamToolOutcome) => {
    const kept = live?.(toolCallId)
    const held = fields(details) ?? kept
    if (held === undefined || held["toolCallId"] !== toolCallId) return undefined
    return { kept, record: held as unknown as ClaudeToolRecord }
  }
  return {
    call: ({ arguments: args, name }) => {
      const view = claudeCallView(name, args)
      return { kind: claudeToolKind(name), ...(view !== undefined && { view }) }
    },
    result: (outcome) => {
      const held = records(outcome)
      if (held === undefined) return {}
      const { kept, record } = held
      const viewed =
        record.view === undefined && kept?.toolCallId === outcome.toolCallId ? kept : record
      const group = viewed.group
      const view =
        group !== undefined && VIEW_TOOLS[group]?.includes(outcome.toolName) === true
          ? viewed.view
          : undefined
      const endedAt = record.endedAt
      return {
        ...(record.denied === true && { status: "incomplete" as const }),
        ...(typeof endedAt === "number" && Number.isFinite(endedAt) && { endedAt }),
        ...(view !== undefined && { view }),
      }
    },
    ...(startedAt !== undefined && {
      work: (outcome: AgentStreamToolOutcome) => {
        const record = records(outcome)?.record
        const id = record?.work
        if (record === undefined || id === undefined) return {}
        const time = readAgentStreamToolTime(outcome.timestamp)
        const since = startedAt()
        const gone = record.subagent !== true && time !== undefined && time < since
        return {
          work: [id],
          ...(gone && { ends: [{ at: since, id, status: "incomplete" as const }] }),
        }
      },
    }),
  }
}
