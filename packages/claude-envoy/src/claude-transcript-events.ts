import { win32 } from "node:path"
import { AGENT_STREAM_LIMITS, capAgentStreamText, PICTURE_PLACEHOLDER } from "@legion/contracts"
import { messageFor } from "@legion/envoy-client/errors"
import {
  type AgentStreamEvent,
  type AgentStreamPosition,
  conversationPlace,
  type PositionedAgentStreamEvent,
} from "@legion/pi-shared/agent-stream"
import { rememberBoundedEntry } from "./bounded-set"
import { followTranscript, type TranscriptFollower } from "./codex/codex-transcript"
import { waitForTranscript } from "./legion-claim"

// Only Claude's own runtime UUID can name a file, not a fixed Envoy identity or a path.
const SESSION_UUID = /^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$/i

// Native kinds are short identifiers, not paths, display names, or markup.
const ATTACHMENT_KIND = /^[a-z][a-z0-9_]{0,63}$/

// Keep native-only projections here too: raw mod copies must stay private.
// The other entries are non-conversation records, protected snapshots, or synthetic companions.
const PRIVATE_ATTACHMENTS: Readonly<Record<string, true>> = {
  advisor_stripped: true,
  already_read_file: true,
  async_hook_response_batch: true,
  attention_budget: true,
  audio_transcript: true,
  autocheckpointing: true,
  background_task_status: true,
  command_permissions: true,
  compaction_reminder: true,
  companion_intro: true,
  context_efficiency: true,
  context_tip: true,
  credential_org: true,
  current_session_memory: true,
  deferred_tools_record: true,
  directory: true,
  echo_activities: true,
  edited_image_file: true,
  file: true,
  fold_nudge: true,
  goal_status: true,
  goals: true,
  hook_cancelled: true,
  hook_deferred_tool: true,
  hook_error_during_execution: true,
  hook_non_blocking_error: true,
  hook_permission_decision: true,
  hook_plugin_listing: true,
  hook_system_message: true,
  inlined_image_paths: true,
  max_turns_reached: true,
  pen_mode_enter: true,
  pen_mode_exit: true,
  poll_events: true,
  prefix_delta: true,
  project_doc_reads: true,
  projects_thread_ask: true,
  prompt_render_point: true,
  prompt_snapshot: true,
  session_cron_carry: true,
  session_settings: true,
  structured_output: true,
  system_prompt: true,
  task_progress: true,
  teammate_shutdown_batch: true,
  thinking_drop: true,
  thinking_reminder: true,
  thinking_stripped: true,
  todo: true,
  tool_host_result_lines: true,
  ultramemory: true,
  ultrawork_request: true,
  verify_plan_reminder: true,
  withheld_memory: true,
}

export function isPrivateAttachment(name: string | undefined): boolean {
  return name !== undefined && Object.hasOwn(PRIVATE_ATTACHMENTS, name)
}

const ATTACHMENT_NAMES: Readonly<Record<string, string>> = {
  agent_listing_delta: "agent list change",
  date: "date context",
  deferred_tools_delta: "tool list change",
  environment: "environment context",
  invoked_skills: "invoked skills",
  mcp_instructions_delta: "MCP instructions change",
  model: "model identity",
  remote_session_change: "remote session change",
  session_context: "session context",
  skill_listing: "skill list change",
  task_reminder: "task reminder",
  total_tokens_reminder: "token count",
}

const HOOK_LABELS: Readonly<Record<string, string>> = {
  hook_additional_context: "hook context",
  hook_blocking_error: "hook blocking error",
  hook_stopped_continuation: "hook stopped continuation",
  hook_success: "hook success",
}
const HOOK_EVENT_NAME = /^[A-Za-z][A-Za-z0-9]{0,63}$/
const ROOT = /^(?:file:[\\/]*(?:[a-z]:[\\/]*)?|(?:~|[a-z]:)?[\\/]*)/i
const USER_OR_HOST = /^(?:file:)?(?:~[^\\/]|[\\/]{2}[^\\/])/i
// With `.`, these are the path-name characters that join a value to a longer name or word.
const NAME_CHAR = /[A-Za-z0-9_-]/

/** A guarded attachment sometimes also appears as a mod notice or delivery. */
export function isSupplementalAttachment(name: string | undefined): boolean {
  return (
    name !== undefined &&
    (name === "hook_additional_context" || Object.hasOwn(ATTACHMENT_NAMES, name))
  )
}

function fields(value: unknown): Record<string, unknown> | undefined {
  return value !== null && typeof value === "object"
    ? (value as Record<string, unknown>)
    : undefined
}

