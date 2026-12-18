// Claude Code's tool names on the table of kinds every Legion publisher shares
// (`@legion/contracts/agent-stream-tools`), and what each call and result says beyond its name and
// text, read from the arguments Claude Code holds and the records it writes, never from prose.
import {
  AGENT_STREAM_TOOL_LIMITS,
  type AgentStreamDiff,
  type AgentStreamDiffHunk,
  type AgentStreamDiffLine,
  type AgentStreamImage,
  type AgentStreamPlan,
  type AgentStreamPlanEntry,
  type AgentStreamPlanStatus,
  type AgentStreamQuestion,
  type AgentStreamToolCallView,
  type AgentStreamToolKind,
  type AgentStreamToolResultView,
  capAgentStreamList,
  capAgentStreamText,
} from "@legion/contracts"
import type {
  AgentStreamToolCallFields,
  AgentStreamToolDescriber,
} from "@legion/pi-shared/agent-stream"

/** Claude Code's built-in tools by kind; every other tool, `ToolSearch` and an MCP server's among
 *  them, is `other`. `TodoWrite` keeps the list where `CLAUDE_CODE_ENABLE_TASKS=0`, the task tools
 *  everywhere else. */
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

/** The tools that start a subagent. */
export function isClaudeSubagentTool(name: string | undefined): boolean {
  return name !== undefined && Object.hasOwn(KINDS, name) && KINDS[name] === "subagent"
}

export function claudeToolKind(name: string | undefined): AgentStreamToolKind {
  return name !== undefined && Object.hasOwn(KINDS, name) ? (KINDS[name] ?? "other") : "other"
}

export function fieldsOf(value: unknown): Record<string, unknown> | undefined {
  return typeof value === "object" && value !== null && !Array.isArray(value)
    ? (value as Record<string, unknown>)
    : undefined
}

function stringOf(value: unknown): string | undefined {
  return typeof value === "string" && value !== "" ? value : undefined
}

/** The first line of `value` with words in it, trimmed. */
export function firstLine(value: unknown): string | undefined {
  if (typeof value !== "string") return undefined
  for (const line of value.split("\n")) {
    const trimmed = line.trim()
    if (trimmed !== "") return trimmed
  }
  return undefined
}

function line(value: string): string {
  return capAgentStreamText(value, AGENT_STREAM_TOOL_LIMITS.lineChars)
}

/** A plan entry's status as Claude Code spells it, or undefined for any other word: `deleted`
 *  removes an entry rather than marking it. */
export function claudePlanStatus(value: unknown): AgentStreamPlanStatus | undefined {
  return value === "pending" || value === "in_progress" || value === "completed" ? value : undefined
}

/** One plan entry, each of its texts cut to the contract's cap. */
export function planEntry(entry: {
  readonly id?: string | undefined
  readonly content: string
  readonly status: AgentStreamPlanStatus
  readonly activeForm?: string | undefined
}): AgentStreamPlanEntry {
  const cap = (text: string): string =>
    capAgentStreamText(text, AGENT_STREAM_TOOL_LIMITS.planEntryChars)
  return {
    ...(entry.id === undefined ? {} : { id: cap(entry.id) }),
    content: cap(entry.content),
    status: entry.status,
    ...(entry.activeForm === undefined ? {} : { activeForm: cap(entry.activeForm) }),
  }
}

/** A whole list, its entries past the contract's cap counted as left out. */
export function planOf(entries: readonly AgentStreamPlanEntry[]): AgentStreamPlan {
  const capped = capAgentStreamList(entries, AGENT_STREAM_TOOL_LIMITS.planEntries)
  return {
    entries: capped.items,
    ...(capped.omitted === undefined ? {} : { omitted: capped.omitted }),
  }
}

/** `TodoWrite`'s whole list, from its `todos`, each `{content, status, activeForm}`. */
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

/** The lines of `text`, without the empty one a final newline leaves after it. */
function linesOf(text: string): string[] {
  if (text === "") return []
  const split = text.split("\n")
  if (split.at(-1) === "") split.pop()
  return split
}

/**
 * One hunk from an edit's `old_string` and `new_string`: the lines both share at either end as
 * context, the rest removed and then added. The arguments hold no line number in the file, so the
 * hunk numbers its lines from the start of the text it replaces; the result's own patch carries the
 * file's numbers (`claudeResultView`).
 */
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

/** A diff of one file, its lines past the contract's caps left out and counted: the lines it keeps
 *  are the diff's first ones. */
