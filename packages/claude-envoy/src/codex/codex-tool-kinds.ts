import {
  AGENT_STREAM_TOOL_LIMITS,
  type AgentStreamDiff,
  type AgentStreamDiffHunk,
  type AgentStreamDiffLine,
  type AgentStreamPlan,
  type AgentStreamPlanStatus,
  type AgentStreamQuestion,
  type AgentStreamToolCallView,
  type AgentStreamToolKind,
  type AgentStreamToolResultView,
  type AgentStreamToolStatus,
  capAgentStreamDiff,
  capAgentStreamList,
  capAgentStreamText,
} from "@legion/contracts"
import {
  type AgentStreamHostImage,
  type AgentStreamToolCallFields,
  type AgentStreamToolDescriber,
  type AgentStreamToolResultFields,
  agentStreamKey,
} from "@legion/pi-shared/agent-stream"
import {
  type CodexFileChange,
  type CodexImage,
  type CodexToolItem,
  commandLine,
} from "./codex-transcript"

/**
 * Codex's tools to the contract's kinds. Codex 0.171.0's default tools; the multi-agent tools, as
 * a `tool_search` brings them in (namespace `multi_agent_v1`) and as multi-agent V2 declares them
 * (core/src/tools/spec_plan.rs:782-818 at rust-v0.171.0); and `update_plan`, which Codex declares
 * only where `[tools.update_plan] enabled = true` (core/src/config/mod.rs:2879-2885). Every other
 * tool, and `create_goal`, `get_goal` and `update_goal`, are `other`.
 */
const KINDS: Readonly<Record<string, AgentStreamToolKind>> = {
  apply_patch: "edit",
  close_agent: "subagent",
  exec_command: "execute",
  followup_task: "subagent",
  interrupt_agent: "subagent",
  list_agents: "subagent",
  local_shell: "execute",
  request_user_input: "question",
  resume_agent: "subagent",
  send_input: "subagent",
  send_message: "subagent",
  spawn_agent: "subagent",
  tool_search: "search",
  update_plan: "plan",
  view_image: "read",
  wait_agent: "subagent",
  web_search: "fetch",
  write_stdin: "execute",
}

/** The namespace of the task tools a Codex terminal serves to its own sessions, as a client's
 *  tools or as the MCP server of that name (tui/src/dynamic_tools.rs:77-79, dynamic_tools_mcp.rs
 *  at rust-v0.171.0). */
export const CODEX_TASKS_NAMESPACE = "codex_tui"

/** The namespace Codex 0.171.0 names an MCP server's tools in: `mcp__<server>`
 *  (codex-mcp/src/tools.rs:268-274). */
const MCP_NAMESPACE = "mcp__"

/** The task tools that start another Codex task, fork one, give it more work, or wait for it. */
const TASK_KINDS: Readonly<Record<string, AgentStreamToolKind>> = {
  create_thread: "subagent",
  fork_thread: "subagent",
  send_message_to_thread: "subagent",
  wait_threads: "subagent",
}

/** Whether `namespace` is the task tools' own, as a client's tools or as an MCP server's. */
export function codexTasksNamespace(namespace: string | undefined): boolean {
  return (
    namespace === CODEX_TASKS_NAMESPACE || namespace === `${MCP_NAMESPACE}${CODEX_TASKS_NAMESPACE}`
  )
}

/** The kind of the tool `name` in `namespace`: a task tool's by its own table, an MCP server's
 *  other tool `other`, whatever it is called, and every other by Codex's tools. */
export function codexToolKind(name: string, namespace?: string): AgentStreamToolKind {
  const table = codexTasksNamespace(namespace)
    ? TASK_KINDS
    : namespace?.startsWith(MCP_NAMESPACE)
      ? {}
      : KINDS
  return (Object.hasOwn(table, name) && table[name]) || "other"
}

/** A record Codex completed for a call: every record but a subagent's activity, which a
 *  multi-agent V2 tool's call leaves beside its own output and which names no tool. */
