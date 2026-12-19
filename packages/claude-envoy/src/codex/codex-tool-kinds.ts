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
import type { CodexImage } from "./codex-pictures"
import { type CodexFileChange, type CodexToolItem, commandLine } from "./codex-tool-items"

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

/** What a task tool a Codex terminal serves does to a task: starts one, forks one, gives one a
 *  later prompt, or waits for some (tui/src/dynamic_tools.rs:160-264 at rust-v0.171.0). Its other
 *  tools, such as `list_threads` or `set_thread_title`, touch no task's work. */
export type CodexTaskTool = "create" | "fork" | "message" | "wait"

const TASK_TOOLS: Readonly<Record<string, CodexTaskTool>> = {
  create_thread: "create",
  fork_thread: "fork",
  send_message_to_thread: "message",
  wait_threads: "wait",
}

/** Whether `namespace` is the task tools' own, as a client's tools or as an MCP server's. */
export function codexTasksNamespace(namespace: string | undefined): boolean {
  return (
    namespace === CODEX_TASKS_NAMESPACE || namespace === `${MCP_NAMESPACE}${CODEX_TASKS_NAMESPACE}`
  )
}

/** What the tool `name` in `namespace` does to a task, where it is a task tool that does one. */
export function codexTaskTool(
  name: string,
  namespace: string | undefined,
): CodexTaskTool | undefined {
  return codexTasksNamespace(namespace) && Object.hasOwn(TASK_TOOLS, name)
    ? TASK_TOOLS[name]
    : undefined
}

/** The kind of the tool `name` in `namespace`: a task tool that does a task's work is a subagent
 *  call, an MCP server's other tool `other`, whatever it is called, and every other by Codex's
 *  tools. */
export function codexToolKind(name: string, namespace?: string): AgentStreamToolKind {
  if (codexTaskTool(name, namespace) !== undefined) return "subagent"
  if (codexTasksNamespace(namespace) || namespace?.startsWith(MCP_NAMESPACE)) return "other"
  return (Object.hasOwn(KINDS, name) && KINDS[name]) || "other"
}

/** A record Codex completed for a call: every record but a subagent's activity, which a
 *  multi-agent V2 tool's call leaves beside its own output and which names no tool. */
export type CodexCallItem = Exclude<CodexToolItem, { readonly type: "subagent" }>

export function isCodexCallItem(item: CodexToolItem): item is CodexCallItem {
  return item.type !== "subagent"
}

/** Whether `item` is the record of a hosted call the model made, which that call's own response
 *  item follows under the record's id, so it is no call of its own (`hosted`). */