/** Native mention renderings narrate tool calls with absolute paths. Read only public fields. */
function nativeMentionText(
  type: "file" | "directory",
  attachment: Record<string, unknown>,
): string {
  const { partChars } = AGENT_STREAM_LIMITS
  const displayPath = attachment["displayPath"]
  // Keep path.relative's ../ names. Without a cwd, only an absolute fallback's basename is public.
  const path =
    typeof displayPath === "string" && displayPath !== ""
      ? displayPath
      : attachment[type === "file" ? "filename" : "path"]
  let name = ""
  if (typeof path === "string") {
    if (win32.isAbsolute(path)) name = win32.parse(path).base
    else if (!/^(?:~(?:[\\/]|$)|[a-z][a-z0-9+.-]*:)/i.test(path)) name = path
  }
  let text = capAgentStreamText(name, partChars)
  if (text.length > partChars) return text
  const append = (value: string): boolean => {
    // Bound each input before concatenation, and stop walking cells when the output is cut.
    text = capAgentStreamText(
      `${text}${text === "" ? "" : "\n"}${value.slice(0, partChars + 1)}`,
      partChars,
    )
    return text.length <= partChars
  }
  if (type === "directory") {
    const listing = attachment["content"]
    append(typeof listing === "string" ? listing || "[empty directory]" : "[directory]")
    return text
  }
  // In 2.1.311 zHe checks overTokenLimit && fBe() before even using a saved rendering.
  // The journal does not record that gate, so neither raw content nor rendered words prove admission.
  if (attachment["overTokenLimit"] === true) {
    append("File contents omitted. The record does not confirm whether they reached the model.")
    return text
  }
  const content = fields(attachment["content"])
  const file = fields(content?.["file"])
  switch (content?.["type"]) {
    case "text": {
      const body = file?.["content"]
      append(typeof body === "string" ? body || "[empty file]" : "[file]")
      break
    }
    case "image":
      append(PICTURE_PLACEHOLDER)
      break
    case "notebook":
      if (!append("[notebook]")) break
      for (const rawCell of items(file?.["cells"])) {
        const cell = fields(rawCell)
        const source = cell?.["source"]
        if (typeof source === "string" && source !== "" && !append(source)) return text
        for (const rawOutput of items(cell?.["outputs"])) {
          const output = fields(rawOutput)
          const body = output?.["text"]
          if (typeof body === "string" && body !== "" && !append(body)) return text
          if (output?.["image"] !== undefined && !append(PICTURE_PLACEHOLDER)) return text
        }
      }
      break
    case "pdf":
      append("[pdf]")
      break
    default:
      append("[file]")
  }
  return text
}

/** Claude's recorded rendering is an array of string or text-only message bodies (qbs / Xbs). */
function renderedText(value: unknown): string | undefined {
  if (!Array.isArray(value)) return undefined
  let content = ""
  for (const block of value as readonly unknown[]) {
    const body = fields(block)?.["content"]
    if (typeof body === "string" && body !== "") {
      content = content === "" ? body : `${content}\n${body}`
    } else if (Array.isArray(body) && body.length > 0) {
      for (const rawPart of body as readonly unknown[]) {
        const part = fields(rawPart)
        const text = part?.["text"]
        if (part?.["type"] !== "text" || typeof text !== "string" || text === "") return undefined
        content = content === "" ? text : `${content}\n${text}`
      }
    } else return undefined
  }
  return content === "" ? undefined : content
}

function items(value: unknown): readonly unknown[] {
  return Array.isArray(value) ? value : []
}

/**
 * Replace a value only where it stands as a whole path, not inside a name like `src/app/main.ts`
 * or `/app.old`: no ASCII letter, digit, `.`, `_` or `-` may touch it, but a `.` that ends a
 * sentence may follow. A value that ends in a separator already ends where a child name starts.
 */
function replaceWholePath(text: string, value: string, replacement: string): string {
  const separated = value.endsWith("/") || value.endsWith("\\")
  let sanitized = ""
  let kept = 0
  let at = text.indexOf(value)
  while (at !== -1) {
    const end = at + value.length
    const before = text.charAt(at - 1)
    const after = text.charAt(end)
    if (
      before !== "." &&
      !NAME_CHAR.test(before) &&
      (separated || !NAME_CHAR.test(after === "." ? text.charAt(end + 1) : after))
    ) {
      sanitized += text.slice(kept, at) + replacement
      kept = end
      at = text.indexOf(value, end)
    } else at = text.indexOf(value, at + 1)
  }
  return sanitized + text.slice(kept)
}

/**
 * A root alone (`/`, `~`, `\`, `C:/`, `file:`, `file:///`, empty) is never hidden: it would match
 * separators in unrelated words. A path of two or more names, or one whose first name is a user
 * (`~bob`) or a host (`\\server`, `//server`, `file://server`), can name an account, so it is
 * hidden wherever it appears, even inside `…-old` or `-I…/include`. A one-name path such as
 * `/app` names no user, host or home, so it is hidden only where it stands whole.
 */
function pathReach(value: string): "none" | "whole" | "anywhere" {
  if (USER_OR_HOST.test(value)) return "anywhere"
  const names = value
    .replace(ROOT, "")
    .split(/[\\/]/)
    .filter((name) => name !== "").length
  return names > 1 ? "anywhere" : names === 1 ? "whole" : "none"
}