export type CodexCallItem = Exclude<CodexToolItem, { readonly type: "subagent" }>

export function isCodexCallItem(item: CodexToolItem): item is CodexCallItem {
  return item.type !== "subagent"
}

/** The tool a record Codex completed is the call of, as its model names that tool: a code-mode
 *  script's nested call has no call of its own to name it. */
export function codexItemTool(item: CodexCallItem): string {
  switch (item.type) {
    case "command":
      return "exec_command"
    case "file-change":
      return "apply_patch"
    case "image-view":
      return "view_image"
    case "collab":
      return item.tool === "wait" ? "wait_agent" : item.tool
    case "mcp":
    case "dynamic":
      return item.tool
    case "web-search":
      return "web_search"
    case "image-generation":
      return "image_generation"
    case "sleep":
      return "sleep"
  }
}

/** What a call row's message carries beside its tool-call part for the table of kinds: when the
 *  call's record was written, the namespace Codex names its tool in, the record Codex completed
 *  for it where the row is drawn from that record alone (a code-mode script's nested call), and
 *  whether its turn ended with no result. */
export interface CodexCallFacts {
  readonly at: number
  readonly namespace?: string
  readonly item?: CodexToolItem
  readonly incomplete?: true
}

/** What a result row's message carries for the table of kinds: when its record was written, the
 *  record Codex completed for its call, the pictures it holds inline, and, for a command whose
 *  record Codex has not completed yet, its status meanwhile: running, or, where the process that
 *  ran it ended before it wrote one, incomplete. */
export interface CodexResultFacts {
  readonly at: number
  readonly item?: CodexToolItem
  readonly images?: readonly CodexImage[]
  readonly status?: "in_progress" | "incomplete"
}

/** A cursor this session mints for a page it answers itself: a page of a subagent's own rows, the
 *  newest before the `end`th. */
export interface CodexCursor {
  readonly thread: string
  readonly end?: number
}

export function codexCursorBody(cursor: CodexCursor): string {
  return JSON.stringify(
    cursor.end === undefined ? ["c", cursor.thread] : ["c", cursor.thread, cursor.end],
  )
}

function isCount(value: unknown): value is number {
  return typeof value === "number" && Number.isSafeInteger(value) && value >= 0
}

/** The cursor `body` names, or undefined for a body this session did not write. */
export function readCodexCursor(body: string): CodexCursor | undefined {
  let parsed: unknown
  try {
    parsed = JSON.parse(body)
  } catch {
    return undefined
  }
  if (!Array.isArray(parsed)) return undefined
  const [kind, thread, end, more] = parsed as unknown[]
  if (kind !== "c" || typeof thread !== "string" || more !== undefined) return undefined
  if (end === undefined) return { thread }
  return isCount(end) ? { end, thread } : undefined
}

/** The name a picture of a row is listed under (`AgentStreamHostImage.locator`): the row's key in
 *  the rollout's index (`agentStreamKey`) and the place of its part in the row's line. */
export function codexImageLocator(key: string, part: number): string {
  return JSON.stringify([key, part])
}

/** The row's key and the part `locator` names, or undefined for one this session did not list. */
export function readCodexImageLocator(
  locator: string,
): { readonly key: string; readonly part: number } | undefined {
  let parsed: unknown
  try {
    parsed = JSON.parse(locator)
  } catch {
    return undefined
  }
  if (!Array.isArray(parsed) || parsed.length !== 2) return undefined
  const [key, part] = parsed as unknown[]
  return typeof key === "string" && isCount(part) ? { key, part } : undefined
}

type Json = Record<string, unknown>

function fields(value: unknown): Json | undefined {
  return typeof value === "object" && value !== null && !Array.isArray(value)
    ? (value as Json)
    : undefined
}

function words(value: unknown): string | undefined {
  return typeof value === "string" && value.trim() !== "" ? value : undefined
}

