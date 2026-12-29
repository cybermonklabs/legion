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
} from "@legion/contracts"
import {
  type AgentStreamToolDescriber,
  agentStreamPlan,
  agentStreamPlanUpdate,
} from "@legion/pi-shared/agent-stream-tools"
import { type Fields, fields, firstLine, text } from "./agent-work"
import { taskList, taskPlan, todoList } from "./claude-work"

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

const RESULT_FIELDS = ["filePath", "newTodos", "oldTodos", "structuredPatch", "tasks"] as const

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

export function claudeResultView(
  name: string,
  raw: unknown,
): AgentStreamToolResultView | undefined {
  const record = fields(raw)
  if (record === undefined) return undefined
  switch (name) {
    case "Edit":
    case "MultiEdit":
    case "NotebookEdit":
    case "Write": {
      const path = text(record["filePath"])
      const patch = record["structuredPatch"]
      if (path === undefined || !Array.isArray(patch)) return undefined
      const diff = capAgentStreamDiff([
        { hunks: patch.flatMap((hunk) => patchHunk(hunk) ?? []), path },
      ])
      return diff === undefined ? undefined : { diff, kind: "edit" }
    }
    case "TodoWrite": {
      const after = todoList(record["newTodos"])
      return after === undefined
        ? undefined
        : agentStreamPlanUpdate(todoList(record["oldTodos"]) ?? [], after)
    }
    case "TaskList": {
      const listed = taskList(record["tasks"])
      return listed === undefined
        ? undefined
        : { kind: "plan", plan: agentStreamPlan(taskPlan(listed)) }
    }
    default:
      return undefined
  }
}

export interface ClaudeToolRecord {
  readonly toolCallId: string
  readonly result?: Fields
  readonly denied?: true
}

export function claudeToolRecord(row: Fields): ClaudeToolRecord | undefined {
  const content = fields(row["message"])?.["content"]
  const results = Array.isArray(content)
    ? content.flatMap((block) => text(fields(block)?.["tool_use_id"]) ?? [])
    : []
  const toolCallId = results.length === 1 ? results[0] : undefined
  if (toolCallId === undefined) return undefined
  const denied = text(row["toolDenialKind"]) !== undefined
  const outcome = fields(row["toolUseResult"])
  const result: Record<string, unknown> = {}
  for (const field of RESULT_FIELDS) {
    const value = outcome?.[field]
    if (value !== undefined) result[field] = value
  }
  const kept = Object.keys(result).length > 0
  if (!denied && !kept) return undefined
  return { ...(denied && { denied: true }), ...(kept && { result }), toolCallId }
}

export function claudeToolDescriber(
  live?: (toolCallId: string) => ClaudeToolRecord | undefined,
): AgentStreamToolDescriber {
  return {
    call: ({ arguments: args, name }) => {
      const view = claudeCallView(name, args)
      return { kind: claudeToolKind(name), ...(view !== undefined && { view }) }
    },
    result: ({ details, toolCallId, toolName }) => {
      const record = fields(details) ?? live?.(toolCallId)
      if (record === undefined || record["toolCallId"] !== toolCallId) return {}
      const view = claudeResultView(toolName, record["result"])
      return {
        ...(record["denied"] === true && { status: "incomplete" as const }),
        ...(view !== undefined && { view }),
      }
    },
  }
}
