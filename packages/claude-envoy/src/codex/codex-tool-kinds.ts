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

export const CODEX_TASKS_NAMESPACE = "codex_tui"

const MCP_NAMESPACE = "mcp__"

export type CodexTaskTool = "create" | "fork" | "message" | "wait"

const TASK_TOOLS: Readonly<Record<string, CodexTaskTool>> = {
  create_thread: "create",
  fork_thread: "fork",
  send_message_to_thread: "message",
  wait_threads: "wait",
}

export function codexTasksNamespace(namespace: string | undefined): boolean {
  return (
    namespace === CODEX_TASKS_NAMESPACE || namespace === `${MCP_NAMESPACE}${CODEX_TASKS_NAMESPACE}`
  )
}

export function codexTaskTool(
  name: string,
  namespace: string | undefined,
): CodexTaskTool | undefined {
  return codexTasksNamespace(namespace) && Object.hasOwn(TASK_TOOLS, name)
    ? TASK_TOOLS[name]
    : undefined
}

export function codexToolKind(name: string, namespace?: string): AgentStreamToolKind {
  if (codexTaskTool(name, namespace) !== undefined) return "subagent"
  if (codexTasksNamespace(namespace) || namespace?.startsWith(MCP_NAMESPACE)) return "other"
  return (Object.hasOwn(KINDS, name) && KINDS[name]) || "other"
}

export type CodexCallItem = Exclude<CodexToolItem, { readonly type: "subagent" }>

export function isCodexCallItem(item: CodexToolItem): item is CodexCallItem {
  return item.type !== "subagent"
}

export function isHostedItem(item: CodexToolItem): boolean {
  return (item.type === "web-search" || item.type === "image-generation") && item.hosted === true
}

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

export type CodexCallEnd = "completed" | "failed" | "incomplete"

export interface CodexCallFacts {
  readonly at: number
  readonly namespace?: string
  readonly plaintextArguments?: true
  readonly item?: CodexToolItem
  readonly end?: CodexCallEnd
}

export interface CodexPlanUpdate {
  readonly plan: AgentStreamPlan
  readonly previous?: AgentStreamPlan
}

export interface CodexResultFacts {
  readonly at: number
  readonly item?: CodexToolItem
  readonly plan?: CodexPlanUpdate
  readonly images?: readonly CodexImage[]
  readonly stopped?: true
}

const STOPPED_OUTPUT =
  /^(?:aborted by user after \d+\.\ds|Wall time: \d+\.\d seconds\naborted by user|aborted before dispatch)$/

export function codexStoppedOutput(output: string): boolean {
  return STOPPED_OUTPUT.test(output)
}

export interface CodexCallWork {
  result(toolCallId: string, own: AgentWorkResult): AgentWorkResult
  children(item: CodexToolItem): readonly string[]
  startedChild(id: string): AgentStreamStartedChild | undefined
}

const PROCESS_EXITED = "Process exited with code "
const PROCESS_RUNNING = "Process running with session ID "

function processState(output: string): "running" | "exited" | undefined {
  let state: "running" | "exited" | undefined
  for (const line of output.split("\n", 8)) {
    if (line === "Output:") return state
    if (line.startsWith(PROCESS_RUNNING)) state = "running"
    else if (line.startsWith(PROCESS_EXITED)) state ??= "exited"
  }
  return undefined
}

export function codexCommandRuns(
  call: { readonly toolName: string | undefined; readonly output: string },
  rollout: { readonly paginated: boolean },
): boolean {
  return (
    call.toolName === "exec_command" && rollout.paginated && processState(call.output) === "running"
  )
}

export function codexCommandRecordComes(
  call: { readonly toolName: string | undefined; readonly output: string },
  rollout: { readonly paginated: boolean },
): boolean {
  return (
    call.toolName === "exec_command" && rollout.paginated && processState(call.output) !== undefined
  )
}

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

export function codexImageLocator(key: string, part: number, thread?: string): string {
  return JSON.stringify(thread === undefined ? [key, part] : [key, part, thread])
}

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

const V2_NAMESPACE = "collaboration"

const SEALED_MESSAGE_TOOLS: Readonly<Record<string, true>> = {
  followup_task: true,
  send_message: true,
  spawn_agent: true,
}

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

export function codexTaskTitle(task: string): string {
  return capAgentStreamText(agentStreamFirstLine(task), AGENT_STREAM_TOOL_LIMITS.entryChars)
}

function subagentTask(task: string, title?: string): Described {
  const entry = codexTaskTitle(task)
  return {
    title: title === undefined ? entry : agentStreamFirstLine(title),
    view: { kind: "subagent", tasks: [{ title: entry }] },
  }
}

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

function taskDescribed(task: CodexTaskTool, args: Json): Described {
  const prompt = words(args["prompt"])
  return task === "create" && prompt !== undefined ? subagentTask(prompt, words(args["title"])) : {}
}

function namedTitle(name: string, namespace: string | undefined): Described {
  return namespace?.startsWith(MCP_NAMESPACE)
    ? { title: `${namespace.slice(MCP_NAMESPACE.length)}.${name}` }
    : {}
}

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
    case "spawn_agent": {
      const task = messageWords(name, namespace, args, plaintext) ?? words(args["task_name"])
      if (task !== undefined) return subagentTask(task)
      const target = words(args["target"])
      return target === undefined ? {} : { title: agentStreamFirstLine(target) }
    }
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

export function codexItemFailed(item: CodexToolItem): boolean {
  return itemStatus(item) === "failed"
}

export function codexItemEnd(item: CodexToolItem): CodexCallEnd {
  const status = itemStatus(item)
  return status === "failed" || status === "incomplete" ? status : "completed"
}

function taskAnswer(item: CodexToolItem): Json | undefined {
  if ((item.type !== "mcp" && item.type !== "dynamic") || item.failed) return undefined
  try {
    return record(JSON.parse(item.output))
  } catch {
    return undefined
  }
}

export function codexCreatedTask(item: CodexToolItem): string | undefined {
  if (item.type !== "mcp" && item.type !== "dynamic") return undefined
  const task = codexTaskTool(item.tool, item.server)
  return task === "create" || task === "fork" ? words(taskAnswer(item)?.["threadId"]) : undefined
}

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

export function codexToolDescriber(
  work: CodexCallWork,
  managed = false,
): AgentStreamToolDescriber {
  return {
    call: (call, message, _streaming, turnEnded) => {
      const fields = codexCallFields(
        call.name,
        call.arguments,
        record(message)?.["tool"] as CodexCallFacts,
        turnEnded,
      )
      if (managed && fields.kind === "question") {
        const { title, view, ...rest } = fields
        return { ...rest, kind: "other" }
      }
      return fields
    },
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