/** A value the Responses API returns encrypted, as a Fernet token (`gAAAA…`): Codex 0.171.0 has
 *  it encrypt the `message` of the multi-agent V2 tools `spawn_agent`, `send_message` and
 *  `followup_task` (core/src/tools/handlers/multi_agents_spec.rs:217, :250, :656). */
const CIPHERTEXT = /^gAAAA[A-Za-z0-9_-]+=*$/

/** `value` as words, where it holds words and is no ciphertext. */
export function codexClearWords(value: unknown): string | undefined {
  const said = words(value)
  return said === undefined || CIPHERTEXT.test(said.trim()) ? undefined : said
}

function capLine(value: string): string {
  return capAgentStreamText(value, AGENT_STREAM_TOOL_LIMITS.lineChars)
}

/** The first line of `value` that holds words, trimmed: a title is one line. */
export function firstLine(value: string): string {
  return (
    value
      .split("\n")
      .map((line) => line.trim())
      .find((line) => line !== "") ?? value.trim()
  )
}

/** A call's title and the view its arguments or its record give. */
interface Described {
  readonly title?: string
  readonly view?: AgentStreamToolCallView
}

function execute(command: string, cwd: string | undefined): Described {
  return {
    title: firstLine(command),
    view: { command: capLine(command), kind: "execute", ...(cwd && { cwd: capLine(cwd) }) },
  }
}

/** A call that hands a subagent the task `task`, titled by `title` where the call names one. */
function subagentTask(task: string, title?: string): Described {
  const entry = capAgentStreamText(firstLine(task), AGENT_STREAM_TOOL_LIMITS.entryChars)
  return {
    title: title === undefined ? entry : firstLine(title),
    view: { kind: "subagent", tasks: [{ title: entry }] },
  }
}

/** One file of an `apply_patch` patch, as Codex's patch grammar writes it: `*** Add File:`,
 *  `*** Update File:` or `*** Delete File:` and the path, then for an added file each of its
 *  lines after a `+`. */
interface PatchFile {
  readonly path: string
  readonly change: CodexFileChange["change"]
  readonly added: readonly string[]
}

const PATCH_HEADERS = [
  ["*** Add File: ", "add"],
  ["*** Update File: ", "update"],
  ["*** Delete File: ", "delete"],
] as const

function patchFiles(patch: string): PatchFile[] {
  const files: { path: string; change: CodexFileChange["change"]; added: string[] }[] = []
  for (const line of patch.split("\n")) {
    const header = PATCH_HEADERS.find(([opening]) => line.startsWith(opening))
    if (header !== undefined) {
      const path = line.slice(header[0].length).trim()
      if (path !== "") files.push({ added: [], change: header[1], path })
      continue
    }
    const file = files.at(-1)
    if (file?.change === "add" && line.startsWith("+")) file.added.push(line.slice(1))
  }
  return files
}

/** A file's whole content as one hunk of lines `kind`: an added file's from new line 1, a deleted
 *  one's from old line 1. */
function wholeFile(path: string, content: readonly string[], kind: "added" | "removed") {
  return {
    hunks: [
      {
        lines: content.map((text) => ({ kind, text })),
        newStart: kind === "added" ? 1 : 0,
        oldStart: kind === "added" ? 0 : 1,
      },
    ],
    path,
  }
}

function contentLines(content: string): string[] {
  const lines = content.split("\n")
  if (lines.at(-1) === "") lines.pop()
  return lines
}

const HUNK_HEADER = /^@@ -(\d+)(?:,\d+)? \+(\d+)(?:,\d+)? @@/

/** The hunks of a unified diff, each numbered by its `@@` header. */
function unifiedHunks(diff: string): AgentStreamDiffHunk[] {
  const hunks: { oldStart: number; newStart: number; lines: AgentStreamDiffLine[] }[] = []
  for (const line of contentLines(diff)) {
    const header = HUNK_HEADER.exec(line)
    if (header !== null) {
      hunks.push({ lines: [], newStart: Number(header[2]), oldStart: Number(header[1]) })
      continue
    }
    const hunk = hunks.at(-1)
    if (hunk === undefined) continue
    const mark = line[0]
    const kind = mark === "+" ? "added" : mark === "-" ? "removed" : mark === " " ? "context" : null
    if (kind !== null) hunk.lines.push({ kind, text: line.slice(1) })
  }
  return hunks
}

