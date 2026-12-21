// Claude Code's task notifications: the words it hands a session, or a subagent, when a task it
// ran in the background ends or reports - a command run with `run_in_background`, a `Monitor`'s
// watch, or a subagent it runs on - in each shape they reach the session's transcript, a
// subagent's own rows and the mod. One rule reads them for the row the live view draws of one
// (`taskNotificationEvent`), for the end of the task one names (`taskNotificationField`,
// `taskNotificationWatchEnd`, `taskNotificationWaits`, `./claude-session-records`) and for one the
// mod delivers (`deliveredTaskNotification`, `./agent-stream-claude`).
import { AGENT_STREAM_LIMITS, capAgentStreamText } from "@legion/contracts"
import type { AgentStreamEvent } from "@legion/pi-shared/agent-stream"
import type { ModAppendDoor, ModContentBlock } from "../hooks/mod-protocol"
import { claudeRenderedText, claudeRowText } from "./claude-rows"
import { fieldsOf } from "./claude-tool-kinds"

/** The origin Claude Code writes the row of a task notification under when it hands the
 *  notification to the model as a turn's input: the follower draws that row from the transcript
 *  (`transcriptTaskNotification`), so the mod's copy of it draws nothing. */
export const TASK_NOTIFICATION_ORIGIN = "task-notification"

/** The tags a task notification opens and closes with, the tags its summary stands between, and
 *  the fields only Claude Code's own notification holds. */
const TASK_NOTIFICATION_OPEN = "<task-notification>"
const TASK_NOTIFICATION_CLOSE = "</task-notification>"
const SUMMARY_OPEN = "<summary>"
const SUMMARY_CLOSE = "</summary>"
const TASK_NOTIFICATION_FIELD = /<(?:task-id|tool-use-id|output-file|status)>/

/** The words a subagent's notification's summary ends with where the subagent stopped with
 *  background work of its own still running, where it reads `Agent "<description>" finished` once
 *  the subagent stopped with none; its `<status>` reads `completed` either way (2.1.310). */
const WAITING_SUMMARY_END = " is waiting on its own background work"

/** The start of the `<event>` words of the notice Claude Code writes where it ends a `Monitor`'s
 *  watch itself, at the watch's deadline or where it kills the watch, with no `<status>`
 *  (2.1.310). */