/** Hide only the local paths the host identified, preserving root-only and partial-name text. */
export function redactFields(text: string, values: readonly unknown[]): string {
  // Longest first: a working directory can also start an extra directory, and replacing the
  // shorter one first would leave the rest of the extra directory (`[local path]/private-extra`)
  // on the wire.
  const strings = values.filter((value): value is string => typeof value === "string")
  strings.sort((left, right) => right.length - left.length)
  let sanitized = text
  for (const value of strings) {
    const reach = pathReach(value)
    if (reach === "anywhere") sanitized = sanitized.replaceAll(value, "[local path]")
    else if (reach === "whole") sanitized = replaceWholePath(sanitized, value, "[local path]")
  }
  return sanitized
}

/** Strip Claude Code 2.1.311's renderer prefix, not the hook's own words. */
function stripHookPrefix(text: string, hookName: unknown): string {
  if (typeof hookName !== "string" || hookName === "") return text
  const wrapper = "<system-reminder>"
  let start = text.startsWith(wrapper) ? wrapper.length : 0
  if (start !== 0 && text[start] === "\n") start++
  const prefix = `${hookName} hook `
  return text.startsWith(prefix, start)
    ? text.slice(0, start) + text.slice(start + prefix.length)
    : text
}

/** Remove only metadata that these native renderers interpolate into their public text. */
function publicText(type: string, attachment: Record<string, unknown>, text: string): string {
  switch (type) {
    case "environment": {
      const snapshot = fields(attachment["snapshot"])
      const paths = [
        snapshot?.["workingDirectory"],
        snapshot?.["scratchpadDirectory"],
        ...items(snapshot?.["additionalWorkingDirectories"]),
      ]
      for (const value of items(attachment["changes"])) {
        const change = fields(value)
        if (change?.["field"] === "workingDirectory") paths.push(change["from"])
        if (change?.["field"] === "additionalWorkingDirectories") {
          for (const path of items(change["added"])) paths.push(path)
          for (const path of items(change["removed"])) paths.push(path)
        }
      }
      return redactFields(text, paths)
    }
    case "nested_memory":
      return redactFields(text, [fields(attachment["content"])?.["path"]])
    case "plan_mode":
      return redactFields(text, [
        attachment["planFilePath"],
        attachment["workshopActiveDocPath"],
        attachment["workshopOfferDocPath"],
      ])
    case "plan_file_reference":
    case "plan_mode_exit":
    case "plan_mode_reentry":
      return redactFields(text, [attachment["planFilePath"]])
    case "hook_blocking_error": {
      const stripped = stripHookPrefix(text, attachment["hookName"])
      const command = fields(attachment["blockingError"])?.["command"]
      // A command is not a path and can carry a token, so it is hidden wherever it appears.
      // An empty or root-only command such as "/" is kept: it would match separators in
      // unrelated words.
      return typeof command === "string" && pathReach(command) !== "none"
        ? stripped.replaceAll(command, "[hook metadata]")
        : stripped
    }
    case "hook_additional_context":
    case "hook_stopped_continuation":
    case "hook_success":
      return stripHookPrefix(text, attachment["hookName"])
    case "invoked_skills":
      return redactFields(
        text,
        items(attachment["skills"]).map((skill) => fields(skill)?.["path"]),
      )
    case "instructions":
      return redactFields(text, [
        ...items(attachment["files"]).map((file) => fields(file)?.["path"]),
        ...items(attachment["removed"]),
      ])
    case "relevant_memories":
      return redactFields(
        text,
        items(attachment["memories"]).map((memory) => fields(memory)?.["path"]),
      )
    case "memory_update":
      return redactFields(text, [
        ...items(attachment["paths"]),
        ...items(attachment["inContextPaths"]),
      ])
    case "team_context":
      return redactFields(text, [attachment["teamConfigPath"], attachment["taskListPath"]])
    case "task_status":
      return redactFields(text, [attachment["outputFilePath"]])
    case "mcp_resource": {
      const uri = attachment["uri"]
      return typeof uri === "string" && /^file:/i.test(uri) ? redactFields(text, [uri]) : text
    }
    case "at_mention_reference": {
      const paths = items(attachment["mentions"]).filter(
        (mention) => typeof mention === "string" && /^(?:file:|[~/\\]|[a-z]:[\\/])/i.test(mention),
      )
      return redactFields(text, paths)
    }
    case "selected_lines_in_diff":
      return redactFields(text, [attachment["filePath"]])
    case "compact_file_reference":
    case "edited_text_file":
    case "opened_file_in_ide":
    case "pdf_reference":
    case "selected_lines_in_ide":
      return redactFields(text, [attachment["filename"]])
    default:
      return text
  }
}

/** The tags a task notification opens and closes with, the tags its summary stands between, and
 *  the fields only Claude Code's own notification holds. */
