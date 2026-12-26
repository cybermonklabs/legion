import { AGENT_STREAM_LIMITS, capAgentStreamText } from "@legion/contracts"
import type { AgentStreamEvent } from "@legion/pi-shared/agent-stream"
import type { ModAppendDoor, ModContentBlock } from "../hooks/mod-protocol"
import { claudeRenderedText, claudeRowText } from "./claude-rows"
import { fieldsOf } from "./claude-tool-kinds"

export const TASK_NOTIFICATION_ORIGIN = "task-notification"

const TASK_NOTIFICATION_OPEN = "<task-notification>"
const TASK_NOTIFICATION_CLOSE = "</task-notification>"
const SUMMARY_OPEN = "<summary>"
const SUMMARY_CLOSE = "</summary>"
const TASK_NOTIFICATION_FIELD = /<(?:task-id|tool-use-id|output-file|status)>/

const WAITING_SUMMARY_END = " is waiting on its own background work"

const WATCH_DEADLINE = /^\[Monitor (?:expired|timed out)\b/
const WATCH_STOPPED = "[Monitor stopped"

function endsLine(text: string, at: number): boolean {
  const code = text.charCodeAt(at)
  return code === 0x0a || code === 0x0d || code === 0x2028 || code === 0x2029
}

function taskNotificationWrapper(text: string): { start: number; end: number } | undefined {
  const open = text.indexOf(TASK_NOTIFICATION_OPEN)
  if (open === -1) return undefined
  const start = open + TASK_NOTIFICATION_OPEN.length
  const end = text.indexOf(TASK_NOTIFICATION_CLOSE, start)
  return end === -1 ? undefined : { end, start }
}

function insideWrapper(notification: string): string {
  const wrapper = taskNotificationWrapper(notification)
  return wrapper === undefined ? notification : notification.slice(wrapper.start, wrapper.end)
}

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

export function taskNotificationIn(text: string): "bare" | "wrapped" | undefined {
  const wrapper = taskNotificationWrapper(text)
  if (wrapper === undefined) return undefined
  if (!TASK_NOTIFICATION_FIELD.test(text.slice(wrapper.start, wrapper.end))) return undefined
  const whole = text.trim()
  return whole.startsWith(TASK_NOTIFICATION_OPEN) && whole.endsWith(TASK_NOTIFICATION_CLOSE)
    ? "bare"
    : "wrapped"
}

export function taskNotificationField(text: string, tag: string): string | undefined {
  const inside = insideWrapper(text)
  const open = `<${tag}>`
  const from = inside.indexOf(open)
  const to = from === -1 ? -1 : inside.indexOf(`</${tag}>`, from + open.length)
  return to === -1 ? undefined : inside.slice(from + open.length, to).trim()
}

export function taskNotificationWaits(text: string): boolean {
  return taskSummary(text)?.endsWith(WAITING_SUMMARY_END) === true
}

export function taskNotificationWatchEnd(text: string): "completed" | "failed" | undefined {
  const event = taskNotificationField(text, "event")
  if (event === undefined) return undefined
  if (WATCH_DEADLINE.test(event)) return "completed"
  return event.startsWith(WATCH_STOPPED) ? "failed" : undefined
}

export type ClaudeNoticeChildren = (notification: string) => readonly string[] | undefined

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

function promptText(value: unknown): string | undefined {
  if (typeof value === "string") return value
  if (!Array.isArray(value)) return undefined
  const texts = value.flatMap((block) => {
    const part = fieldsOf(block)
    return part?.["type"] === "text" && typeof part["text"] === "string" ? [part["text"]] : []
  })
  return texts.length === 0 ? undefined : texts.join("\n")
}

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

export function subagentTaskNotification(row: Record<string, unknown>): string | undefined {
  if (row["type"] !== "user") return queuedTaskNotification(row)
  if (fieldsOf(row["origin"])?.["kind"] !== TASK_NOTIFICATION_ORIGIN) return undefined
  const text = promptText(fieldsOf(row["message"])?.["content"])
  return text === undefined || taskNotificationIn(text) === undefined ? undefined : text
}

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
