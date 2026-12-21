import {
  AGENT_STREAM_TOOL_LIMITS,
  type AgentStreamDiff,
  type AgentStreamDiffHunk,
  type AgentStreamDiffLine,
  type AgentStreamPlan,
  type AgentStreamPlanStatus,
  type AgentStreamStartedChild,
  type AgentStreamToolCallView,
  type AgentStreamToolKind,
  type AgentStreamToolResultView,
  type AgentStreamToolStatus,
  agentStreamChildrenView,
  agentStreamFirstLine,
  agentStreamPlanUpdate,
  agentStreamQuestion,
  agentStreamQuestionView,
  capAgentStreamDiff,
  capAgentStreamLine,
  capAgentStreamPlan,
  capAgentStreamText,
} from "@legion/contracts"
import {
  type AgentStreamHostImage,
  type AgentStreamToolCallFields,
  type AgentStreamToolDescriber,
  type AgentStreamToolResultFields,
  agentStreamKey,
} from "@legion/pi-shared/agent-stream"
import type { AgentWorkResult } from "@legion/pi-shared/agent-work"
import { settledCallStatus } from "@legion/pi-shared/call-status"
import { dated } from "../record-times"
import { type Json, record } from "./codex-json"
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

/** How the record Codex completed for a call says the call ended (`codexItemEnd`). */
export type CodexCallEnd = "completed" | "failed" | "incomplete"

/** What a call row's message carries beside its tool-call part for the table of kinds: when the
 *  call's record was written, the namespace Codex names its tool in, whether that record says the
 *  Responses API encrypted none of its arguments, the record Codex completed for it where the
 *  row is drawn from that record alone (a code-mode script's nested call), and how that record
 *  says the call ended where the row is drawn from its arguments. */
export interface CodexCallFacts {
  readonly at: number
  readonly namespace?: string
  readonly plaintextArguments?: true
  readonly item?: CodexToolItem
  readonly end?: CodexCallEnd
}

/** An `update_plan` call's list, and the session's list before it, from its last `update_plan`
 *  call where it made one: the view of the call's result says what the update changed
 *  (`agentStreamPlanUpdate`). */
export interface CodexPlanUpdate {
  readonly plan: AgentStreamPlan
  readonly previous?: AgentStreamPlan
}

/** What a result row's message carries for the table of kinds: when its record was written, the
 *  record Codex completed for its call, the to-do update of an `update_plan` call, the pictures it
 *  holds inline, and whether its output is the one Codex writes for a call a stop cut
 *  (`codexStoppedOutput`). Its status is not among them: the session's work gives it where the
 *  call started any (`CodexCallWork`). */
export interface CodexResultFacts {
  readonly at: number
  readonly item?: CodexToolItem
  readonly plan?: CodexPlanUpdate
  readonly images?: readonly CodexImage[]
  readonly stopped?: true
}

/** The whole output Codex 0.171.0 writes for a call a stop cut: `aborted by user after <s>s`, an
 *  `exec_command`'s `Wall time: <s> seconds` then `aborted by user`, or `aborted before dispatch`
 *  (core/src/tools/parallel.rs:515-524 at rust-v0.171.0). That output sets no `success`
 *  (core/src/tools/context.rs:427) and `turn_aborted` names no call, so only these words say so. */
const STOPPED_OUTPUT =
  /^(?:aborted by user after \d+\.\ds|Wall time: \d+\.\d seconds\naborted by user|aborted before dispatch)$/

/** Whether `output` is all of the output Codex writes for a call a stop cut. */
export function codexStoppedOutput(output: string): boolean {
  return STOPPED_OUTPUT.test(output)
}

/** What the session's work says of a call's result (`CodexSubagents`): the status and end the
 *  work the call started gives it, else its own (`AgentWork.result`); the subagents the record
 *  `item` of a call says it started that the session's work holds; and each of them as the row of
 *  that call's result shows it now. */