const TASK_NOTIFICATION_OPEN = "<task-notification>"
const TASK_NOTIFICATION_CLOSE = "</task-notification>"
const SUMMARY_OPEN = "<summary>"
const SUMMARY_CLOSE = "</summary>"
const TASK_NOTIFICATION_FIELD = /<(?:task-id|tool-use-id|output-file|status)>/

/** Whether the character at `at` ends a line: `\n`, `\r`, U+2028 or U+2029, the characters a
 *  pattern's `^` and `$` take for a line's end under its `m` flag. */
function endsLine(text: string, at: number): boolean {
  const code = text.charCodeAt(at)
  return code === 0x0a || code === 0x0d || code === 0x2028 || code === 0x2029
}

/** Where the words between a task notification's open tag and the first close tag after it stand
 *  in `text`, or undefined where `text` holds no such wrapper. */
function taskNotificationWrapper(text: string): { start: number; end: number } | undefined {
  const open = text.indexOf(TASK_NOTIFICATION_OPEN)
  if (open === -1) return undefined
  const start = open + TASK_NOTIFICATION_OPEN.length
  const end = text.indexOf(TASK_NOTIFICATION_CLOSE, start)
  return end === -1 ? undefined : { end, start }
}

/** The summary a task notification's text holds, read between its open and close tags where it
 *  has both, so words after the close tag, such as a shell's output, never become it: the words
 *  after the first line that starts with `<summary>`, up to the first `</summary>` after them that
 *  a line's end or the end follows, across lines; `undefined` where no such close follows. Each
 *  search starts where the last one ended, so the time grows with the text's length. No later
 *  `<summary>` line is tried, since a close that would end its summary is after the first line
 *  too. */
function taskSummary(notification: string): string | undefined {
  const wrapper = taskNotificationWrapper(notification)
  const text = wrapper === undefined ? notification : notification.slice(wrapper.start, wrapper.end)
  let open = text.indexOf(SUMMARY_OPEN)
  while (open > 0 && !endsLine(text, open - 1)) {
    open = text.indexOf(SUMMARY_OPEN, open + SUMMARY_OPEN.length)
  }
  if (open === -1) return undefined
  const start = open + SUMMARY_OPEN.length
  let close = text.indexOf(SUMMARY_CLOSE, start)
  while (close !== -1) {
    const end = close + SUMMARY_CLOSE.length
    if (end === text.length || endsLine(text, end)) return text.slice(start, close)
    close = text.indexOf(SUMMARY_CLOSE, end)
  }
  return undefined
}

/** How `text` holds a task notification Claude Code wrote - a whole wrapper with one of the
 *  fields only Claude Code's own holds inside it - as all of its words (`"bare"`) or among others
 *  (`"wrapped"`), such as a system reminder around it or a shell's output after it; undefined
 *  where it holds none. */
export function taskNotificationIn(text: string): "bare" | "wrapped" | undefined {
  const wrapper = taskNotificationWrapper(text)
  if (wrapper === undefined) return undefined
  if (!TASK_NOTIFICATION_FIELD.test(text.slice(wrapper.start, wrapper.end))) return undefined
  const whole = text.trim()
  return whole.startsWith(TASK_NOTIFICATION_OPEN) && whole.endsWith(TASK_NOTIFICATION_CLOSE)
    ? "bare"
    : "wrapped"
}

/** The event of row `id`, a task notification Claude Code delivered with the words `text`, live
 *  and read back alike: its summary alone, since its other fields are task bookkeeping, such as
 *  its output file's local path. */
export function taskNotificationEvent(
  id: string,
  timestamp: number | undefined,
  text: string,
): AgentStreamEvent {
  const summary = taskSummary(text)
  return {
    id,
    origin: "Claude Code task notification",
    role: "event",
    timestamp,
    ...(summary !== undefined && {
      content: capAgentStreamText(summary, AGENT_STREAM_LIMITS.partChars),
    }),
  }
}

/** The words of a stored prompt: its text, or the text of each of its text blocks, a line each. */
function promptText(value: unknown): string | undefined {
  if (typeof value === "string") return value
  if (!Array.isArray(value)) return undefined
  const texts = value.flatMap((block) => {
    const part = fields(block)
    return part?.["type"] === "text" && typeof part["text"] === "string" ? [part["text"]] : []
  })
  return texts.length === 0 ? undefined : texts.join("\n")
}

/** A teammate's name as an event's source may hold it: a short name, not markup or a path. */
const TEAMMATE_NAME = /^[A-Za-z0-9][A-Za-z0-9 ._@-]{0,63}$/

/** The event of a `teammate_mailbox` row: the messages it delivers, under the teammates who sent
 *  them, each named once; undefined for a row that holds no message with words. */