function cappedDiff(path: string, hunks: readonly AgentStreamDiffHunk[]): AgentStreamDiff {
  let lines = 0
  let chars = 0
  let omitted = 0
  const kept: AgentStreamDiffHunk[] = []
  for (const hunk of hunks) {
    const keptLines: AgentStreamDiffLine[] = []
    for (const diffLine of hunk.lines) {
      if (
        omitted > 0 ||
        lines + 1 > AGENT_STREAM_TOOL_LIMITS.diffLines ||
        chars + diffLine.text.length > AGENT_STREAM_TOOL_LIMITS.diffChars
      ) {
        omitted += 1
        continue
      }
      keptLines.push(diffLine)
      lines += 1
      chars += diffLine.text.length
    }
    if (keptLines.length > 0) kept.push({ ...hunk, lines: keptLines })
  }
  return { files: [{ hunks: kept, path: line(path) }], ...(omitted === 0 ? {} : { omitted }) }
}

/** The diff an `Edit` or `MultiEdit` call's arguments give, where they give both texts of each
 *  replacement. */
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
  return hunks.length === 0 ? undefined : cappedDiff(path, hunks)
}

/** `AskUserQuestion`'s first question, `{question, options: [{label}], multiSelect}`: the view
 *  holds one form, and the first is the one the terminal shows first. */
function questionOf(input: Record<string, unknown>): AgentStreamQuestion | undefined {
  const questions = input["questions"]
  const first = fieldsOf(Array.isArray(questions) ? questions[0] : undefined)
  const text = stringOf(first?.["question"])
  if (first === undefined || text === undefined) return undefined
  const options = Array.isArray(first["options"]) ? first["options"] : []
  const choices = options.flatMap((option) => {
    const label = stringOf(fieldsOf(option)?.["label"]) ?? stringOf(option)
    return label === undefined
      ? []
      : [capAgentStreamText(label, AGENT_STREAM_TOOL_LIMITS.entryChars)]
  })
  return {
    choices: choices.slice(0, AGENT_STREAM_TOOL_LIMITS.questionChoices),
    question: capAgentStreamText(text, AGENT_STREAM_TOOL_LIMITS.entryChars),
    ...(typeof first["multiSelect"] === "boolean" ? { multiple: first["multiSelect"] } : {}),
  }
}

/** What a call's arguments say: its kind from the table, its one-line title (Claude Code's own
 *  description where the arguments give one, else the path, pattern or URL), and its view. A call
 *  whose arguments are still streaming in, and so are no object yet, has its kind alone. */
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
        path: line(path),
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
        path: line(path),
        ...(diff === undefined ? {} : { diff }),
      })
    }
    case "Bash": {
      const command = stringOf(input["command"])
      if (command === undefined) return { kind }
      return titled(firstLine(input["description"]) ?? firstLine(command), {
        command: line(command),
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
        query: line(pattern),
        ...(path === undefined ? {} : { path: line(path) }),
      })
    }
    case "WebFetch":
    case "WebSearch": {
      const url = stringOf(input[name === "WebFetch" ? "url" : "query"])
      return url === undefined
        ? { kind }
        : titled(firstLine(url), { kind: "fetch", url: line(url) })
    }
    case "TodoWrite": {
      const entries = todoWriteEntries(input)
      return titled(undefined, {
        kind: "plan",
        ...(entries === undefined ? {} : { plan: planOf(entries) }),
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
            ...(agent === undefined ? {} : { agent: line(agent) }),
          },
        ],
      })
    }
    case "AskUserQuestion": {
      const question = questionOf(input)
      return question === undefined
        ? { kind }
        : titled(firstLine(question.question), { kind: "question", question })
    }
    default:
      return { kind }
  }
}

/** One hunk of Claude Code's `structuredPatch`: `{oldStart, newStart, lines}`, each line led by
 *  ` `, `+` or `-`. The `\ No newline at end of file` marker is no line of either file. */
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

/**
 * What only a result's record says (Claude Code's `toolUseResult` on the result's row), by the kind
 * of the call it answers: an edit's applied hunks (`structuredPatch` of `filePath`), and the child a
 * subagent call started (`agentId`). Claude Code 2.1.310 records no exit code for a `Bash` result,
 * so an execute result has no view. A to-do update's whole list is the session's
 * (`ClaudeSessionRecords`), never the row's.
 */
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
      return hunks.length === 0 ? undefined : { diff: cappedDiff(path, hunks), kind: "edit" }
    }
    case "subagent": {
      const agentId = stringOf(record["agentId"])
      return agentId === undefined ? undefined : { children: [line(agentId)], kind: "subagent" }
    }
    default:
      return undefined
  }
}