/** The diff a file-change record holds: each added or deleted file whole, each updated one by
 *  the hunks of its unified diff. */
function changeDiff(changes: readonly CodexFileChange[]): AgentStreamDiff | undefined {
  return capAgentStreamDiff(
    changes.map((change) =>
      change.change === "update"
        ? { hunks: unifiedHunks(change.text), path: change.path }
        : wholeFile(
            change.path,
            contentLines(change.text),
            change.change === "add" ? "added" : "removed",
          ),
    ),
  )
}

/** An `apply_patch` call's title and view from its patch: the files it names, and for a patch
 *  that only adds files, their lines; the lines an update changes are numbered only by the
 *  file-change record Codex completes for it (`resultView`). */
function patchDescribed(patch: string): Described {
  const files = patchFiles(patch)
  const first = files[0]
  if (first === undefined) return {}
  const diff = files.every((file) => file.change === "add")
    ? capAgentStreamDiff(files.map((file) => wholeFile(file.path, file.added, "added")))
    : undefined
  return {
    title: files.map((file) => file.path).join(", "),
    view: { kind: "edit", path: capLine(first.path), ...(diff && { diff }) },
  }
}

/** One question of a `request_user_input` form, with its first `questionChoices` choices and the
 *  count of the rest. */
function question(asked: Json | undefined): AgentStreamQuestion | undefined {
  const said = words(asked?.["question"])
  if (asked === undefined || said === undefined) return undefined
  const { entryChars, questionChoices } = AGENT_STREAM_TOOL_LIMITS
  const labels = (Array.isArray(asked["options"]) ? asked["options"] : []).flatMap((option) => {
    const label = words(fields(option)?.["label"])
    return label === undefined ? [] : [capAgentStreamText(label, entryChars)]
  })
  const choices = capAgentStreamList(labels, questionChoices)
  return {
    choices: choices.items,
    question: capAgentStreamText(said, entryChars),
    ...(choices.omitted !== undefined && { omitted: choices.omitted }),
  }
}

/** A `request_user_input` form's questions (protocol/src/request_user_input.rs:15-42 at
 *  rust-v0.171.0): its first `questions`, the first titling the call, and the count of the
 *  rest. */
function questionForm(asked: unknown): Described {
  const questions = (Array.isArray(asked) ? asked : []).flatMap((entry) => {
    const read = question(fields(entry))
    return read === undefined ? [] : [read]
  })
  const kept = capAgentStreamList(questions, AGENT_STREAM_TOOL_LIMITS.questions)
  const [first, ...more] = kept.items
  if (first === undefined) return {}
  return {
    title: firstLine(first.question),
    view: {
      kind: "question",
      question: first,
      ...(more.length > 0 && { more }),
      ...(kept.omitted !== undefined && { omitted: kept.omitted }),
    },
  }
}

const PLAN_STATUSES: readonly AgentStreamPlanStatus[] = ["pending", "in_progress", "completed"]

/** `update_plan`'s whole list, from its `plan`, each `{step, status}`
 *  (protocol/src/plan_tool.rs:6-29 at rust-v0.171.0), or undefined where it holds none. */
export function codexPlan(args: unknown): AgentStreamPlan | undefined {
  const steps = fields(args)?.["plan"]
  if (!Array.isArray(steps)) return undefined
  const entries = steps.flatMap((raw) => {
    const step = fields(raw)
    const content = words(step?.["step"])
    const status = PLAN_STATUSES.find((name) => name === step?.["status"])
    return content === undefined || status === undefined
      ? []
      : [{ content: capAgentStreamText(content, AGENT_STREAM_TOOL_LIMITS.planEntryChars), status }]
  })
  const capped = capAgentStreamList(entries, AGENT_STREAM_TOOL_LIMITS.planEntries)
  return {
    entries: capped.items,
    ...(capped.omitted !== undefined && { omitted: capped.omitted }),
  }
}

