import { INBOX_CONTEXT_HEADER } from "../src/codex/codex-inbox"

export interface TurnMatch {
  readonly tid: string
  readonly si: number
  readonly pi: number
  readonly ri: number
  readonly ci: number
}

export function itemText(
  ev: Record<string, unknown>,
  role: string,
  ct: string,
): string | undefined {
  if (ev["type"] !== "response_item") return undefined
  const pl = ev["payload"] as Record<string, unknown> | undefined
  if (pl?.["type"] !== "message" || pl["role"] !== role) return undefined
  const c = Array.isArray(pl["content"]) ? (pl["content"] as Record<string, unknown>[]) : []
  for (const part of c)
    if (part["type"] === ct && typeof part["text"] === "string") return part["text"] as string
  return undefined
}

export function parseTurnCompletion(
  buf: Buffer,
  offset: number,
  prompt: string,
  reply: string,
): TurnMatch | undefined {
  if (reply === "") return undefined
  const lines = buf.subarray(offset).toString("utf8").split("\n").filter(Boolean)
  let tid = "",
    si = -1,
    pi = -1,
    ri = -1
  for (let i = 0; i < lines.length; i++) {
    let ev: Record<string, unknown>
    const raw = lines[i]
    if (raw === undefined) continue
    try {
      ev = JSON.parse(raw)
    } catch {
      continue
    }
    const p =
      typeof ev["payload"] === "object" && ev["payload"] !== null
        ? (ev["payload"] as Record<string, unknown>)
        : undefined
    if (ev["type"] === "event_msg" && p?.["type"] === "task_started") {
      const id = p["turn_id"]
      if (typeof id !== "string" || id === "") {
        si = -1
        continue
      }
      tid = id
      si = i
      pi = -1
      ri = -1
      continue
    }
    if (si < 0) continue
    if (ev["type"] === "event_msg" && p?.["type"] === "task_complete" && p["turn_id"] === tid) {
      if (p["error"] !== undefined && p["error"] !== null) {
        si = -1
        continue
      }
      if (p["cancelled"] === true) {
        si = -1
        continue
      }
      if (pi < 0 || ri < 0) {
        si = -1
        continue
      }
      const lm =
        typeof p["last_agent_message"] === "string"
          ? (p["last_agent_message"] as string)
          : undefined
      if (lm !== undefined && lm !== reply) {
        si = -1
        continue
      }
      return { tid, si, pi, ri, ci: i }
    }
    if (pi < 0) {
      const t = itemText(ev, "user", "input_text")
      if (t === prompt) {
        pi = i
        continue
      }
    }
    if (pi >= 0 && ri < 0) {
      const t = itemText(ev, "assistant", "output_text")
      if (t === reply) ri = i
    }
  }
  return undefined
}

export function codexDisplayedCardTexts(row: Record<string, unknown>): string[] {
  if (row["type"] !== "response_item") return []
  const message = row["payload"] as Record<string, unknown> | undefined
  if (message?.["type"] !== "message" || message["role"] !== "developer") return []
  const meta = message["internal_chat_message_metadata_passthrough"] as
    | Record<string, unknown>
    | undefined
  const kinds = meta?.["content_item_kinds"]
  const content = message["content"]
  if (!Array.isArray(content)) return []
  return content.flatMap((part, index) => {
    const text = part?.text
    if (part?.type !== "input_text" || typeof text !== "string") return []
    if (kinds === undefined && text.startsWith("envoy:"))
      return text.includes("messages may be missing") ? [text] : []
    if (!Array.isArray(kinds) || kinds[index] !== "hooks.additional_context") return []
    const [heading, ...items] = text.split(/\n\n(?=envoy:\n|A person wrote to you from Dispatch)/)
    if (heading !== INBOX_CONTEXT_HEADER) return []
    return items.filter(
      (item) => item.startsWith("envoy:\n") && item.includes("messages may be missing"),
    )
  })
}