function teammateEvent(
  attachment: Record<string, unknown>,
  base: Pick<AgentStreamEvent, "id" | "role" | "timestamp">,
): AgentStreamEvent | undefined {
  const messages = items(attachment["messages"]).flatMap((value) => {
    const message = fields(value)
    const text = message?.["text"]
    if (typeof text !== "string" || text === "") return []
    const from = message?.["from"]
    return [{ from: typeof from === "string" && TEAMMATE_NAME.test(from) ? from : "", text }]
  })
  if (messages.length === 0) return undefined
  const senders = [...new Set(messages.map(({ from }) => from).filter((from) => from !== ""))]
  const words = messages
    .map(({ from, text }) => (senders.length > 1 && from !== "" ? `${from}: ${text}` : text))
    .join("\n\n")
  return {
    ...base,
    content: capAgentStreamText(words, AGENT_STREAM_LIMITS.partChars),
    origin: `Claude Code teammate${senders.length === 0 ? "" : ` ${senders.join(", ")}`}`,
  }
}

/** Project only main-loop events whose conversation record is not supplied by the mod. */
export function readClaudeTranscriptEvent(
  row: Record<string, unknown>,
  id: string,
  time: number | undefined,
): AgentStreamEvent | undefined {
  const base = { role: "event", id, timestamp: time } as const

  if (row["type"] === "user") {
    // Claude persists the input to the follow-up turn here. The raw queue and SDK notice are
    // transport records of the same event. A person can type the same words, but not this source.
    const message = fields(row["message"])
    const text = message?.["role"] === "user" ? promptText(message["content"]) : undefined
    if (row["promptSource"] !== "system" || text === undefined) return undefined
    const origin = fields(row["origin"])?.["kind"]
    const recorded = row["turnOrigin"] === "task_notification" && origin === "task-notification"
    // A notice consumed between turns is stored without the task fields, under no origin.
    const unnamed = origin === undefined || origin === "engine" || origin === "unclassified"
    return recorded || (unnamed && taskNotificationIn(text) !== undefined)
      ? taskNotificationEvent(id, time, text)
      : undefined
  }

  if (row["type"] !== "attachment") return undefined
  const attachment = fields(row["attachment"])
  const type = attachment?.["type"]
  if (attachment === undefined || typeof type !== "string" || !ATTACHMENT_KIND.test(type)) {
    return undefined
  }
  if (type === "poll_events") {
    // Claude skips transport markers and saves no rendering for admitted polls. Only the journal
    // shows this fixed notice; the private attachment guard still drops the mod copies.
    if (attachment["deliveredVia"] !== undefined) return undefined
    return {
      ...base,
      origin: "Claude Code poll_events",
      content: "Claude Code saved no words for this event.",
    }
  }
  if (type === "prefix_delta") {
    return {
      ...base,
      origin: "Claude Code prefix_delta",
      content: "The request prefix or system prompt changed.",
    }
  }
  if (type === "file" || type === "directory") {
    return {
      ...base,
      origin: `Claude Code ${type} context`,
      content: nativeMentionText(type, attachment),
    }
  }
  if (type === "queued_command") {
    // Any other queued command is the admitted queue delivery, which the mod projects with the
    // person's attribution.
    if (attachment["commandMode"] !== "task-notification") return undefined
    const text = promptText(attachment["prompt"]) ?? renderedText(row["rendered"]) ?? ""
    return taskNotificationEvent(id, time, text)
  }
  if (isPrivateAttachment(type)) return undefined
  if (type === "teammate_mailbox") {
    const event = teammateEvent(attachment, base)
    if (event !== undefined) return event
  }
  if (type === "hook_success") {
    const event = attachment["hookEvent"]
    if (
      event !== "SessionStart" &&
      event !== "UserPromptSubmit" &&
      event !== "UserPromptExpansion"
    ) {
      return undefined
    }
    if (attachment["content"] === "") return undefined
  }
  if (type === "batching_reminder_sent" || type === "secondary_reminder_sent") {
    // The request builder restores these words from its fence record, not a rendered attachment.
    const text = attachment["text"]
    return attachment["clearAt"] === "next_user_message" && typeof text === "string" && text !== ""
      ? {
          ...base,
          origin: `Claude Code ${type}`,
          content: capAgentStreamText(text, AGENT_STREAM_LIMITS.partChars),
        }
      : undefined
  }
  const name = Object.hasOwn(ATTACHMENT_NAMES, type) ? ATTACHMENT_NAMES[type] : undefined
  const hookLabel = Object.hasOwn(HOOK_LABELS, type) ? HOOK_LABELS[type] : undefined
  const event = attachment["hookEvent"]
  // A hook name can contain a matcher or command. Only the checked event goes in the heading.
  const origin =
    hookLabel !== undefined && typeof event === "string" && HOOK_EVENT_NAME.test(event)
      ? `Claude Code ${event} ${hookLabel}`
      : `Claude Code ${name ?? (type === "hook_additional_context" ? "hook context" : type)}`
  const rendered = renderedText(row["rendered"])
  if (rendered !== undefined) {
    const text = publicText(type, attachment, rendered)
    return { ...base, origin, content: capAgentStreamText(text, AGENT_STREAM_LIMITS.partChars) }
  }
  if (name === undefined && type !== "hook_additional_context") return undefined
  // Older model and token records can keep the words themselves in the attachment.
  const text = type === "model" || type === "total_tokens_reminder" ? attachment["text"] : undefined
  return {
    ...base,
    origin,
    ...(typeof text === "string" && {
      content: capAgentStreamText(text, AGENT_STREAM_LIMITS.partChars),
    }),
  }
}