/** Where one image's bytes are: the session's transcript row that holds it, the result block of
 *  that row by its call where a tool result holds it, and which image of that content it is. */
export interface ClaudeImage {
  readonly mimeType: string
  readonly bytes: number
  /** `<row uuid>:<tool call id, or empty>:<index among the content's images>`. */
  readonly ref: string
}

/** Each base64 image block of `content`, a row's content or a result block's, as a `ClaudeImage`:
 *  its type and decoded size, never its bytes. */
export function claudeImages(
  uuid: string,
  toolCallId: string | undefined,
  content: unknown,
): ClaudeImage[] | undefined {
  if (!Array.isArray(content)) return undefined
  const images: ClaudeImage[] = []
  let index = 0
  for (const value of content) {
    const source = imageSource(value)
    if (source === undefined) continue
    const { data, mimeType } = source
    const padding = data.endsWith("==") ? 2 : data.endsWith("=") ? 1 : 0
    images.push({
      bytes: Math.max(0, Math.floor((data.length * 3) / 4) - padding),
      mimeType,
      ref: `${uuid}:${toolCallId ?? ""}:${index}`,
    })
    index += 1
  }
  return images.length === 0 ? undefined : images
}

/** A Messages API image block's base64 bytes and type, or undefined for any other block. */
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

/** The body of the cursor of the piece of image `ref` that starts at base64 character `offset`
 *  (`ClaudeSessionRecords`' `answerCursor`). */
export function claudeImageCursorBody(ref: string, offset: number): string {
  return `i:${ref}:${offset}`
}

/** What the table reads from the session's own records: the view a result row recorded, which a
 *  live result's message does not carry, and the session's whole list after a to-do update. */
export interface ClaudeToolRecords {
  readonly resultView: (toolCallId: string) => AgentStreamToolResultView | undefined
  readonly planView: (toolCallId: string) => AgentStreamToolResultView | undefined
}

/** The fields of a Claude stream message (`ClaudeStreamMessage`) the table reads. */
interface DescribedMessage {
  readonly timestamp?: unknown
  readonly toolCallId?: unknown
  readonly toolName?: unknown
  readonly isError?: unknown
  readonly resultView?: AgentStreamToolResultView
  readonly images?: readonly ClaudeImage[]
}

/**
 * The publisher's table of kinds for a Claude Code session (`AgentStreamToolDescriber`). A call is
 * `pending` while its step streams its arguments and `in_progress` once the step is done, from the
 * step's time; a result is `completed` or `failed` by its `is_error`, at its row's time. Each image
 * gets a cursor `mintCursor` signs, which the session's records answer with its bytes.
 */
export function claudeToolDescriber(
  records: ClaudeToolRecords,
  mintCursor: (body: string) => string | undefined,
): AgentStreamToolDescriber {
  const images = (refs: readonly ClaudeImage[] | undefined): AgentStreamImage[] | undefined => {
    if (refs === undefined) return undefined
    const minted = refs.flatMap(({ bytes, mimeType, ref }) => {
      const cursor = mintCursor(claudeImageCursorBody(ref, 0))
      return cursor === undefined ? [] : [{ bytes, cursor, mimeType: line(mimeType) }]
    })
    return minted.length === 0 ? undefined : minted.slice(0, AGENT_STREAM_TOOL_LIMITS.images)
  }
  const at = (message: DescribedMessage): number | undefined =>
    typeof message.timestamp === "number" && Number.isFinite(message.timestamp)
      ? message.timestamp
      : undefined
  return {
    call: (call, message, streaming) => {
      const started = at(message as DescribedMessage)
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
      const ended = at(message)
      const view =
        toolCallId === undefined
          ? undefined
          : claudeToolKind(toolName) === "plan"
            ? records.planView(toolCallId)
            : (message.resultView ?? records.resultView(toolCallId))
      const shown = images(message.images)
      return {
        status: message.isError === true ? "failed" : "completed",
        ...(ended === undefined ? {} : { endedAt: ended }),
        ...(view === undefined ? {} : { view }),
        ...(shown === undefined ? {} : { images: shown }),
      }
    },
    images: (raw) => images((raw as DescribedMessage).images),
  }
}