const WATCH_DEADLINE = /^\[Monitor (?:expired|timed out)\b/
const WATCH_STOPPED = "[Monitor stopped"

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

/** The words of `notification` its wrapper holds, or all of them where it has none: words after
 *  the close tag, such as a shell's output, are never a field of the notification. */
function insideWrapper(notification: string): string {
  const wrapper = taskNotificationWrapper(notification)
  return wrapper === undefined ? notification : notification.slice(wrapper.start, wrapper.end)
}

/** The summary a task notification's text holds, read between its open and close tags where it
 *  has both, so words after the close tag, such as a shell's output, never become it: the words
 *  after the first line that starts with `<summary>`, up to the first `</summary>` after them that
 *  a line's end or the end follows, across lines; `undefined` where no such close follows. Each
 *  search starts where the last one ended, so the time grows with the text's length. No later
 *  `<summary>` line is tried, since a close that would end its summary is after the first line
 *  too. */
function taskSummary(notification: string): string | undefined {
  const text = insideWrapper(notification)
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

/** The value the task notification `text` holds between `<tag>` and `</tag>` inside its wrapper,
 *  trimmed: `task-id`, `tool-use-id`, `status` or `event`. */
export function taskNotificationField(text: string, tag: string): string | undefined {
  const inside = insideWrapper(text)
  const open = `<${tag}>`
  const from = inside.indexOf(open)
  const to = from === -1 ? -1 : inside.indexOf(`</${tag}>`, from + open.length)
  return to === -1 ? undefined : inside.slice(from + open.length, to).trim()
}

/** Whether the subagent's notification `text` says it stopped with background work of its own
 *  still running, and runs again once that work ends: no field of the notification says so, only
 *  its summary's words (`WAITING_SUMMARY_END`). */
export function taskNotificationWaits(text: string): boolean {
  return taskSummary(text)?.endsWith(WAITING_SUMMARY_END) === true
}

/** How the notice `text`, which holds no `<status>`, says Claude Code ended a `Monitor`'s watch
 *  itself: `completed` at the watch's deadline, `failed` where it killed the watch. Undefined for
 *  any other such notice, an event of a watch that runs on: only the notice's words tell the two
 *  apart (`WATCH_DEADLINE`, `WATCH_STOPPED`). */
export function taskNotificationWatchEnd(text: string): "completed" | "failed" | undefined {
  const event = taskNotificationField(text, "event")
  if (event === undefined) return undefined
  if (WATCH_DEADLINE.test(event)) return "completed"
  return event.startsWith(WATCH_STOPPED) ? "failed" : undefined
}

/** The ids of the session's children a task notification's words name, as the session's records
 *  read its `<task-id>` and `<tool-use-id>` (`ClaudeSessionRecords.noticeChildren`); undefined
 *  for a notice of work that is no child, such as a background command. */
export type ClaudeNoticeChildren = (notification: string) => readonly string[] | undefined

/** The event of row `id`, a task notification Claude Code delivered with the words `text`, live
 *  and read back alike: its summary alone, since its other fields are task bookkeeping, such as
 *  its output file's local path, and the children it is about where it names any (`children`). */
export function taskNotificationEvent(
  id: string,
  timestamp: number | undefined,
  text: string,
  children?: ClaudeNoticeChildren,
): AgentStreamEvent {
  const summary = taskSummary(text)
  const subagentIds = children?.(text)
  return {
    id,
    origin: "Claude Code task notification",
    role: "event",
    timestamp,
    ...(summary !== undefined && {
      content: capAgentStreamText(summary, AGENT_STREAM_LIMITS.partChars),
    }),
    ...(subagentIds !== undefined && { subagentIds }),
  }
}

/** The words of a stored prompt: its text, or the text of each of its text blocks, a line each. */
function promptText(value: unknown): string | undefined {
  if (typeof value === "string") return value
  if (!Array.isArray(value)) return undefined
  const texts = value.flatMap((block) => {
    const part = fieldsOf(block)
    return part?.["type"] === "text" && typeof part["text"] === "string" ? [part["text"]] : []
  })
  return texts.length === 0 ? undefined : texts.join("\n")
}

/**
 * The words of the task notification the transcript row `row` holds, in each shape Claude Code
 * writes one: the row of a turn's input it hands the model under the task-notification origin,
 * which is its own record that it wrote the row, whatever its `turnOrigin` (2.1.311 writes none on
 * its notice at a resume that a background agent didn't finish); that row with no origin, or the
 * engine's or an unclassified one, where a notice was consumed between turns and stored without
 * the task fields; and a `queued_command` attachment of the task-notification mode, as a
 * notification delivered mid-turn is. A row's content is its text or its text blocks. Undefined
 * for any other row: a person can type the same words, but not under the system's prompt source,
 * and a person's prompt carries no origin of its own.
 */
export function transcriptTaskNotification(row: Record<string, unknown>): string | undefined {
  if (row["type"] === "user") {
    const message = fieldsOf(row["message"])
    const text = message?.["role"] === "user" ? promptText(message["content"]) : undefined
    if (row["promptSource"] !== "system" || text === undefined) return undefined
    const origin = fieldsOf(row["origin"])?.["kind"]
    const unnamed = origin === undefined || origin === "engine" || origin === "unclassified"
    return origin === TASK_NOTIFICATION_ORIGIN ||
      (unnamed && taskNotificationIn(text) !== undefined)
      ? text
      : undefined
  }
  return queuedTaskNotification(row)
}

/** The words of the task notification a `queued_command` attachment of the task-notification mode
 *  holds, the row Claude Code writes where the session or a subagent takes a notification
 *  mid-turn; undefined for any other row. */
function queuedTaskNotification(row: Record<string, unknown>): string | undefined {
  const attachment = row["type"] === "attachment" ? fieldsOf(row["attachment"]) : undefined
  if (
    attachment?.["type"] !== "queued_command" ||
    attachment["commandMode"] !== "task-notification"
  ) {
    return undefined
  }
  return promptText(attachment["prompt"]) ?? claudeRenderedText(row["rendered"]) ?? ""
}

/**
 * The words of the task notification a row of a subagent's own file holds, in each shape Claude
 * Code 2.1.310 writes one there: a notice it hands the subagent as the input of its next run, a
 * user row under the task-notification origin with none of the prompt-source fields a session's
 * row of one carries; and a notice the subagent takes mid-turn (`queuedTaskNotification`). That
 * attachment is the only record of its notice: Claude Code hands the notice of a task a subagent
 * started to that subagent while it runs (binary byte 251577280), which takes it mid-turn and
 * removes it from the queue (byte 256118712), so the session's rows hold only the queue's
 * `enqueue` and `remove` of it. Undefined for any other row.
 */
export function subagentTaskNotification(row: Record<string, unknown>): string | undefined {
  if (row["type"] !== "user") return queuedTaskNotification(row)
  if (fieldsOf(row["origin"])?.["kind"] !== TASK_NOTIFICATION_ORIGIN) return undefined
  const text = promptText(fieldsOf(row["message"])?.["content"])
  return text === undefined || taskNotificationIn(text) === undefined ? undefined : text
}

/**
 * The task notification Claude Code wrote (`taskNotificationIn`) that a row the mod reports
 * delivers, with the row's words and whether the notification is all of them, or undefined where
 * it delivers none: only a row by the delivery or notice door whose origin names no sender
 * (`namesSender` false), such as the engine's or a queued command's unclassified one, delivers
 * one. A person's words stay theirs, and a named sender, such as a peer session or a channel,
 * keeps its row and its words: a source is never inferred from the words in a message.
 */
export function deliveredTaskNotification(
  door: ModAppendDoor,
  namesSender: boolean,
  content: readonly ModContentBlock[],
): { readonly text: string; readonly bare: boolean } | undefined {
  if ((door !== "delivery" && door !== "notice") || namesSender) return undefined
  const text = claudeRowText(content)
  const shape = taskNotificationIn(text)
  return shape === undefined ? undefined : { bare: shape === "bare", text }
}