/** A row type Claude Code writes into a session's conversation: a turn, an attachment or a system
 *  row. */
export type ClaudeTimelineType = "assistant" | "attachment" | "system" | "user"

const TIMELINE_TYPES: Readonly<Record<ClaudeTimelineType, true>> = {
  assistant: true,
  attachment: true,
  system: true,
  user: true,
}

function isTimelineType(type: unknown): type is ClaudeTimelineType {
  return typeof type === "string" && Object.hasOwn(TIMELINE_TYPES, type)
}

/**
 * The places a millisecond holds for the rows the transcript follower reads before the mod
 * reports them (`timelineStep`). A power of two, so each is exact while a double resolves 2^-10 ms,
 * which it does below 2^43 ms, until the year 2248.
 */
export const SLOTS_PER_MS = 1_024

/** Where the transcript follower's chain stands between two rows: the last whole place it gave a
 *  row, and the last slot it gave or read back since. */
export interface TimelineChain {
  readonly placed: number | undefined
  readonly lastSlot: number | undefined
}

/** Where one row stands (`place`), whether that is a slot rather than a whole place, and the chain
 *  after it. */
export interface TimelineStep {
  readonly chain: TimelineChain
  readonly place: number
  readonly slot: boolean
}

/** A place a row's identity keeps (`ClaudeRowIdentity`'s `place`), and whether the follower gave
 *  it as a slot (`ClaudeRowIdentity`'s `slot`). */
export interface KeptPlace {
  readonly at: number
  readonly slot: boolean
}

/**
 * The one rule the transcript follower (`ClaudePlacement`) and the transcript reader
 * (`timelinePlaces` in `./claude-transcript`) place each row of the timeline by, in file order,
 * so a row stands at one place live, after a restart and in a page.
 *
 * A row that takes a place of its own (`takesPlace`), or whose identity keeps a whole place
 * (`kept`), stands at `conversationPlace` and moves the chain there. Any other row takes the next
 * slot after the last one, past the chain's last whole place - before the chain holds one, past
 * the millisecond before the row's own time too (after 0 for a row with none), so slots rise in
 * file order whatever the times - and past the last slot of that millisecond the next whole place;
 * only a report of the row after the follower read it draws the slot, and the row's identity then
 * keeps it. So such a row moves no row after it, but for one past the last slot of a millisecond,
 * which takes a whole place as a row that takes one does, so later rows rise from it. A kept slot
 * below the chain's next whole place stands where it was kept, and the chain stays. The first
 * whole place stands after the millisecond of the slots before it. So the reader, which takes the
 * same steps over the same rows, keeps the follower's chain row for row.
 */
export function timelineStep(
  chain: TimelineChain,
  kept: KeptPlace | undefined,
  takesPlace: boolean,
  time: number | undefined,
): TimelineStep {
  const { lastSlot, placed } = chain
  if (kept?.slot === true && (placed === undefined || kept.at < placed + 1)) {
    return { chain: { lastSlot: kept.at, placed }, place: kept.at, slot: true }
  }
  if (kept === undefined && !takesPlace) {
    const from =
      placed === undefined
        ? Math.max(time === undefined ? 0 : time - 1, lastSlot ?? Number.NEGATIVE_INFINITY)
        : (lastSlot ?? placed)
    const next = from + 1 / SLOTS_PER_MS
    if (next < Math.floor(from) + 1) {
      return { chain: { lastSlot: next, placed }, place: next, slot: true }
    }
  }
  const newest = placed ?? (lastSlot === undefined ? undefined : Math.floor(lastSlot))
  const place = conversationPlace(newest, kept?.at ?? time)
  return { chain: { lastSlot: undefined, placed: place }, place, slot: false }
}

/** A row of this session's main chain on the conversation's timeline. */
export interface ClaudeTimelineRow {
  readonly uuid: string
  readonly type: ClaudeTimelineType
  /** The row's own time, absent where it has no timestamp that parses. */
  readonly time: number | undefined
  /** The event only the transcript holds for the row (`readClaudeTranscriptEvent`). */
  readonly event: AgentStreamEvent | undefined
  /** The part of a compaction the row is: the boundary Claude Code writes, or the summary it
   *  writes after it. */
  readonly compaction: "boundary" | "summary" | undefined
  /**
   * Whether the row takes a place by itself, as the view draws it whoever its sender is: a user
   * row that is not meta, with words, a picture or a tool result, an assistant row a response
   * shows (`claudeResponseRow`, `responseBlockShows`), the row's `event`, or a compaction. Any
   * other row - an attachment or a meta or system row that projects no event, a row with no
   * content - takes a place only where the live view drew it (`ClaudePlacement`), and moves later
   * rows only as `timelineStep` says.
   */
  readonly takesPlace: boolean
}

