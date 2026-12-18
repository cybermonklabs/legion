import {
  AGENT_STREAM_TOOL_LIMITS,
  type AgentStreamDiff,
  type AgentStreamDiffFile,
  type AgentStreamDiffHunk,
  type AgentStreamDiffLine,
  type AgentStreamImage,
  type AgentStreamToolCallView,
  type AgentStreamToolKind,
  type AgentStreamToolResultView,
  type AgentStreamToolStatus,
  capAgentStreamText,
} from "@legion/contracts"
import type {
  AgentStreamToolCallFields,
  AgentStreamToolDescriber,
  AgentStreamToolResultFields,
} from "@legion/pi-shared/agent-stream"
import {
  type CodexFileChange,
  type CodexImage,
  type CodexToolItem,
  commandLine,
} from "./codex-transcript"

/**
 * Codex's tools to the contract's kinds. Codex 0.171.0's default tools, and the multi-agent tools
 * a `tool_search` brings in (namespace `multi_agent_v1`); every other tool, an MCP tool among
 * them, and `create_goal`, `get_goal` and `update_goal`, are `other`.
 */
const KINDS: Readonly<Record<string, AgentStreamToolKind>> = {
  apply_patch: "edit",
  close_agent: "subagent",
  exec_command: "execute",
  local_shell: "execute",
  request_user_input: "question",
  resume_agent: "subagent",
  send_input: "subagent",
  spawn_agent: "subagent",
  tool_search: "search",
  view_image: "read",
  wait_agent: "subagent",
  web_search: "fetch",
  write_stdin: "execute",
}

export function codexToolKind(name: string): AgentStreamToolKind {
  return (Object.hasOwn(KINDS, name) && KINDS[name]) || "other"
}

/** The tool a record Codex completed is the call of, as its model names that tool: a code-mode
 *  script's nested call has no call of its own to name it. */
export function codexItemTool(item: CodexToolItem): string {
  switch (item.type) {
    case "command":
      return "exec_command"
    case "file-change":
      return "apply_patch"
    case "image-view":
      return "view_image"
    case "collab":
      return item.tool === "wait" ? "wait_agent" : item.tool
  }
}

/** What a call row's message carries beside its tool-call part for the table of kinds: when the
 *  call's record was written, the record Codex completed for it where the row is drawn from that
 *  record alone (a code-mode script's nested call), and whether its turn ended with no result. */
export interface CodexCallFacts {
  readonly at: number
  readonly item?: CodexToolItem
  readonly incomplete?: true
}

/** What a result row's message carries for the table of kinds: when its record was written, the
 *  record Codex completed for its call, and the pictures it holds inline. */
export interface CodexResultFacts {
  readonly at: number
  readonly item?: CodexToolItem
  readonly images?: readonly CodexImage[]
}

/** A cursor this session mints for a page it answers itself: a piece of a picture's bytes, from
 *  `offset` in its base64, of the row `owner` names (`r:<call>` for a result, `u:<row>` for a
 *  person's message); or a page of a subagent's own rows, the newest before the `end`th. */
export type CodexCursor =
  | {
      readonly kind: "image"
      readonly owner: string
      readonly part: number
      readonly offset: number
    }
  | { readonly kind: "child"; readonly thread: string; readonly end?: number }

