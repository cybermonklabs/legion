import { win32 } from "node:path"
import { AGENT_STREAM_LIMITS, capAgentStreamText, PICTURE_PLACEHOLDER } from "@legion/contracts"
import { messageFor } from "@legion/envoy-client/errors"
import type {
  AgentStreamEvent,
  AgentStreamPosition,
  PositionedAgentStreamEvent,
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

/** The tags a task notification's summary stands between (`taskSummary`). */
const SUMMARY_OPEN = "<summary>"
const SUMMARY_CLOSE = "</summary>"

/** Whether the character at `at` ends a line: `\n`, `\r`, U+2028 or U+2029, the characters a
 *  pattern's `^` and `$` take for a line's end under its `m` flag. */
function endsLine(text: string, at: number): boolean {
  const code = text.charCodeAt(at)
  return code === 0x0a || code === 0x0d || code === 0x2028 || code === 0x2029
}

/** The summary a task notification's text holds: the words after the first line that starts with
 *  `<summary>`, up to the first `</summary>` after them that a line's end or the text's end
 *  follows, across lines; `undefined` where no such close follows. Each search starts where the
 *  last one ended, so the time grows with the text's length. No later `<summary>` line is tried,
 *  since a close that would end its summary is after the first line too. */
function taskSummary(text: string): string | undefined {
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

/** Project only main-loop events whose conversation record is not supplied by the mod. */
export function readClaudeTranscriptEvent(
  row: Record<string, unknown>,
  id: string,
  timestamp: number,
): AgentStreamEvent | undefined {
  const base = { role: "event", id, timestamp } as const

  if (row["type"] === "user") {
    // Claude persists the input to the follow-up turn here. The raw queue and SDK notice are
    // transport records of the same event. A person can type the same words, but not this origin.
    const message = fields(row["message"])
    if (
      row["promptSource"] === "system" &&
      row["turnOrigin"] === "task_notification" &&
      fields(row["origin"])?.["kind"] === "task-notification" &&
      message?.["role"] === "user" &&
      typeof message["content"] === "string"
    ) {
      // The other fields in this wrapper are task bookkeeping, including a local output path.
      const summary = taskSummary(message["content"])
      return {
        ...base,
        origin: "Claude Code task notification",
        ...(summary !== undefined && { content: summary }),
      }
    }
    return undefined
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
  // The admitted queue delivery is already projected by the mod, with the person's attribution.
  if (isPrivateAttachment(type) || type === "queued_command") return undefined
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

/**
 * Whether a journal row of this session's main chain with this `type` takes a place on the
 * conversation's timeline (`claudeTimelineAt`). Claude Code links each such row to the row before
 * it, which the transcript reader (`./claude-transcript`) requires as well. The transcript follower
 * places each such row as it reads it, and the reader places the same rows again from the file, so
 * a row takes one place live, in a replay, after a restart and in a history page.
 */
export function isClaudeTimelineType(type: unknown): type is ClaudeTimelineType {
  return typeof type === "string" && Object.hasOwn(TIMELINE_TYPES, type)
}

/**
 * The place on the conversation's timeline of a row stamped `timestamp`, read after the row placed
 * at `previous`: its own time, or a millisecond after the row before it, whichever is later. A row
 * Claude Code wrote in the same millisecond as the row before it, or stamped before it, still
 * stands after it, so a viewer that orders rows by `at` alone draws them in the order the file
 * holds them.
 */
export function claudeTimelineAt(previous: number, timestamp: number): number {
  return Math.max(timestamp, previous + 1)
}

export interface ClaudeTranscriptFollower {
  /** Cancel discovery as well as an open file follower. */
  stop(): void
  /** Read through the current journal head once discovery and initial catch-up have finished. */
  flush(): Promise<void> | undefined
}

export function followClaudeTranscriptEvents(
  configDir: string,
  sessionId: string,
  place: (uuid: string, sortAt: number, timestamp: number) => AgentStreamPosition | undefined,
  record: (row: PositionedAgentStreamEvent) => void,
  backfill: (rows: readonly PositionedAgentStreamEvent[]) => void,
  warn: (message: string) => void,
  discover: typeof waitForTranscript = waitForTranscript,
): ClaudeTranscriptFollower | undefined {
  if (!SESSION_UUID.test(sessionId)) return undefined
  const abort = new AbortController()
  let follower: TranscriptFollower | undefined
  let sortAt = Number.NEGATIVE_INFINITY
  let initial: Map<string, PositionedAgentStreamEvent> | undefined = new Map()
  let compaction: PositionedAgentStreamEvent | undefined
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
  void discover(configDir, sessionId, abort.signal)
    .then((path) => {
      if (abort.signal.aborted) return
      follower = followTranscript(
        path,
        (line) => {
          if (abort.signal.aborted) return
          let raw: unknown
          try {
            raw = JSON.parse(line)
          } catch {
            return
          }
          const row = fields(raw)
          if (
            row === undefined ||
            row["sessionId"] !== sessionId ||
            row["isSidechain"] === true ||
            row["agentId"] !== undefined ||
            typeof row["timestamp"] !== "string"
          ) {
            return
          }
          const timestamp = Date.parse(row["timestamp"])
          if (!Number.isFinite(timestamp)) return
          sortAt = Math.max(sortAt, timestamp)
          const id = row["uuid"]
          if (typeof id !== "string" || id === "" || !isClaudeTimelineType(row["type"])) return
          // `place` is called in file order for every row on the conversation's timeline, even
          // when no event is exposed: each takes its place after the row before it.
          const position = place(id, sortAt, timestamp)
          if (position === undefined) return
          if (row["type"] === "user" && row["isCompactSummary"] === true) {
            if (compaction !== undefined && row["parentUuid"] === compaction.event.id) {
              const message = fields(row["message"])
              const text = message?.["content"]
              if (message?.["role"] === "user" && typeof text === "string") finishCompaction(text)
            }
            return
          }
          if (row["type"] === "system" && row["subtype"] === "compact_boundary") {
            if (compaction?.event.id === id) return
            finishCompaction()
            // Claude writes the summary separately. Publish once, with the boundary's position
            // and timestamp, even when the summary is written later or stamped earlier.
            compaction = {
              event: { id, origin: "Claude Code compaction", role: "event", timestamp },
              position,
            }
            return
          }
          if (compaction !== undefined && row["parentUuid"] === compaction.event.id) {
            finishCompaction()
          }
          const event = readClaudeTranscriptEvent(row, id, timestamp)
          if (event !== undefined) emit({ event, position })
        },
        {
          name: "Claude Code",
          warn: (message) => {
            if (!abort.signal.aborted) warn(message)
          },
        },
      )
      const caughtUp = Promise.withResolvers<void>()
      follower.onCaughtUp(caughtUp.resolve)
      return caughtUp.promise.then(() => {
        if (abort.signal.aborted || initial === undefined) return
        const caughtUp = [...initial.values()]
        initial = undefined
        backfill(caughtUp)
      })
    })
    .catch((error: unknown) => {
      if (!abort.signal.aborted) {
        warn(`could not find this Claude Code session's transcript: ${messageFor(error)}`)
      }
    })
  return {
    stop() {
      initial = undefined
      compaction = undefined
      abort.abort()
      follower?.stop()
    },
    flush: () => (initial === undefined ? follower?.flush() : undefined),
  }
}