/** A task tool's call from its arguments (tui/src/dynamic_tools.rs:110-131 at rust-v0.171.0):
 *  a new task's or a follow-up's prompt as its task, titled by the new task's own title, and a
 *  fork titled by the task it forks, where it names one rather than the task that calls it. */
function taskDescribed(name: string, args: Json): Described {
  if (name === "fork_thread") {
    const source = words(args["threadId"])
    return source === undefined ? {} : { title: firstLine(source) }
  }
  const prompt = words(args["prompt"])
  if (prompt === undefined || (name !== "create_thread" && name !== "send_message_to_thread")) {
    return {}
  }
  return subagentTask(prompt, words(args["title"]))
}

/** A call's title and view from its arguments, as Codex holds them for the tool `name` in
 *  `namespace`. */
function fromArguments(name: string, namespace: string | undefined, raw: unknown): Described {
  const args = fields(raw)
  if (codexTasksNamespace(namespace) && args !== undefined) {
    const task = taskDescribed(name, args)
    if (task.title !== undefined) return task
  }
  // An MCP server's tool is named as Codex's terminal names it (tui/src/history_cell/
  // mcp_preview.rs:30 at rust-v0.171.0): its server, then the tool.
  if (namespace?.startsWith(MCP_NAMESPACE)) {
    return { title: `${namespace.slice(MCP_NAMESPACE.length)}.${name}` }
  }
  if (codexTasksNamespace(namespace)) return {}
  if (name === "apply_patch") {
    const patch = typeof raw === "string" ? raw : words(args?.["input"])
    return patch === undefined ? {} : patchDescribed(patch)
  }
  if (args === undefined) return {}
  switch (name) {
    case "exec_command": {
      const command = words(args["cmd"])
      return command === undefined ? {} : execute(command, words(args["workdir"]))
    }
    case "local_shell": {
      const command = commandLine(args["command"])
      return command === undefined ? {} : execute(command, words(args["working_directory"]))
    }
    case "view_image": {
      const path = words(args["path"])
      return path === undefined ? {} : { title: path, view: { kind: "read", path: capLine(path) } }
    }
    case "web_search": {
      const url = words(args["url"])
      const title = words(args["query"]) ?? url
      return {
        ...(title && { title: firstLine(title) }),
        ...(url && { view: { kind: "fetch", url: capLine(url) } }),
      }
    }
    case "tool_search": {
      const query = words(fields(args["arguments"])?.["query"])
      return query === undefined
        ? {}
        : { title: firstLine(query), view: { kind: "search", query: capLine(query) } }
    }
    // A task a subagent is handed: a new one's (`spawn_agent`, either version) or a later one's
    // (`followup_task`), each in its `message` (core/src/tools/handlers/multi_agents_spec.rs at
    // rust-v0.171.0). A multi-agent V2 tool's message is ciphertext, so a V2 call is named by what
    // it holds in the clear: a new subagent's `task_name`, else the `target` it writes to.
    case "spawn_agent":
    case "followup_task": {
      const task = codexClearWords(args["message"]) ?? words(args["task_name"])
      if (task !== undefined) return subagentTask(task)
      const target = words(args["target"])
      return target === undefined ? {} : { title: firstLine(target) }
    }
    case "send_message":
    case "send_input": {
      const said = codexClearWords(args["message"]) ?? words(args["target"]) ?? words(args["id"])
      return said === undefined ? {} : { title: firstLine(said) }
    }
    case "interrupt_agent":
    case "close_agent":
    case "resume_agent": {
      const target = words(args["target"]) ?? words(args["id"])
      return target === undefined ? {} : { title: firstLine(target) }
    }
    case "request_user_input":
      return questionForm(args["questions"])
    case "update_plan": {
      const plan = codexPlan(args)
      const explanation = words(args["explanation"])
      return {
        ...(explanation !== undefined && { title: firstLine(explanation) }),
        view: { kind: "plan", ...(plan !== undefined && { plan }) },
      }
    }
    case "create_goal":
    case "update_goal": {
      const goal = words(args["objective"]) ?? words(args["status"])
      return goal === undefined ? {} : { title: firstLine(goal) }
    }
    default:
      return {}
  }
}