export function codexCursorBody(cursor: CodexCursor): string {
  return JSON.stringify(
    cursor.kind === "image"
      ? ["i", cursor.owner, cursor.part, cursor.offset]
      : cursor.end === undefined
        ? ["c", cursor.thread]
        : ["c", cursor.thread, cursor.end],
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
  const [kind, name, first, second] = parsed as unknown[]
  if (typeof name !== "string") return undefined
  if (kind === "i" && isCount(first) && isCount(second)) {
    return { kind: "image", offset: second, owner: name, part: first }
  }
  if (kind !== "c" || second !== undefined) return undefined
  if (first === undefined) return { kind: "child", thread: name }
  return isCount(first) ? { end: first, kind: "child", thread: name } : undefined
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

function subagentTask(task: string): Described {
  const title = capAgentStreamText(firstLine(task), AGENT_STREAM_TOOL_LIMITS.entryChars)
  return { title, view: { kind: "subagent", tasks: [{ title }] } }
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

/** The diff `files` make, each file's hunks while their lines fit `diffLines` and `diffChars`
 *  across every file, the lines past either counted as left out. Undefined where no file has a
 *  line. */
function cappedDiff(files: readonly AgentStreamDiffFile[]): AgentStreamDiff | undefined {
  const { diffChars, diffLines } = AGENT_STREAM_TOOL_LIMITS
  let lines = 0
  let chars = 0
  let omitted = 0
  const kept: AgentStreamDiffFile[] = []
  for (const file of files) {
    const hunks: AgentStreamDiffHunk[] = []
    for (const hunk of file.hunks) {
      const fitting: AgentStreamDiffLine[] = []
      for (const line of hunk.lines) {
        if (lines < diffLines && chars + line.text.length <= diffChars) {
          fitting.push(line)
          lines += 1
          chars += line.text.length
        } else {
          omitted += 1
        }
      }
      if (fitting.length > 0) hunks.push({ ...hunk, lines: fitting })
    }
    if (hunks.length > 0) kept.push({ hunks, path: capLine(file.path) })
  }
  if (kept.length === 0) return undefined
  return { files: kept, ...(omitted > 0 && { omitted }) }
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
  return cappedDiff(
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
    ? cappedDiff(files.map((file) => wholeFile(file.path, file.added, "added")))
    : undefined
  return {
    title: files.map((file) => file.path).join(", "),
    view: { kind: "edit", path: capLine(first.path), ...(diff && { diff }) },
  }
}

/** A call's title and view from its arguments, as Codex holds them for the tool `name`. */
function fromArguments(name: string, raw: unknown): Described {
  if (name === "apply_patch") {
    const patch = typeof raw === "string" ? raw : words(fields(raw)?.["input"])
    return patch === undefined ? {} : patchDescribed(patch)
  }
  const args = fields(raw)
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
    case "spawn_agent": {
      const message = words(args["message"])
      return message === undefined ? {} : subagentTask(message)
    }
    case "request_user_input": {
      const asked = fields(Array.isArray(args["questions"]) ? args["questions"][0] : undefined)
      const question = words(asked?.["question"])
      if (asked === undefined || question === undefined) return {}
      const { entryChars, questionChoices } = AGENT_STREAM_TOOL_LIMITS
      const choices = (Array.isArray(asked["options"]) ? asked["options"] : []).flatMap(
        (option) => {
          const label = words(fields(option)?.["label"])
          return label === undefined ? [] : [capAgentStreamText(label, entryChars)]
        },
      )
      return {
        title: firstLine(question),
        view: {
          kind: "question",
          question: {
            choices: choices.slice(0, questionChoices),
            question: capAgentStreamText(question, entryChars),
          },
        },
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
    case "collab":
      return item.tool === "spawn_agent" && item.prompt !== undefined
        ? subagentTask(item.prompt)
        : {}
  }
}

/** A record's status as the contract names it: `declined` and `errored` are failures. */
function itemStatus(item: CodexToolItem): AgentStreamToolStatus | undefined {
  if (item.type === "image-view") return "completed"
  switch (item.status) {
    case "completed":
      return "completed"
    case "failed":
    case "declined":
    case "errored":
      return "failed"
    case "in_progress":
      return "in_progress"
    default:
      return undefined
  }
}

/** Whether the record Codex completed for a call says the call failed. */
export function codexItemFailed(item: CodexToolItem): boolean {
  return itemStatus(item) === "failed"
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
        ? {
            children: item.agents
              .slice(0, AGENT_STREAM_TOOL_LIMITS.subagentTasks)
              .map((agent) => capLine(agent.thread)),
            kind: "subagent",
          }
        : undefined
    case "image-view":
      return undefined
  }
}

/** A time a record of the rollout gives, where it gives one: an undated line reads at 0. */
function dated(at: number | undefined): number | undefined {
  return at === undefined || at <= 0 ? undefined : at
}

/** A call's fields: its kind by its name, its title and view from the record Codex completed for
 *  it where its row is drawn from that record, else from its arguments, its status, and when it
 *  started. */
export function codexCallFields(
  name: string,
  args: unknown,
  facts: CodexCallFacts | undefined,
): AgentStreamToolCallFields {
  const item = facts?.item
  const { title, view } = item === undefined ? fromArguments(name, args) : fromItem(item)
  const status: AgentStreamToolStatus = facts?.incomplete
    ? "incomplete"
    : item === undefined
      ? "in_progress"
      : (itemStatus(item) ?? "completed")
  const startedAt = item?.startedAt ?? dated(facts?.at)
  return {
    kind: codexToolKind(name),
    status,
    ...(title && { title }),
    ...(startedAt !== undefined && { startedAt }),
    ...(view && { view }),
  }
}

/** A result's fields: its final status and end, and the view only its call's record gives. */
export function codexResultFields(
  facts: CodexResultFacts | undefined,
): Omit<AgentStreamToolResultFields, "images"> {
  const item = facts?.item
  const status = (item === undefined ? undefined : itemStatus(item)) ?? "completed"
  const endedAt = item?.endedAt ?? dated(facts?.at)
  const view = item === undefined ? undefined : resultView(item)
  return {
    status,
    ...(endedAt !== undefined && { endedAt }),
    ...(view && { view }),
  }
}

/** `images` of the row `owner` names, each with a cursor for its bytes. */
function mintedImages(
  images: unknown,
  owner: string,
  mint: (body: string) => string | undefined,
): AgentStreamImage[] | undefined {
  if (!Array.isArray(images)) return undefined
  const minted: AgentStreamImage[] = []
  for (const image of (images as readonly CodexImage[]).slice(0, AGENT_STREAM_TOOL_LIMITS.images)) {
    const cursor = mint(codexCursorBody({ kind: "image", offset: 0, owner, part: image.part }))
    if (cursor !== undefined) {
      minted.push({ bytes: image.bytes, cursor, mimeType: capLine(image.mimeType) })
    }
  }
  return minted.length === 0 ? undefined : minted
}

/** The owner a picture's cursor names its row by: a result by its call, a person's message by
 *  its row's id. */
export function codexImageOwner(message: unknown): string | undefined {
  const row = fields(message)
  if (row?.["role"] === "toolResult" && typeof row["toolCallId"] === "string") {
    return `r:${row["toolCallId"]}`
  }
  return row?.["role"] === "user" && typeof row["streamId"] === "string"
    ? `u:${row["streamId"]}`
    : undefined
}

/**
 * The table of kinds the session's publisher reads each row with (`describeTools`): each row
 * `codexRow` draws carries the facts it needs (`CodexCallFacts`, `CodexResultFacts`, a person's
 * message's `images`), so a row drawn again for a page reads as it read live. `mint` is the
 * publisher's `mintCursor`.
 */
export function codexToolDescriber(
  mint: (body: string) => string | undefined,
): AgentStreamToolDescriber {
  return {
    call: (call, message) =>
      codexCallFields(call.name, call.arguments, fields(message)?.["tool"] as CodexCallFacts),
    images: (message) => {
      const owner = codexImageOwner(message)
      return owner === undefined
        ? undefined
        : mintedImages(fields(message)?.["images"], owner, mint)
    },
    result: (message) => {
      const facts = fields(message)?.["tool"] as CodexResultFacts | undefined
      const owner = codexImageOwner(message)
      const images = owner === undefined ? undefined : mintedImages(facts?.images, owner, mint)
      return { ...codexResultFields(facts), ...(images && { images }) }
    },
  }
}