export interface CodexCallWork {
  result(toolCallId: string, own: AgentWorkResult): AgentWorkResult
  children(item: CodexToolItem): readonly string[]
  startedChild(id: string): AgentStreamStartedChild | undefined
}

/** The lines of an `exec_command` output's header, above its line `Output:`, that name the
 *  command's process: exited with its code, or running on (core/src/tools/context.rs:555-577 at
 *  rust-v0.171.0). */
const PROCESS_EXITED = "Process exited with code "
const PROCESS_RUNNING = "Process running with session ID "

/** What the header of `output`, an `exec_command` call's output, says of the command's process. */
function processState(output: string): "running" | "exited" | undefined {
  let state: "running" | "exited" | undefined
  for (const line of output.split("\n", 8)) {
    if (line === "Output:") return state
    if (line.startsWith(PROCESS_RUNNING)) state = "running"
    else if (line.startsWith(PROCESS_EXITED)) state ??= "exited"
  }
  return undefined
}

/**
 * Whether the output of the call `call` says its process runs on, in a rollout that keeps every
 * command's record (`paginated`), which comes once the process exits: only an `exec_command`
 * whose output's own header says so. Any other output is final: Codex refuses a command it cannot
 * parse or prepare before it starts it, so such a call has no record and no such header
 * (core/src/tools/handlers/unified_exec/exec_command.rs:160-172, :208-215 at rust-v0.171.0).
 */
export function codexCommandRuns(
  call: { readonly toolName: string | undefined; readonly output: string },
  rollout: { readonly paginated: boolean },
): boolean {
  return (
    call.toolName === "exec_command" && rollout.paginated && processState(call.output) === "running"
  )
}

/**
 * Whether the record of the command whose result was drawn before it is still to come, and draws
 * that result again: an `exec_command` whose output's header names its process, in a rollout that
 * keeps every command's record (`paginated`). A process that exits while the call waits on it
 * gives its exit code in the output, while its record comes from a watcher of its own, which may
 * write it after that output (core/src/unified_exec/process_manager.rs:758-797,
 * async_watcher.rs:155-243 at rust-v0.171.0).
 */