/** A call's title and view from the record Codex completed for it. */
function fromItem(item: CodexToolItem): Described {
  switch (item.type) {
    case "command":
      return execute(item.command, item.cwd)
    case "file-change": {
      const first = item.changes[0]
      return first === undefined
        ? {}
        : {
            title: item.changes.map((change) => change.path).join(", "),
            view: { kind: "edit", path: capLine(first.path) },
          }
    }
    case "image-view":
      return { title: item.path, view: { kind: "read", path: capLine(item.path) } }
    case "collab": {
      const prompt = codexClearWords(item.prompt)
      return item.tool === "spawn_agent" && prompt !== undefined ? subagentTask(prompt) : {}
    }
    case "mcp":
    case "dynamic": {
      const args = fields(item.arguments)
      if (codexTasksNamespace(item.server) && args !== undefined) {
        const task = taskDescribed(item.tool, args)
        if (task.title !== undefined) return task
      }
      return item.type === "mcp" && item.server !== undefined
        ? { title: `${item.server}.${item.tool}` }
        : {}
    }
    case "web-search": {
      const title = item.query ?? item.url
      return {
        ...(title !== undefined && { title: firstLine(title) }),
        ...(item.url !== undefined && { view: { kind: "fetch", url: capLine(item.url) } }),
      }
    }
    case "image-generation":
      return item.prompt === undefined ? {} : { title: firstLine(item.prompt) }
    case "sleep":
    case "subagent":
      return {}
  }
}

/** A record's status as the contract names it: `declined` and `errored` are failures, and an
 *  interrupted call never finished. */
function itemStatus(item: CodexToolItem): AgentStreamToolStatus | undefined {
  switch (item.type) {
    case "image-view":
    case "web-search":
    case "sleep":
    case "subagent":
      return "completed"
    case "mcp":
    case "dynamic":
      if (item.failed) return "failed"
      break
    default:
      break
  }
  switch (item.status) {
    case "completed":
      return "completed"
    case "failed":
    case "declined":
    case "errored":
      return "failed"
    case "in_progress":
    case "inProgress":
      return "in_progress"
    case "interrupted":
      return "incomplete"
    default:
      return undefined
  }
}

/** Whether the record Codex completed for a call says the call failed. */
export function codexItemFailed(item: CodexToolItem): boolean {
  return itemStatus(item) === "failed"
}

/** The task a task tool's record says it created or forked (`{"threadId": …}`,
 *  tui/src/dynamic_tools.rs:515-656 and :657-741 at rust-v0.171.0), where it is one that did. */
export function codexCreatedTask(item: CodexToolItem): string | undefined {
  if (
    (item.type !== "mcp" && item.type !== "dynamic") ||
    (item.tool !== "create_thread" && item.tool !== "fork_thread") ||
    !codexTasksNamespace(item.server) ||
    item.failed
  ) {
    return undefined
  }
  let parsed: unknown
  try {
    parsed = JSON.parse(item.output)
  } catch {
    return undefined
  }
  return words(fields(parsed)?.["threadId"])
}

/** A subagent call's result: the children it started, the first `subagentTasks` of them with the
 *  count of the rest. */
function childrenView(threads: readonly string[]): AgentStreamToolResultView {
  const kept = capAgentStreamList(threads, AGENT_STREAM_TOOL_LIMITS.subagentTasks)
  return {
    children: kept.items.map(capLine),
    kind: "subagent",
    ...(kept.omitted !== undefined && { omitted: kept.omitted }),
  }
}