/** A Claude Code assistant row as a part of the response the view draws: the response's id and
 *  model, and the row's blocks. */
export interface ClaudeResponseRow {
  readonly id: string
  readonly model: string | undefined
  readonly blocks: readonly Record<string, unknown>[]
}

/** The assistant row `row` as a part of a response the view draws, or undefined for a row no
 *  response is drawn from: a meta row, one that names no response, and Claude Code's own
 *  (`<synthetic>`) message. */
export function claudeResponseRow(row: Record<string, unknown>): ClaudeResponseRow | undefined {
  if (row["isMeta"] === true) return undefined
  const message = fields(row["message"])
  if (message === undefined || message["role"] !== "assistant") return undefined
  const { content, id, model } = message
  if (typeof id !== "string" || id === "" || model === "<synthetic>") return undefined
  return {
    blocks:
      typeof content === "string"
        ? [{ text: content, type: "text" }]
        : items(content).flatMap((value) => {
            const block = fields(value)
            return block !== undefined && typeof block["type"] === "string" ? [block] : []
          }),
    id,
    model: typeof model === "string" ? model : undefined,
  }
}

/** Whether a block of a response shows anything: words, thinking or a tool call. */
export function responseBlockShows(block: Record<string, unknown>): boolean {
  switch (block["type"]) {
    case "text":
      return typeof block["text"] === "string" && block["text"] !== ""
    case "thinking":
    case "redacted_thinking":
      return true
    case "tool_use":
      return typeof block["id"] === "string"
    default:
      return false
  }
}

/** Whether the view draws the user or assistant row `row` as a message by its content alone. */
function drawsContent(row: Record<string, unknown>, type: ClaudeTimelineType): boolean {
  if (type === "assistant") return claudeResponseRow(row)?.blocks.some(responseBlockShows) === true
  if (type !== "user" || row["isMeta"] === true) return false
  const message = fields(row["message"])
  if (message === undefined || message["role"] !== "user") return false
  const content = message["content"]
  if (typeof content === "string") return content !== ""
  return items(content).some((value) => {
    const block = fields(value)
    if (block === undefined) return false
    switch (block["type"]) {
      case "text":
        return typeof block["text"] === "string" && block["text"] !== ""
      case "image":
      case "tool_result":
        return true
      default:
        return false
    }
  })
}

/**
 * The journal row `row` as a row of the conversation's timeline, or undefined for a row that is
 * not on it: another session's, a side chain's or an agent's row, or a row of another type.
 * What a row links to (`parentUuid`) decides only whether the transcript reader
 * (`./claude-transcript`) draws it on the active chain, never its place. The transcript follower
 * and the reader both read each row through this, so both place the same rows in the same order
 * (`conversationPlace`), and a row takes one place live, in a replay, after a restart and in a page.
 */
export function claudeTimelineRow(
  row: Record<string, unknown>,
  sessionId: string,
): ClaudeTimelineRow | undefined {
  const { timestamp, type, uuid } = row
  if (
    row["sessionId"] !== sessionId ||
    row["isSidechain"] === true ||
    row["agentId"] !== undefined
  ) {
    return undefined
  }
  if (!isTimelineType(type)) return undefined
  if (typeof uuid !== "string" || uuid === "") return undefined
  const parsed = typeof timestamp === "string" ? Date.parse(timestamp) : Number.NaN
  const time = Number.isFinite(parsed) ? parsed : undefined
  const event = readClaudeTranscriptEvent(row, uuid, time)
  const compaction =
    type === "system" && row["subtype"] === "compact_boundary"
      ? "boundary"
      : type === "user" && row["isCompactSummary"] === true
        ? "summary"
        : undefined
  return {
    compaction,
    event,
    takesPlace: compaction !== undefined || event !== undefined || drawsContent(row, type),
    time,
    type,
    uuid,
  }
}

export interface ClaudeTranscriptFollower {
  /** Cancel discovery as well as an open file follower. */
  stop(): void
  /** Read through the current journal head once discovery and initial catch-up have finished. */
  flush(): Promise<void> | undefined
}

/** What `followClaudeTranscriptEvents` follows, and whom it tells. */
export interface ClaudeTranscriptFollowing {
  readonly configDir: string
  readonly sessionId: string
  /** Settles once the follower may read its first line: the identities of earlier processes'
   *  rows are read, so `place` answers for those rows as the transcript reader does. */
  readonly ready: Promise<void>
  /** Takes each row of the timeline, in file order, whether it takes a place by itself
   *  (`ClaudeTimelineRow`'s `takesPlace`) and whether the follower publishes an event of the row's
   *  own (`record` or `backfill`), and answers its place, or undefined for a row that takes none
   *  and once the follower's reader is gone. */
  readonly place: (
    uuid: string,
    time: number | undefined,
    takesPlace: boolean,
    ownEvent: boolean,
  ) => AgentStreamPosition | undefined
  readonly record: (row: PositionedAgentStreamEvent) => void
  readonly backfill: (rows: readonly PositionedAgentStreamEvent[], through: number) => void
  /** Takes the path the follower found the transcript at, before it reads the first line. */
  readonly found?: (path: string) => void
  /** Takes each row of the transcript, in file order, with where it is in the file, before the
   *  follower places it: what a row's records say is known when a row waiting for its place goes
   *  out. */
  readonly observe?: (
    row: Record<string, unknown>,
    at: { readonly start: number; readonly length: number },
  ) => void
  readonly warn: (message: string) => void
  /** Called once if the search for the transcript fails, after which the follower places no row. */
  readonly failed: () => void
  readonly discover?: typeof waitForTranscript
}