export function codexCommandRecordComes(
  call: { readonly toolName: string | undefined; readonly output: string },
  rollout: { readonly paginated: boolean },
): boolean {
  return (
    call.toolName === "exec_command" && rollout.paginated && processState(call.output) !== undefined
  )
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

/** The name a picture of a row is listed under (`AgentStreamHostImage.locator`): the row's key
 *  (`agentStreamKey`) and the place of its part in the row's line, `[key, part]`, and for a row
 *  of the subagent `thread`'s own rollout, `[key, part, thread]`. */
export function codexImageLocator(key: string, part: number, thread?: string): string {
  return JSON.stringify(thread === undefined ? [key, part] : [key, part, thread])
}

/** The row's key, the part and the subagent's thread `locator` names, or undefined for one this
 *  session did not list. */
export function readCodexImageLocator(
  locator: string,
): { readonly key: string; readonly part: number; readonly thread?: string } | undefined {
  let parsed: unknown
  try {
    parsed = JSON.parse(locator)
  } catch {
    return undefined
  }
  if (!Array.isArray(parsed) || parsed.length < 2 || parsed.length > 3) return undefined
  const [key, part, thread] = parsed as unknown[]
  if (typeof key !== "string" || !isCount(part)) return undefined
  if (parsed.length === 2) return { key, part }
  return typeof thread === "string" ? { key, part, thread } : undefined
}

function words(value: unknown): string | undefined {
  return typeof value === "string" && value.trim() !== "" ? value : undefined
}

/** The namespace Codex names multi-agent V2's tools in (core/src/tools/router.rs:71 at
 *  rust-v0.171.0). */
const V2_NAMESPACE = "collaboration"

/** The multi-agent V2 tools whose `message` Codex marks encrypted
 *  (core/src/tools/handlers/multi_agents_spec.rs:213-218, :246-251, :650-656 at rust-v0.171.0). */
const SEALED_MESSAGE_TOOLS: Readonly<Record<string, true>> = {
  followup_task: true,
  send_message: true,
  spawn_agent: true,
}

/**
 * The words of the `message` of the call `name` in `namespace` with the arguments `args`, or none
 * where Codex reads that message as ciphertext: a multi-agent V2 tool that marks it encrypted,
 * whose record does not say the Responses API encrypted none of its arguments (`plaintext`). Codex
 * decides so itself whether it hands the subagent that message as words or as encrypted content
 * (core/src/tools/router.rs:69-85, core/src/tools/handlers/multi_agents_v2.rs:54-67 at
 * rust-v0.171.0), never by how the value looks.
 */
function messageWords(
  name: string,
  namespace: string | undefined,
  args: Json,
  plaintext: boolean,
): string | undefined {
  const sealed =
    namespace === V2_NAMESPACE && Object.hasOwn(SEALED_MESSAGE_TOOLS, name) && !plaintext
  return sealed ? undefined : words(args["message"])
}

/** A call's title and the view its arguments or its record give. */
interface Described {
  readonly title?: string
  readonly view?: AgentStreamToolCallView
}

function execute(command: string, cwd: string | undefined): Described {
  return {
    title: agentStreamFirstLine(command),
    view: {
      command: capAgentStreamLine(command),
      kind: "execute",
      ...(cwd && { cwd: capAgentStreamLine(cwd) }),
    },
  }
}

/** The title a subagent's task takes, on its call's view and on the subagent's own entry. */
export function codexTaskTitle(task: string): string {
  return capAgentStreamText(agentStreamFirstLine(task), AGENT_STREAM_TOOL_LIMITS.entryChars)
}

/** A call that hands a subagent the task `task`, titled by `title` where the call names one. */
function subagentTask(task: string, title?: string): Described {
  const entry = codexTaskTitle(task)
  return {
    title: title === undefined ? entry : agentStreamFirstLine(title),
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
    view: { kind: "edit", path: capAgentStreamLine(first.path), ...(diff && { diff }) },
  }
}

/** A `request_user_input` form's questions, each with the labels of its options
 *  (protocol/src/request_user_input.rs:15-42 at rust-v0.171.0), the first titling the call. */
function questionForm(asked: unknown): Described {
  const view = agentStreamQuestionView(
    (Array.isArray(asked) ? asked : []).flatMap((entry) => {
      const question = words(record(entry)?.["question"])
      if (question === undefined) return []
      const options = record(entry)?.["options"]
      const choices = (Array.isArray(options) ? options : []).flatMap(
        (option) => words(record(option)?.["label"]) ?? [],
      )
      return [agentStreamQuestion({ choices, question })]
    }),
  )
  return view === undefined ? {} : { title: agentStreamFirstLine(view.question.question), view }
}

const PLAN_STATUSES: readonly AgentStreamPlanStatus[] = ["pending", "in_progress", "completed"]

/** `update_plan`'s whole list, from its `plan`, each `{step, status}`
 *  (protocol/src/plan_tool.rs:6-29 at rust-v0.171.0), or undefined where it holds none. */
export function codexPlan(args: unknown): AgentStreamPlan | undefined {
  const steps = record(args)?.["plan"]
  if (!Array.isArray(steps)) return undefined
  return capAgentStreamPlan(
    steps.flatMap((raw) => {
      const step = record(raw)
      const content = words(step?.["step"])
      const status = PLAN_STATUSES.find((name) => name === step?.["status"])
      return content === undefined || status === undefined ? [] : [{ content, status }]
    }),
  )
}

/** The whole list the call `call` writes where it is a to-do update (`update_plan`), from its
 *  arguments as Codex records them; undefined for any other call, and for one whose arguments
 *  hold no list. */
export function codexUpdatedPlan(call: {
  readonly name: string
  readonly namespace?: string
  readonly arguments: string
}): AgentStreamPlan | undefined {
  if (codexToolKind(call.name, call.namespace) !== "plan") return undefined
  try {
    return codexPlan(JSON.parse(call.arguments))
  } catch {
    return undefined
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
 *  `namespace`, whose record says the Responses API encrypted none of them where `plaintext`. */
function fromArguments(
  name: string,
  namespace: string | undefined,
  raw: unknown,
  plaintext: boolean,
): Described {
  const args = record(raw)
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
      return path === undefined
        ? {}
        : { title: path, view: { kind: "read", path: capAgentStreamLine(path) } }
    }
    case "web_search": {
      const url = words(args["url"])
      const title = words(args["query"]) ?? url
      return {
        ...(title && { title: agentStreamFirstLine(title) }),
        ...(url && { view: { kind: "fetch", url: capAgentStreamLine(url) } }),
      }
    }
    case "tool_search": {
      const query = words(record(args["arguments"])?.["query"])
      return query === undefined
        ? {}
        : {
            title: agentStreamFirstLine(query),
            view: { kind: "search", query: capAgentStreamLine(query) },
          }
    }
    // A task a new subagent is handed (`spawn_agent`, either version), in its `message`
    // (core/src/tools/handlers/multi_agents_spec.rs at rust-v0.171.0). A V2 call whose message is
    // ciphertext is named by what it holds in the clear: a new subagent's `task_name`, else the
    // `target` it writes to.
    case "spawn_agent": {
      const task = messageWords(name, namespace, args, plaintext) ?? words(args["task_name"])
      if (task !== undefined) return subagentTask(task)
      const target = words(args["target"])
      return target === undefined ? {} : { title: agentStreamFirstLine(target) }
    }
    // A later task a subagent is handed starts no subagent, so it asks for none.
    case "followup_task": {
      const task = messageWords(name, namespace, args, plaintext) ?? words(args["target"])
      return task === undefined ? {} : { title: codexTaskTitle(task) }
    }
    case "send_message":
    case "send_input": {
      const said =
        messageWords(name, namespace, args, plaintext) ?? words(args["target"]) ?? words(args["id"])
      return said === undefined ? {} : { title: agentStreamFirstLine(said) }
    }
    // A hosted picture's call holds the prompt Codex revised the model's request to
    // (protocol/src/models.rs:1370-1395 at rust-v0.171.0).
    case "image_generation": {
      const prompt = words(args["revised_prompt"])
      return prompt === undefined ? {} : { title: agentStreamFirstLine(prompt) }
    }
    case "interrupt_agent":
    case "close_agent":
    case "resume_agent": {
      const target = words(args["target"]) ?? words(args["id"])
      return target === undefined ? {} : { title: agentStreamFirstLine(target) }
    }
    case "request_user_input":
      return questionForm(args["questions"])
    case "update_plan": {
      const plan = codexPlan(args)
      const explanation = words(args["explanation"])
      return {
        ...(explanation !== undefined && { title: agentStreamFirstLine(explanation) }),
        view: { kind: "plan", ...(plan !== undefined && { plan }) },
      }
    }
    case "create_goal":
    case "update_goal": {
      const goal = words(args["objective"]) ?? words(args["status"])
      return goal === undefined ? {} : { title: agentStreamFirstLine(goal) }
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
            view: { kind: "edit", path: capAgentStreamLine(first.path) },
          }
    }
    case "image-view":
      return { title: item.path, view: { kind: "read", path: capAgentStreamLine(item.path) } }
    case "collab": {
      const prompt = words(item.prompt)
      return item.tool === "spawn_agent" && prompt !== undefined ? subagentTask(prompt) : {}
    }
    case "mcp":
    case "dynamic": {
      const args = record(item.arguments)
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
        ...(title !== undefined && { title: agentStreamFirstLine(title) }),
        ...(item.url !== undefined && {
          view: { kind: "fetch", url: capAgentStreamLine(item.url) },
        }),
      }
    }
    case "image-generation":
      return item.prompt === undefined ? {} : { title: agentStreamFirstLine(item.prompt) }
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

/** How the record Codex completed for a call says the call's work ended: failed, stopped short
 *  (`incomplete`), else completed. */
export function codexItemEnd(item: CodexToolItem): CodexCallEnd {
  const status = itemStatus(item)
  return status === "failed" || status === "incomplete" ? status : "completed"
}

/** The answer a task tool's record holds, as JSON, where it holds one. */
function taskAnswer(item: CodexToolItem): Json | undefined {
  if ((item.type !== "mcp" && item.type !== "dynamic") || item.failed) return undefined
  try {
    return record(JSON.parse(item.output))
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
 * The tasks the record of a task tool's call that starts none names as the ones it acted on, any
 * task of the terminal's, which `codex-history.ts` follows again where the session's work holds
 * it: the task a `send_message_to_thread` gave a later prompt, where its answer names the task its
 * arguments name (tui/src/dynamic_tools.rs:124-130, :743-794 at rust-v0.171.0), which that prompt
 * runs again (`CodexSubagents`); and each task a `wait_threads` waited for, from its arguments'
 * `targets`, where its answer reads that task, as the one that woke it or one it polled (:146-159,
 * :872-876, :993-1022, :1096-1102).
 */
export function codexLinkedTasks(item: CodexToolItem): string[] {
  if (item.type !== "mcp" && item.type !== "dynamic") return []
  const task = codexTaskTool(item.tool, item.server)
  const args = record(item.arguments)
  const answer = taskAnswer(item)
  if (args === undefined || answer === undefined) return []
  if (task === "message") {
    const target = words(args["threadId"])
    return target !== undefined && target === words(answer["threadId"]) ? [target] : []
  }
  if (task !== "wait") return []
  const read = new Set<string>()
  const woke = words(record(answer["wake"])?.["threadId"])
  if (woke !== undefined) read.add(woke)
  for (const poll of Array.isArray(answer["polls"]) ? answer["polls"] : []) {
    const polled = words(record(record(poll)?.["thread"])?.["id"])
    if (polled !== undefined) read.add(polled)
  }
  const targets = Array.isArray(args["targets"]) ? args["targets"] : []
  const waited = targets.flatMap((target) => words(record(target)?.["threadId"]) ?? [])
  return [...new Set(waited)].filter((thread) => read.has(thread))
}

/** What only a call's result says, from the record Codex completed for the call, and the
 *  subagents the call started that the session's work holds (`CodexCallWork.children`), each as
 *  its row shows it now (`CodexCallWork.startedChild`). */
function resultView(
  item: CodexToolItem,
  work: CodexCallWork,
): AgentStreamToolResultView | undefined {
  switch (item.type) {
    case "command":
      return { kind: "execute", ...(item.exitCode !== undefined && { exitCode: item.exitCode }) }
    case "file-change": {
      const diff = changeDiff(item.changes)
      return diff === undefined ? undefined : { diff, kind: "edit" }
    }
    default: {
      const children = work.children(item)
      return children.length === 0
        ? undefined
        : agentStreamChildrenView(children, (id) => work.startedChild(id))
    }
  }
}

/** A call's fields: its kind by its name and namespace, its title and view from the record Codex
 *  completed for it where its row is drawn from that record, else from its arguments, its status,
 *  and when it started. A call this describes no title of goes out titled by its tool's name
 *  (`AgentStreamPublisher`). A call with no record reads `in_progress` until its turn ended with
 *  no result to it (`turnEnded`, `settledCallStatus`), and one drawn from its arguments reads as
 *  its record says it ended where that record came (`end`). A subagent call that failed or ended
 *  `incomplete` started no task its records name, so it asks for none and is titled by its tool's
 *  name. */
export function codexCallFields(
  name: string,
  args: unknown,
  facts: CodexCallFacts | undefined,
  turnEnded = false,
): AgentStreamToolCallFields {
  const item = facts?.item
  const namespace =
    item?.type === "mcp"
      ? `${MCP_NAMESPACE}${item.server ?? ""}`
      : item?.type === "dynamic"
        ? item.server
        : facts?.namespace
  const kind = codexToolKind(name, namespace)
  const status = settledCallStatus(
    item === undefined ? (facts?.end ?? "in_progress") : (itemStatus(item) ?? "completed"),
    turnEnded,
  )
  const described =
    item === undefined
      ? fromArguments(name, namespace, args, facts?.plaintextArguments === true)
      : fromItem(item)
  const { title, view } =
    described.view?.kind === "subagent" && (status === "failed" || status === "incomplete")
      ? namedTitle(name, namespace)
      : described
  const startedAt = item?.startedAt ?? dated(facts?.at)
  return {
    kind,
    ...(status !== undefined && { status }),
    ...(title && { title }),
    ...(startedAt !== undefined && { startedAt }),
    ...(view && { view }),
  }
}

/** The fields of the result of the call `toolCallId`: its status and end, and its view. Its own
 *  status and end are what the record Codex completed for it says, and one with no record is
 *  final at its own time, `incomplete` where a stop cut the call (`stopped`); the work the call
 *  started gives both in their place (`work`). Its view is a to-do update's change against the
 *  list before it, else what only that record says, and the subagents it ties the call to that
 *  the session's work holds. */
export function codexResultFields(
  facts: CodexResultFacts | undefined,
  toolCallId: string | undefined,
  work: CodexCallWork,
): Omit<AgentStreamToolResultFields, "images"> {
  const item = facts?.item
  const ownStatus =
    item !== undefined
      ? (itemStatus(item) ?? "completed")
      : facts?.stopped === true
        ? "incomplete"
        : "completed"
  const ownEnd = ownStatus === "in_progress" ? undefined : (item?.endedAt ?? dated(facts?.at))
  const own: AgentWorkResult =
    ownEnd === undefined ? { status: ownStatus } : { endedAt: ownEnd, status: ownStatus }
  const { endedAt, status } = toolCallId === undefined ? own : work.result(toolCallId, own)
  const view =
    facts?.plan !== undefined
      ? agentStreamPlanUpdate(facts.plan.previous, facts.plan.plan)
      : item === undefined
        ? undefined
        : resultView(item, work)
  return {
    status,
    ...(endedAt !== undefined && { endedAt }),
    ...(view && { view }),
  }
}

/** The pictures `images` of the row `message`, each listed by the row's key and its part, and by
 *  the subagent `thread` a row of a subagent's own rollout names (`codexChildRows`). */
function listedImages(images: unknown, message: unknown): AgentStreamHostImage[] | undefined {
  const key = agentStreamKey(message)
  if (!Array.isArray(images) || key === null) return undefined
  const thread = record(message)?.["thread"]
  return (images as readonly CodexImage[]).map((image) => ({
    bytes: image.bytes,
    locator: codexImageLocator(key, image.part, typeof thread === "string" ? thread : undefined),
    mimeType: capAgentStreamLine(image.mimeType),
  }))
}

/**
 * The table of kinds the session's publisher reads each row with (`describeTools`): each row
 * `codexRow` draws carries the facts it needs (`CodexCallFacts`, `CodexResultFacts`, a person's
 * message's `images`), so a row drawn again for a page reads as it read live, and a result reads
 * its status from the session's work (`work`) each time it is drawn, so a result drawn again
 * (`redrawResult`), replayed or paged reads that work as it is then.
 */
export function codexToolDescriber(work: CodexCallWork): AgentStreamToolDescriber {
  return {
    call: (call, message, _streaming, turnEnded) =>
      codexCallFields(
        call.name,
        call.arguments,
        record(message)?.["tool"] as CodexCallFacts,
        turnEnded,
      ),
    images: (message) =>
      record(message)?.["role"] === "user"
        ? listedImages(record(message)?.["images"], message)
        : undefined,
    result: (message) => {
      const facts = record(message)?.["tool"] as CodexResultFacts | undefined
      const toolCallId = record(message)?.["toolCallId"]
      const images = listedImages(facts?.images, message)
      return {
        ...codexResultFields(facts, typeof toolCallId === "string" ? toolCallId : undefined, work),
        ...(images && { images }),
      }
    },
  }
}