export function isHostedItem(item: CodexToolItem): boolean {
  return (item.type === "web-search" || item.type === "image-generation") && item.hosted === true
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

/** The line of an `exec_command` output's header, above its line `Output:`, while the command's
 *  process runs on (core/src/tools/context.rs:555-577 at rust-v0.171.0). */
const PROCESS_RUNNING = "Process running with session ID "

/** Whether the header of `output`, an `exec_command` call's output, says its process runs on. */
function processRuns(output: string): boolean {
  let running = false
  for (const line of output.split("\n", 8)) {
    if (line === "Output:") return running
    if (line.startsWith(PROCESS_RUNNING)) running = true
  }
  return false
}

/**
 * The status of a call's result drawn before Codex completed the call's record, for the parent's
 * rows, a subagent's rows and a subagent's card alike. Only an `exec_command` whose output's own
 * header says its process runs on is running, in a rollout that keeps every command's record
 * (`paginated`), which comes once the process exits; one written before this process began to
 * follow the session (`since`) is incomplete, as the process that ran it has ended. Any other
 * output is final: Codex refuses a command it cannot parse or prepare before it starts it, so such
 * a call has no record and no such header (core/src/tools/handlers/unified_exec/exec_command.rs:
 * 160-172, :208-215 at rust-v0.171.0).
 */
export function codexCommandStatus(
  call: { readonly toolName: string | undefined; readonly output: string; readonly at: number },
  rollout: { readonly paginated: boolean; readonly since: number },
): CodexResultFacts["status"] {
  if (call.toolName !== "exec_command" || !rollout.paginated || !processRuns(call.output)) {
    return undefined
  }
  return call.at >= rollout.since ? "in_progress" : "incomplete"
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

/** The token form of a value the Responses API encrypted (a Fernet token, `gAAAA…`). */
const CIPHERTEXT = /^gAAAA[A-Za-z0-9_-]+=*$/

/**
 * The words of the `message` of the call `name` with the arguments `args`, or none where Codex
 * marks that field encrypted and the value is ciphertext. Codex 0.171.0 marks it on multi-agent
 * V2's `send_message`, `followup_task` and `spawn_agent` (core/src/tools/handlers/
 * multi_agents_spec.rs:213-218, :246-251, :648-655), whose V2 form requires a `task_name` (:157)
 * that V1's does not have. The mark says where the Responses API may encrypt a value, not that it
 * did: a provider that encrypts nothing returns the words, so the value's own form tells which.
 */
function messageWords(name: string, args: Json): string | undefined {
  const said = words(args["message"])
  const marked =
    name === "send_message" ||
    name === "followup_task" ||
    (name === "spawn_agent" && args["task_name"] !== undefined)
  return said !== undefined && marked && CIPHERTEXT.test(said.trim()) ? undefined : said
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

/** A task tool's call from its arguments: only `create_thread` hands a task a prompt, titled by
 *  the task's own title (tui/src/dynamic_tools.rs:110-116 at rust-v0.171.0). A fork, a later prompt
 *  to a task and a wait start no task, so each is titled by its tool's name. */
function taskDescribed(task: CodexTaskTool, args: Json): Described {
  const prompt = words(args["prompt"])
  return task === "create" && prompt !== undefined ? subagentTask(prompt, words(args["title"])) : {}
}

/** The title a call of the tool `name` in `namespace` takes from its name alone: an MCP server's
 *  tool as Codex's terminal names it, its server and then the tool (tui/src/history_cell/
 *  mcp_preview.rs:30 at rust-v0.171.0). Any other call goes out titled by its tool's name
 *  (`AgentStreamPublisher`). */
function namedTitle(name: string, namespace: string | undefined): Described {
  return namespace?.startsWith(MCP_NAMESPACE)
    ? { title: `${namespace.slice(MCP_NAMESPACE.length)}.${name}` }
    : {}
}

/** A call's title and view from its arguments, as Codex holds them for the tool `name` in
 *  `namespace`. */
function fromArguments(name: string, namespace: string | undefined, raw: unknown): Described {
  const args = fields(raw)
  const task = codexTaskTool(name, namespace)
  if (task !== undefined && args !== undefined) {
    const described = taskDescribed(task, args)
    if (described.title !== undefined) return described
  }
  if (namespace?.startsWith(MCP_NAMESPACE) || codexTasksNamespace(namespace)) {
    return namedTitle(name, namespace)
  }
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
    // rust-v0.171.0). A V2 call whose message is ciphertext is named by what it holds in the
    // clear: a new subagent's `task_name`, else the `target` it writes to.
    case "spawn_agent":
    case "followup_task": {
      const task = messageWords(name, args) ?? words(args["task_name"])
      if (task !== undefined) return subagentTask(task)
      const target = words(args["target"])
      return target === undefined ? {} : { title: firstLine(target) }
    }
    case "send_message":
    case "send_input": {
      const said = messageWords(name, args) ?? words(args["target"]) ?? words(args["id"])
      return said === undefined ? {} : { title: firstLine(said) }
    }
    // A hosted picture's call holds the prompt Codex revised the model's request to
    // (protocol/src/models.rs:1370-1395 at rust-v0.171.0).
    case "image_generation": {
      const prompt = words(args["revised_prompt"])
      return prompt === undefined ? {} : { title: firstLine(prompt) }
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
      const prompt = words(item.prompt)
      return item.tool === "spawn_agent" && prompt !== undefined ? subagentTask(prompt) : {}
    }
    case "mcp":
    case "dynamic": {
      const args = fields(item.arguments)
      const task = codexTaskTool(item.tool, item.server)
      if (task !== undefined && args !== undefined) {
        const described = taskDescribed(task, args)
        if (described.title !== undefined) return described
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

/** The answer a task tool's record holds, as JSON, where it holds one. */
function taskAnswer(item: CodexToolItem): Json | undefined {
  if ((item.type !== "mcp" && item.type !== "dynamic") || item.failed) return undefined
  try {
    return fields(JSON.parse(item.output))
  } catch {
    return undefined
  }
}

/** The task a task tool's record says it created or forked (`{"threadId": …}`,
 *  tui/src/dynamic_tools.rs:515-656 and :657-741 at rust-v0.171.0), where it is one that did. */
export function codexCreatedTask(item: CodexToolItem): string | undefined {
  if (item.type !== "mcp" && item.type !== "dynamic") return undefined
  const task = codexTaskTool(item.tool, item.server)
  return task === "create" || task === "fork" ? words(taskAnswer(item)?.["threadId"]) : undefined
}

/**
 * The tasks the record of a task tool's call that starts none ties to the call: the task a
 * `send_message_to_thread` gave a later prompt, where its answer names the task its arguments name
 * (tui/src/dynamic_tools.rs:124-130, :743-794 at rust-v0.171.0); and each task a `wait_threads`
 * waited for, from its arguments' `targets`, where its answer reads that task, as the one that woke
 * it or one it polled (:146-159, :872-876, :993-1022, :1096-1102).
 */
function linkedTasks(item: CodexToolItem): string[] {
  if (item.type !== "mcp" && item.type !== "dynamic") return []
  const task = codexTaskTool(item.tool, item.server)
  const args = fields(item.arguments)
  const answer = taskAnswer(item)
  if (args === undefined || answer === undefined) return []
  if (task === "message") {
    const target = words(args["threadId"])
    return target !== undefined && target === words(answer["threadId"]) ? [target] : []
  }
  if (task !== "wait") return []
  const read = new Set<string>()
  const woke = words(fields(answer["wake"])?.["threadId"])
  if (woke !== undefined) read.add(woke)
  for (const poll of Array.isArray(answer["polls"]) ? answer["polls"] : []) {
    const polled = words(fields(fields(poll)?.["thread"])?.["id"])
    if (polled !== undefined) read.add(polled)
  }
  const targets = Array.isArray(args["targets"]) ? args["targets"] : []
  const waited = targets.flatMap((target) => words(fields(target)?.["threadId"]) ?? [])
  return [...new Set(waited)].filter((thread) => read.has(thread))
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
      const tied = created === undefined ? linkedTasks(item) : [created]
      return tied.length === 0 ? undefined : childrenView(tied)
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
 *  (`AgentStreamPublisher`). A subagent call that failed, or whose turn ended with no result,
 *  started no task its records name, so it asks for none and is titled by its tool's name. */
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
  const kind = codexToolKind(name, namespace)
  const status: AgentStreamToolStatus = facts?.incomplete
    ? "incomplete"
    : item === undefined
      ? "in_progress"
      : (itemStatus(item) ?? "completed")
  const described = item === undefined ? fromArguments(name, namespace, args) : fromItem(item)
  const { title, view } =
    described.view?.kind === "subagent" && (status === "failed" || status === "incomplete")
      ? namedTitle(name, namespace)
      : described
  const startedAt = item?.startedAt ?? dated(facts?.at)
  return {
    kind,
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