/**
 * Follows the session's transcript: hands each row of its timeline to `place`, in file order, and
 * publishes the events only the transcript holds. The rows it reads before it goes live are handed
 * over at once (`backfill`), with the byte after the last line it read then (`through`).
 */
export function followClaudeTranscriptEvents({
  backfill,
  configDir,
  discover = waitForTranscript,
  failed,
  found,
  observe,
  place,
  ready,
  record,
  sessionId,
  warn,
}: ClaudeTranscriptFollowing): ClaudeTranscriptFollower | undefined {
  if (!SESSION_UUID.test(sessionId)) return undefined
  const abort = new AbortController()
  let follower: TranscriptFollower | undefined
  let initial: Map<string, PositionedAgentStreamEvent> | undefined = new Map()
  let compaction: PositionedAgentStreamEvent | undefined
  let through = 0
  const emit = (row: PositionedAgentStreamEvent): void => {
    if (initial === undefined) {
      record(row)
      return
    }
    const { id } = row.event
    if (initial.has(id)) return
    rememberBoundedEntry(initial, id, row, AGENT_STREAM_LIMITS.historyMessages)
  }
  const finishCompaction = (text?: string): void => {
    if (compaction === undefined) return
    const { event, position } = compaction
    compaction = undefined
    emit({ event: text === undefined ? event : { ...event, content: text }, position })
  }
  const search = discover(configDir, sessionId, abort.signal).catch((error: unknown) => {
    if (!abort.signal.aborted) {
      warn(`could not find this Claude Code session's transcript: ${messageFor(error)}`)
      failed()
    }
    return undefined
  })
  void Promise.all([search, ready])
    .then(([path]) => {
      if (path === undefined || abort.signal.aborted) return
      found?.(path)
      follower = followTranscript(
        path,
        (line, at) => {
          if (abort.signal.aborted) return
          through = at.start + at.body.length + 1
          let raw: unknown
          try {
            raw = JSON.parse(line)
          } catch {
            return
          }
          const row = fields(raw)
          if (row !== undefined) observe?.(row, { length: at.body.length, start: at.start })
          const timeline = row === undefined ? undefined : claudeTimelineRow(row, sessionId)
          if (row === undefined || timeline === undefined) return
          const { event, time, uuid: id } = timeline
          // A compaction's summary row publishes no event of its own: its words finish the
          // boundary's event, which takes the boundary's id.
          const ownEvent =
            timeline.compaction === "boundary" ||
            (timeline.compaction === undefined && event !== undefined)
          const position = place(id, time, timeline.takesPlace, ownEvent)
          if (timeline.compaction === "summary") {
            if (
              position !== undefined &&
              compaction !== undefined &&
              row["parentUuid"] === compaction.event.id
            ) {
              const message = fields(row["message"])
              const text = message?.["content"]
              if (message?.["role"] === "user" && typeof text === "string") finishCompaction(text)
            }
            return
          }
          if (timeline.compaction === "boundary") {
            if (position === undefined || compaction?.event.id === id) return
            finishCompaction()
            // Claude writes the summary separately. Publish once, with the boundary's position
            // and timestamp, even when the summary is written later or stamped earlier.
            compaction = {
              event: {
                eventKind: "compaction",
                id,
                origin: "Claude Code compaction",
                role: "event",
                timestamp: time,
              },
              position,
            }
            return
          }
          if (compaction !== undefined && row["parentUuid"] === compaction.event.id) {
            finishCompaction()
          }
          if (event !== undefined && position !== undefined) emit({ event, position })
        },
        {
          name: "Claude Code",
          warn: (message) => {
            if (!abort.signal.aborted) warn(message)
          },
        },
      )
      return follower.read().then(() => {
        if (abort.signal.aborted || initial === undefined) return
        const caughtUp = [...initial.values()]
        initial = undefined
        backfill(caughtUp, through)
      })
    })
    .catch((error: unknown) => {
      if (!abort.signal.aborted) {
        warn(`could not read this Claude Code session's transcript: ${messageFor(error)}`)
      }
    })
  return {
    stop() {
      initial = undefined
      compaction = undefined
      abort.abort()
      follower?.stop()
    },
    flush: () => (initial === undefined ? follower?.read() : undefined),
  }
}