/** What only a call's result says, from the record Codex completed for the call. */
function resultView(item: CodexToolItem): AgentStreamToolResultView | undefined {
  switch (item.type) {
    case "command":
      return { kind: "execute", ...(item.exitCode !== undefined && { exitCode: item.exitCode }) }
    case "file-change": {
      const diff = changeDiff(item.changes)
      return diff === undefined ? undefined : { diff, kind: "edit" }
    }
    case "collab":
      return item.tool === "spawn_agent"
        ? childrenView(item.agents.map((agent) => agent.thread))
        : undefined
    case "subagent":
      return item.activity === "started" ? childrenView([item.thread]) : undefined
    case "mcp":
    case "dynamic": {
      const created = codexCreatedTask(item)
      return created === undefined ? undefined : childrenView([created])
    }
    default:
      return undefined
  }
}

/** A time a record of the rollout gives, where it gives one: an undated line reads at 0. */
function dated(at: number | undefined): number | undefined {
  return at === undefined || at <= 0 ? undefined : at
}

/** A call's fields: its kind by its name and namespace, its title and view from the record Codex
 *  completed for it where its row is drawn from that record, else from its arguments, its status,
 *  and when it started. A call this describes no title of goes out titled by its tool's name
 *  (`AgentStreamPublisher`). */
export function codexCallFields(
  name: string,
  args: unknown,
  facts: CodexCallFacts | undefined,
): AgentStreamToolCallFields {
  const item = facts?.item
  const namespace =
    item?.type === "mcp"
      ? `${MCP_NAMESPACE}${item.server ?? ""}`
      : item?.type === "dynamic"
        ? item.server
        : facts?.namespace
  const { title, view } = item === undefined ? fromArguments(name, namespace, args) : fromItem(item)
  const status: AgentStreamToolStatus = facts?.incomplete
    ? "incomplete"
    : item === undefined
      ? "in_progress"
      : (itemStatus(item) ?? "completed")
  const startedAt = item?.startedAt ?? dated(facts?.at)
  return {
    kind: codexToolKind(name, namespace),
    status,
    ...(title && { title }),
    ...(startedAt !== undefined && { startedAt }),
    ...(view && { view }),
  }
}

/** A result's fields: its status and end, and the view only its call's record gives. A result
 *  with no record of its call is final, but for a command whose record has yet to come. */
export function codexResultFields(
  facts: CodexResultFacts | undefined,
): Omit<AgentStreamToolResultFields, "images"> {
  const item = facts?.item
  const status =
    item === undefined ? (facts?.status ?? "completed") : (itemStatus(item) ?? "completed")
  const endedAt = item?.endedAt ?? (facts?.status === undefined ? dated(facts?.at) : undefined)
  const view = item === undefined ? undefined : resultView(item)
  return {
    status,
    ...(endedAt !== undefined && { endedAt }),
    ...(view && { view }),
  }
}

/** The pictures `images` of the row `message`, each listed by the row's key and its part. */
function listedImages(images: unknown, message: unknown): AgentStreamHostImage[] | undefined {
  const key = agentStreamKey(message)
  if (!Array.isArray(images) || key === null) return undefined
  return (images as readonly CodexImage[]).map((image) => ({
    bytes: image.bytes,
    locator: codexImageLocator(key, image.part),
    mimeType: capLine(image.mimeType),
  }))
}

/**
 * The table of kinds the session's publisher reads each row with (`describeTools`): each row
 * `codexRow` draws carries the facts it needs (`CodexCallFacts`, `CodexResultFacts`, a person's
 * message's `images`), so a row drawn again for a page reads as it read live.
 */
export const codexToolDescriber: AgentStreamToolDescriber = {
  call: (call, message) =>
    codexCallFields(call.name, call.arguments, fields(message)?.["tool"] as CodexCallFacts),
  images: (message) =>
    fields(message)?.["role"] === "user"
      ? listedImages(fields(message)?.["images"], message)
      : undefined,
  result: (message) => {
    const facts = fields(message)?.["tool"] as CodexResultFacts | undefined
    const images = listedImages(facts?.images, message)
    return { ...codexResultFields(facts), ...(images && { images }) }
  },
}
