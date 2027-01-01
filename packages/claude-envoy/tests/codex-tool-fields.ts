import type { AgentStreamFrame, AgentStreamMessage, AgentStreamToolResult } from "@legion/contracts"

const CALL_FIELDS: ReadonlySet<string> = new Set(["kind", "startedAt", "status", "view"])
const RESULT_FIELDS: ReadonlySet<string> = new Set(["endedAt", "status", "view"])

function without<T extends object>(value: T, fields: ReadonlySet<string>): T {
  return Object.fromEntries(Object.entries(value).filter(([key]) => !fields.has(key))) as T
}

function bareMessage(message: AgentStreamMessage): AgentStreamMessage {
  const parts = message.parts.map((part) =>
    part.type === "tool-call" ? without(part, CALL_FIELDS) : part,
  )
  return { ...message, parts }
}

function bareResult(result: AgentStreamToolResult): AgentStreamToolResult {
  return without(result, RESULT_FIELDS)
}

export function rowWithoutToolFields(row: unknown): unknown {
  if (typeof row !== "object" || row === null) return row
  if ("parts" in row) return bareMessage(row as AgentStreamMessage)
  return "toolCallId" in row ? bareResult(row as AgentStreamToolResult) : row
}

export function withoutToolFields<T extends AgentStreamFrame>(frame: T): T {
  if (frame.kind === "tool-result") return { ...frame, result: bareResult(frame.result) }
  return frame.kind === "message" ? { ...frame, message: bareMessage(frame.message) } : frame
}
