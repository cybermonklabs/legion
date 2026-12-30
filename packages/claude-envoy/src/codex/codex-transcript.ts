import { createHash } from "node:crypto"
import { type FSWatcher, type Stats, watch } from "node:fs"
import { type FileHandle, open } from "node:fs/promises"
import { join } from "node:path"
import { fileURLToPath } from "node:url"
import {
  type AgentStreamDeliveredMessage,
  type AgentStreamEventKind,
  type AgentStreamSubagentState,
  agentStreamCardOrigin,
  PICTURE_PLACEHOLDER,
} from "@legion/contracts"
import { hasErrnoCode, messageFor } from "@legion/envoy-client/errors"
import { shellQuote } from "@legion/envoy-client/shell-quote"
import { agentStreamCard } from "@legion/pi-shared/agent-stream"
import { rememberBounded } from "../bounded-set"
import type { TakenMessage } from "../taken-messages"
import { readSpilledEnding, readSpilledText, spilledEnding } from "./codex-cli"
import {
  type CodexDeliveries,
  type CodexInboxItem,
  type CodexQueuedDelivery,
  NO_DELIVERIES,
  uuidV7Time,
} from "./codex-inbox"
import { threadIdShape } from "./codex-thread-id"

export type CodexTranscriptEvent =
  | { readonly kind: "turn-started"; readonly turnId: string; readonly at: number }
  | {
      readonly kind: "turn-ended"
      readonly turnId: string | undefined
      readonly outcome: Exclude<AgentStreamSubagentState, "running">
      readonly at: number
    }
  | { readonly kind: "paths"; readonly values: readonly unknown[] }
  | {
      readonly kind: "settings"
      readonly model: string
      readonly effort: string | null
      readonly at: number
    }
  | {
      readonly kind: "user"
      readonly id: string
      readonly text: string
      readonly at: number
      readonly dispatchMessageId?: string
      readonly card?: Pick<AgentStreamDeliveredMessage, "notes" | "sender">
      readonly take?: TakenMessage
      readonly texts?: readonly string[]
      readonly attachments?: readonly CodexLocalAttachment[]
    }
  | {
      readonly kind: "attachment-notes"
      readonly items: readonly (CodexTranscriptEvent | CodexNoteCandidate)[]
      readonly at: number
    }
  | {
      readonly kind: "event"
      readonly id: string
      readonly origin: string
      readonly content?: string
      readonly eventKind?: AgentStreamEventKind
      readonly notice?: string
      readonly card?: true
      readonly paths?: readonly string[]
      readonly take?: TakenMessage
      readonly at: number
    }
  | { readonly kind: "assistant"; readonly id: string; readonly text: string; readonly at: number }
  | { readonly kind: "reasoning"; readonly id: string; readonly text: string; readonly at: number }
  | {
      readonly kind: "tool-call"
      readonly id: string
      readonly callId: string
      readonly name: string
      readonly namespace?: string
      readonly arguments: string
      readonly at: number
    }
  | {
      readonly kind: "tool-result"
      readonly callId: string
      readonly output: string
      readonly at: number
    }
  | {
      readonly kind: "subagent"
      readonly item: CodexSubagentItem
      readonly startedAt: number | undefined
      readonly endedAt: number | undefined
      readonly at: number
    }
  | { readonly kind: "tool-failed"; readonly callId: string; readonly at: number }
  | {
      readonly kind: "tool-item"
      readonly callId: string
      readonly startedAt: number | undefined
      readonly endedAt: number | undefined
      readonly exitCode?: number
      readonly changes?: readonly CodexFileChange[]
      readonly call?: CodexItemCall
      readonly at: number
    }

export interface CodexFileChange {
  readonly path: string
  readonly change: "add" | "delete" | "update"
  readonly text: string
}

export interface CodexItemCall {
  readonly name: string
  readonly namespace?: string
  readonly arguments: string
  readonly output: string
  readonly failed: boolean
}

export type CodexAgentStatus =
  | "pending_init"
  | "running"
  | "interrupted"
  | "shutdown"
  | "not_found"
  | "completed"
  | "errored"

export interface CodexSpawnedAgent {
  readonly id: string
  readonly nickname: string | undefined
  readonly role: string | undefined
}

export type CodexSubagentItem =
  | {
      readonly type: "tool-call"
      readonly call: string | undefined
      readonly tool: string | undefined
      readonly failed: boolean
      readonly prompt: string | undefined
      readonly receivers: readonly CodexSpawnedAgent[]
      readonly states: readonly { readonly id: string; readonly status: CodexAgentStatus }[]
    }
  | {
      readonly type: "activity"
      readonly id: string
      readonly call: string | undefined
      readonly path: string | undefined
      readonly activity: string | undefined
    }
  | {
      readonly type: "result"
      readonly path: string
      readonly status: CodexAgentStatus
    }

export interface CodexLocalAttachment {
  readonly media: "image" | "audio"
  readonly path: string
}

export interface CodexNoteCandidate {
  readonly kind: "note"
  readonly id: string
  readonly text: string
}

export interface CodexAttachmentNote {
  readonly id: string
  readonly path: string
  readonly opening: string
  readonly filled: string
  readonly closing: string
}

type Json = Record<string, unknown>

function record(value: unknown): Json | undefined {
  return typeof value === "object" && value !== null && !Array.isArray(value)
    ? (value as Json)
    : undefined
}

function text(value: unknown): string | undefined {
  return typeof value === "string" ? value : undefined
}

function contentText(content: unknown): string {
  if (typeof content === "string") return content
  if (!Array.isArray(content)) return ""
  const pieces: string[] = []
  for (const part of content) {
    const piece = text(record(part)?.["text"])
    if (piece !== undefined) pieces.push(piece)
  }
  return pieces.join("\n")
}

function outputText(output: unknown): string {
  if (typeof output === "string") return output
  const asRecord = record(output)
  if (asRecord !== undefined) return contentText(asRecord["content"] ?? asRecord["body"])
  return contentText(output)
}

const SCRIPT_FAILED = /^Script failed\nWall time [^\n]+\nOutput:\n$/

const FAILED_ITEM_STATUSES: ReadonlyMap<string, readonly string[]> = new Map([
  ["CommandExecution", ["failed", "declined"]],
  ["McpToolCall", ["failed"]],
])

const CODE_MODE_CALLS_MAX = 512

const DEFAULT_NAMESPACES: readonly unknown[] = [undefined, "", "functions"]

function codeModeCall(kind: string, payload: Json): boolean {
  const name = kind === "custom_tool_call" ? "exec" : "wait"
  return payload["name"] === name && DEFAULT_NAMESPACES.includes(payload["namespace"])
}

function scriptFailed(output: unknown): boolean {
  return Array.isArray(output) && SCRIPT_FAILED.test(text(record(output[0])?.["text"]) ?? "")
}

export const UNDATED_LINE_AT = 0

function lineTime(line: Json): number {
  const stamp = text(line["timestamp"])
  const parsed = stamp === undefined ? Number.NaN : Date.parse(stamp)
  return Number.isFinite(parsed) ? parsed : UNDATED_LINE_AT
}

function contentKinds(payload: Json): string[] | undefined {
  const kinds = record(payload["internal_chat_message_metadata_passthrough"])?.[
    "content_item_kinds"
  ]
  return Array.isArray(kinds)
    ? kinds.filter((kind): kind is string => typeof kind === "string")
    : undefined
}

function contextOrigin(kind: string): string {
  switch (kind) {
    case "environments.environment_context":
      return "Codex environment"
    case "agents_md.instructions":
      return "Codex AGENTS.md instructions"
    case "shell.user_command":
      return "Codex shell command"
    case "generic.turn_aborted":
      return "Codex turn interrupted"
    case "multi_agent.subagent_notification":
    case "multi_agent.inter_agent_message":
    case "multi_agent.inter_agent_completion_message":
      return "Codex agent message"
    case "compaction.summary":
      return "Codex compaction"
    default:
      return "Codex context"
  }
}

function contextKind(origin: string): AgentStreamEventKind | undefined {
  switch (origin) {
    case "Codex compaction":
      return "compaction"
    case "Codex shell command":
    case "Codex agent message":
      return undefined
    default:
      return "notice"
  }
}

const HOOK_PROMPT_OPEN = "<hook_prompt"
const HOOK_PROMPT_RUN_ID = 'hook_run_id="'
const HOOK_PROMPT_CLOSE = "</hook_prompt>"

const INTERNAL_CONTEXT_OPEN = '<codex_internal_context source="'
const INTERNAL_CONTEXT_CLOSE = "</codex_internal_context>"

const EXTERNAL_CONTEXT_OPEN = "<external_"

function isWhitespace(text: string, at: number): boolean {
  return text[at]?.trim() === ""
}

function isSourceCharacter(code: number, rest: boolean): boolean {
  return (
    (code >= 0x61 && code <= 0x7a) || (rest && ((code >= 0x30 && code <= 0x39) || code === 0x5f))
  )
}

function isHookPrompt(trimmed: string): boolean {
  if (!trimmed.startsWith(HOOK_PROMPT_OPEN) || !trimmed.endsWith(HOOK_PROMPT_CLOSE)) return false
  let at = HOOK_PROMPT_OPEN.length
  while (isWhitespace(trimmed, at)) at += 1
  if (at === HOOK_PROMPT_OPEN.length || !trimmed.startsWith(HOOK_PROMPT_RUN_ID, at)) return false
  at += HOOK_PROMPT_RUN_ID.length
  const idEnd = trimmed.indexOf('"', at)
  if (idEnd === -1 || trimmed[idEnd + 1] !== ">") return false
  while (at < idEnd && isWhitespace(trimmed, at)) at += 1
  return at < idEnd
}

function isInternalContext(trimmed: string): boolean {
  if (!trimmed.startsWith(INTERNAL_CONTEXT_OPEN) || !trimmed.endsWith(INTERNAL_CONTEXT_CLOSE)) {
    return false
  }
  let at = INTERNAL_CONTEXT_OPEN.length
  if (!isSourceCharacter(trimmed.charCodeAt(at), false)) return false
  at += 1
  while (isSourceCharacter(trimmed.charCodeAt(at), true)) at += 1
  return trimmed.startsWith('">', at)
}

function isExternalContext(trimmed: string): boolean {
  if (!trimmed.startsWith(EXTERNAL_CONTEXT_OPEN)) return false
  const nameEnd = trimmed.indexOf(">", EXTERNAL_CONTEXT_OPEN.length)
  if (nameEnd === -1) return false
  const name = trimmed.slice(EXTERNAL_CONTEXT_OPEN.length, nameEnd)
  return trimmed.endsWith(`</external_${name}>`)
}

function legacyContextOrigin(words: string): string | undefined {
  const trimmed = words.trim()
  const lower = trimmed.toLowerCase()
  const marked: readonly [string, string, string][] = [
    ["# agents.md instructions", "</instructions>", "Codex AGENTS.md instructions"],
    ["<environment_context>", "</environment_context>", "Codex environment"],
    ["<user_shell_command>", "</user_shell_command>", "Codex shell command"],
    ["<turn_aborted>", "</turn_aborted>", "Codex turn interrupted"],
    ["<subagent_notification>", "</subagent_notification>", "Codex agent message"],
    ["<recommended_plugins>", "</recommended_plugins>", "Codex context"],
    ["<skill>", "</skill>", "Codex context"],
  ]
  for (const [start, end, origin] of marked) {
    if (lower.startsWith(start) && lower.endsWith(end)) return origin
  }
  if (isHookPrompt(trimmed)) return "Codex hook prompt"
  if (isExternalContext(trimmed)) return "Codex context"
  if (
    isInternalContext(trimmed) ||
    (trimmed.startsWith("<goal_context>") && trimmed.endsWith("</goal_context>")) ||
    trimmed.startsWith(
      "Warning: The maximum number of unified exec processes you can keep open is",
    ) ||
    (trimmed.startsWith("Warning: apply_patch was requested via ") &&
      trimmed.endsWith("Use the apply_patch tool instead of exec_command.")) ||
    trimmed.startsWith("Warning: Your account was flagged for potentially high-risk cyber activity")
  ) {
    return "Codex context"
  }
  return undefined
}

const NOTICE_KIND = "multi_agent.subagent_notification"
const NOTICE_OPEN = "<subagent_notification>"
const NOTICE_CLOSE = "</subagent_notification>"

function noticeBody(role: string, kind: string | undefined, words: string): string | undefined {
  if (role !== "user" || kind !== NOTICE_KIND) return undefined
  const trimmed = words.trim()
  return trimmed.startsWith(NOTICE_OPEN) &&
    trimmed.endsWith(NOTICE_CLOSE) &&
    trimmed.length >= NOTICE_OPEN.length + NOTICE_CLOSE.length
    ? trimmed.slice(NOTICE_OPEN.length, trimmed.length - NOTICE_CLOSE.length)
    : undefined
}

function agentOrigin(author: unknown): string {
  return typeof author === "string" && author !== ""
    ? `Codex agent message from ${author}`
    : "Codex agent message"
}

function isRealtimeDelegation(words: string): boolean {
  const trimmed = words.trim()
  return trimmed.startsWith("<realtime_delegation>") && trimmed.endsWith("</realtime_delegation>")
}

const NO_RECORDED_SENDER = "sender not recorded: a realtime delegation or an app-server input"

const QUEUED_SENDER_NOT_RECORDED =
  "sender not recorded: a person, another session, Dispatch or a notice"

const HOOK_SENDERS_NOT_RECORDED =
  "senders not recorded: a hook, a person, another session, Dispatch or a notice"

const DEVELOPER_SENDERS_NOT_RECORDED =
  "senders not recorded: Codex, a hook, a person, another session, Dispatch or a notice"

function envoyEvent(words: string, id: string, at: number, ending = ""): CodexTranscriptEvent {
  const card = agentStreamCard(words)
  return {
    at,
    card: true,
    content: `${card?.words ?? words}${ending}`,
    id,
    kind: "event",
    origin: agentStreamCardOrigin(card?.from),
  }
}

function cardSend(
  tag: string | undefined,
  words: string,
):
  | {
      readonly dispatchMessageId: string
      readonly text: string
      readonly card: Pick<AgentStreamDeliveredMessage, "notes" | "sender">
    }
  | undefined {
  if (tag === undefined) return undefined
  const delivered = agentStreamCard(words)?.message
  return delivered === undefined
    ? undefined
    : {
        card: { notes: delivered.notes, sender: delivered.sender },
        dispatchMessageId: tag,
        text: delivered.body,
      }
}

function deliveredRow(
  delivery: Pick<CodexQueuedDelivery, "cardDispatchMessageId" | "dispatchMessageId">,
  words: string,
  id: string,
  at: number,
  ending = "",
): CodexTranscriptEvent {
  const person =
    delivery.dispatchMessageId === undefined
      ? cardSend(delivery.cardDispatchMessageId, words)
      : { dispatchMessageId: delivery.dispatchMessageId, text: words }
  if (person === undefined) return envoyEvent(words, id, at, ending)
  return {
    at,
    ...("card" in person && { card: person.card }),
    dispatchMessageId: person.dispatchMessageId,
    id,
    kind: "user",
    text: `${person.text}${ending}`,
  }
}

function queuedEvent(
  queued: CodexQueuedDelivery,
  words: string,
  content: unknown,
  id: string,
  at: number,
): CodexTranscriptEvent {
  const cut = queued.cut === true ? readSpilledEnding(words) : undefined
  const start = cut === undefined ? words : words.slice(0, cut.start)
  const whole =
    cut !== undefined &&
    queued.dispatchMessageId === undefined &&
    queued.cardDispatchMessageId !== undefined
      ? readSpilledText(cut, start)
      : undefined
  const row =
    whole !== undefined
      ? deliveredRow(queued, whole, id, at)
      : deliveredRow(
          queued,
          start,
          id,
          at,
          cut === undefined ? "" : spilledEnding(cut.bytes, "[local path]"),
        )
  const take = queued.take === undefined ? {} : { take: queued.take }
  return row.kind === "user" ? { ...row, ...userInput(content), ...take } : { ...row, ...take }
}

function hookEvents(
  items: readonly CodexInboxItem[],
  id: string,
  at: number,
): CodexTranscriptEvent[] {
  return items.map((item, index) => deliveredRow(item, item.content, `${id}:${index}`, at))
}

function holdsPrompt(role: "developer" | "user", words: string, kind: string | undefined): boolean {
  const start = words.trimStart()
  return (
    kind === "model.base_instructions" ||
    kind === "model_switch.instructions" ||
    kind === "personality.spec_instructions" ||
    (role === "developer" &&
      (start.startsWith("<model_switch>") || start.startsWith("<personality_spec>")))
  )
}

const ATTACHMENT_NOTES: readonly {
  readonly media: CodexLocalAttachment["media"]
  readonly before: string
  readonly after: string
  readonly filled: boolean
  readonly closing: string
}[] = [
  {
    media: "image",
    before: "Codex could not read the local image at `",
    after: "`: ",
    filled: true,
    closing: "",
  },
  {
    media: "audio",
    before: "Codex could not read the local audio at `",
    after: "`: ",
    filled: true,
    closing: "",
  },
  {
    media: "audio",
    before: "Codex cannot attach audio at `",
    after: "`: unsupported audio format; use wav, mp3, m4a, webm, or ogg.",
    filled: false,
    closing: "",
  },
  {
    media: "image",
    before: "Codex cannot attach image at `",
    after: "`: unsupported image `",
    filled: true,
    closing: "`.",
  },
  {
    media: "image",
    before: "Image located at `",
    after: "` is invalid: ",
    filled: true,
    closing: "",
  },
]

export function attachmentNote(
  candidate: CodexNoteCandidate,
  user: Extract<CodexTranscriptEvent, { kind: "user" }>,
): CodexAttachmentNote | undefined {
  const words = candidate.text
  if (user.texts?.includes(words)) return undefined
  for (const { media, path } of user.attachments ?? []) {
    for (const form of ATTACHMENT_NOTES) {
      if (form.media !== media) continue
      const head = `${form.before}${path}${form.after}`
      const end = words.length - form.closing.length
      if (end < head.length || !words.startsWith(head) || !words.endsWith(form.closing)) continue
      const filled = words.slice(head.length, end)
      if (!form.filled && filled !== "") continue
      return {
        closing: form.closing,
        filled,
        id: candidate.id,
        opening: `${form.before}${path === "" ? "" : "[local path]"}${form.after}`,
        path,
      }
    }
  }
  return undefined
}

function userInput(content: unknown): { texts: string[]; attachments: CodexLocalAttachment[] } {
  const texts: string[] = []
  const attachments: CodexLocalAttachment[] = []
  for (const part of Array.isArray(content) ? content : []) {
    const item = record(part)
    const type = item?.["type"]
    if (type === "text") {
      const words = text(item?.["text"])
      if (words !== undefined) texts.push(words)
    } else if (type === "local_image" || type === "local_audio") {
      const path = text(item?.["path"])
      if (path !== undefined) {
        attachments.push({ media: type === "local_image" ? "image" : "audio", path })
      }
    }
  }
  return { attachments, texts }
}

const XML_ESCAPES: Readonly<Record<string, string>> = {
  "&amp;": "&",
  "&lt;": "<",
  "&gt;": ">",
  "&quot;": '"',
  "&apos;": "'",
}

function contextPaths(origin: string, words: string): string[] {
  if (origin === "Codex AGENTS.md instructions") {
    const directory = /^# AGENTS\.md instructions for (.+)/.exec(words.trimStart())?.[1]
    return directory === undefined ? [] : [directory]
  }
  if (origin !== "Codex environment") return []
  const written = [...words.matchAll(/<cwd>([^<]*)<\/cwd>/g)]
  const open = "<workspace_roots>"
  const close = "</workspace_roots>"
  let from = words.indexOf(open)
  while (from !== -1) {
    const end = words.indexOf(close, from + open.length)
    if (end === -1) break
    written.push(...words.slice(from + open.length, end).matchAll(/<root>([^<]*)<\/root>/g))
    from = words.indexOf(open, end + close.length)
  }
  return written.flatMap(([, path = ""]) => {
    const plain = path.replace(
      /&(?:amp|lt|gt|quot|apos);/g,
      (entity) => XML_ESCAPES[entity] ?? entity,
    )
    return path === "" ? [] : plain === path ? [path] : [path, plain]
  })
}

const WRITABLE_ROOTS = " The writable root"

function writableRoots(words: string): string | undefined {
  const failed = new Set<number>()
  for (
    let sentence = words.indexOf(WRITABLE_ROOTS);
    sentence !== -1;
    sentence = words.indexOf(WRITABLE_ROOTS, sentence + WRITABLE_ROOTS.length)
  ) {
    let verb = sentence + WRITABLE_ROOTS.length
    if (words[verb] === "s") verb += 1
    const list = words.startsWith(" is ", verb)
      ? verb + " is ".length
      : words.startsWith(" are ", verb)
        ? verb + " are ".length
        : -1
    const read: number[] = []
    for (let open = list; open !== -1 && words[open] === "`" && !failed.has(open); ) {
      read.push(open)
      let close = open + 1
      while (close < words.length && words[close] !== "`" && words[close] !== "\n") close += 1
      if (words[close] !== "`") break
      if (words[close + 1] === ".") return words.slice(list, close + 1)
      open = words.startsWith(", `", close + 1) ? close + ", ".length + 1 : -1
    }
    for (const open of read) failed.add(open)
  }
  return undefined
}

function permissionsPaths(words: string): string[] {
  const roots = writableRoots(words)
  const named = [...(roots ?? "").matchAll(/`([^`\n]*)`/g)]
  const denied = words.indexOf("\n## Denied filesystem reads\n")
  if (denied >= 0) named.push(...words.slice(denied).matchAll(/^- path `([^`\n]*)`$/gm))
  return named.flatMap(([, path = ""]) => (path === "" ? [] : [path]))
}

function contextEvents(
  role: "developer" | "user",
  content: unknown,
  kinds: readonly string[] | undefined,
  id: string,
  at: number,
  deliveries: CodexDeliveries,
): CodexTranscriptEvent[] {
  const items: readonly unknown[] =
    typeof content === "string" ? [{ text: content }] : Array.isArray(content) ? content : []
  const named: string[] = []
  const shown = items.flatMap((item, index): (CodexTranscriptEvent | CodexNoteCandidate)[] => {
    const kind = kinds?.[index]
    const words = text(record(item)?.["text"])
    const itemId = items.length === 1 ? id : `${id}:${index}`
    if (kind?.startsWith("user.") && kind !== "user.audio") {
      return role === "user" &&
        kind === "user.text" &&
        words !== undefined &&
        ATTACHMENT_NOTES.some((form) => words.startsWith(form.before))
        ? [{ id: itemId, kind: "note", text: words }]
        : []
    }
    if (words === undefined) return []
    if (holdsPrompt(role, words, kind)) {
      return [
        {
          at,
          eventKind: "notice",
          id: itemId,
          kind: "event",
          origin: "Codex instructions changed",
        },
      ]
    }
    if (role === "developer" && kind !== "generic.turn_aborted") {
      if (
        kind === "permissions.instructions" ||
        (kind === undefined && words.trimStart().startsWith("<permissions instructions>"))
      ) {
        named.push(...permissionsPaths(words))
      }
      if (kind !== "hooks.additional_context" && kind !== undefined) {
        const origin = "Codex instructions"
        return [{ at, content: words, eventKind: "notice", id: itemId, kind: "event", origin }]
      }
      const delivered = deliveries.context(words)
      if (delivered !== undefined) return hookEvents(delivered, itemId, at)
      const origin = kind === undefined ? DEVELOPER_SENDERS_NOT_RECORDED : HOOK_SENDERS_NOT_RECORDED
      return [{ at, content: words, id: itemId, kind: "event", origin }]
    }
    const origin =
      kind === undefined || kind === "unknown" ? legacyContextOrigin(words) : contextOrigin(kind)
    if (origin === undefined) return []
    named.push(...contextPaths(origin, words))
    const notice = noticeBody(role, kind, words)
    const eventKind = contextKind(origin)
    return [
      {
        at,
        content: words,
        id: itemId,
        kind: "event",
        origin,
        ...(eventKind !== undefined && { eventKind }),
        ...(notice !== undefined && { notice }),
      },
    ]
  })
  const carried =
    named.length === 0
      ? shown
      : shown.map((item) => (item.kind === "event" ? { ...item, paths: named } : item))
  const rows = carried.filter((item): item is CodexTranscriptEvent => item.kind !== "note")
  return rows.length === carried.length ? rows : [{ at, items: carried, kind: "attachment-notes" }]
}

const UNIT_AGENT_STATUSES: readonly CodexAgentStatus[] = [
  "pending_init",
  "running",
  "interrupted",
  "shutdown",
  "not_found",
]

export function codexAgentStatus(value: unknown): CodexAgentStatus | undefined {
  if (typeof value === "string") return UNIT_AGENT_STATUSES.find((status) => status === value)
  const ended = record(value)
  if (ended === undefined) return undefined
  if ("completed" in ended) return "completed"
  if ("errored" in ended) return "errored"
  return undefined
}

function agentId(value: unknown): string | undefined {
  const id = text(value)
  return id === undefined || id.trim() === "" ? undefined : id
}

function subagentItem(item: Json): CodexSubagentItem | undefined {
  if (item["type"] === "SubAgentActivity") {
    const id = agentId(item["agent_thread_id"])
    if (id === undefined) return undefined
    return {
      activity: text(item["kind"]),
      call: text(item["id"]),
      id,
      path: text(item["agent_path"]),
      type: "activity",
    }
  }
  const receivers = Array.isArray(item["receiver_agents"]) ? item["receiver_agents"] : []
  return {
    call: text(item["id"]),
    failed: item["status"] === "failed",
    prompt: text(item["prompt"]),
    receivers: receivers.flatMap((value): CodexSpawnedAgent[] => {
      const agent = record(value)
      const id = agentId(agent?.["thread_id"])
      if (id === undefined) return []
      return [{ id, nickname: text(agent?.["agent_nickname"]), role: text(agent?.["agent_role"]) }]
    }),
    states: Object.entries(record(item["agents_states"]) ?? {}).flatMap(([id, value]) => {
      const status = codexAgentStatus(value)
      return status === undefined ? [] : [{ id, status }]
    }),
    tool: text(item["tool"]),
    type: "tool-call",
  }
}

const AGENT_RESULTS: readonly (readonly [string, "prefix" | "whole", CodexAgentStatus])[] = [
  ["Agent errored: ", "prefix", "errored"],
  ["Agent interrupted by Guardian: ", "prefix", "interrupted"],
  ["Agent shut down.", "whole", "shutdown"],
]

function agentResult(payload: Json, words: string): CodexSubagentItem | undefined {
  const path = text(payload["author"])
  const recipient = text(payload["recipient"])
  if (path === undefined || recipient === undefined) return undefined
  const head = `Message Type: FINAL_ANSWER\nTask name: ${recipient}\nSender: ${path}\nPayload:\n`
  if (!words.startsWith(head)) return undefined
  const said = words.slice(head.length)
  const found = AGENT_RESULTS.find(([opening, match]) =>
    match === "prefix" ? said.startsWith(opening) : said === opening,
  )
  return found === undefined ? undefined : { path, status: found[2], type: "result" }
}

function millis(value: unknown): number | undefined {
  return typeof value === "number" && Number.isFinite(value) ? value : undefined
}

const TOOL_ITEMS: ReadonlySet<unknown> = new Set([
  "CommandExecution",
  "McpToolCall",
  "DynamicToolCall",
  "FileChange",
  "CollabAgentToolCall",
])

function fileChanges(value: unknown): CodexFileChange[] {
  const changes: CodexFileChange[] = []
  for (const [path, raw] of Object.entries(record(value) ?? {})) {
    const change = record(raw)
    const type = change?.["type"]
    const written = text(type === "update" ? change?.["unified_diff"] : change?.["content"])
    if ((type === "add" || type === "delete" || type === "update") && written !== undefined) {
      changes.push({ change: type, path, text: written })
    }
  }
  return changes
}

const SHELLS: ReadonlySet<string> = new Set(["sh", "bash", "zsh", "dash"])

export function commandLine(argv: unknown): string | undefined {
  if (!Array.isArray(argv) || !argv.every((arg) => typeof arg === "string")) return undefined
  const [program = "", flag, script = ""] = argv
  const shell = SHELLS.has(program.slice(program.lastIndexOf("/") + 1))
  const line =
    shell && argv.length === 3 && (flag === "-c" || flag === "-lc")
      ? script
      : argv.map(shellQuote).join(" ")
  return line.trim() === "" ? undefined : line
}

function localPath(value: unknown): string | undefined {
  const given = text(value)
  if (given === undefined || !given.startsWith("file:")) return given
  try {
    return fileURLToPath(given)
  } catch {
    return undefined
  }
}

const PATCH_VERBS = { add: "Add", delete: "Delete", update: "Update" } as const

function patchText(changes: readonly CodexFileChange[]): string {
  const lines = ["*** Begin Patch"]
  for (const { change, path, text: written } of changes) {
    lines.push(`*** ${PATCH_VERBS[change]} File: ${path}`)
    const body = written.endsWith("\n") ? written.slice(0, -1) : written
    if (change === "delete" || written === "") continue
    lines.push(...body.split("\n").map((line) => (change === "add" ? `+${line}` : line)))
  }
  return `${[...lines, "*** End Patch"].join("\n")}\n`
}

function itemCall(item: Json): CodexItemCall | undefined {
  const status = text(item["status"])
  const stopped = status === "failed" || status === "declined"
  switch (item["type"]) {
    case "CommandExecution": {
      const cmd = commandLine(item["command"])
      if (cmd === undefined || item["source"] === "user_shell") return undefined
      const workdir = localPath(item["cwd"])
      return {
        arguments: JSON.stringify({ cmd, ...(workdir === undefined ? {} : { workdir }) }),
        failed: stopped,
        name: "exec_command",
        output: text(item["aggregated_output"]) ?? "",
      }
    }
    case "FileChange":
      return {
        arguments: patchText(fileChanges(item["changes"])),
        failed: stopped,
        name: "apply_patch",
        output: [text(item["stdout"]), text(item["stderr"])].filter(Boolean).join("\n"),
      }
    case "McpToolCall":
    case "DynamicToolCall": {
      const name = text(item["tool"])
      if (name === undefined) return undefined
      const mcp = item["type"] === "McpToolCall"
      const result = record(item["result"])
      const error = mcp ? text(record(item["error"])?.["message"]) : text(item["error"])
      const namespace = mcp ? `mcp__${text(item["server"]) ?? ""}` : text(item["namespace"])
      return {
        arguments: JSON.stringify(item["arguments"] ?? {}),
        failed:
          status === "failed" ||
          error !== undefined ||
          (mcp ? result?.["isError"] === true : item["success"] === false),
        name,
        ...(namespace === undefined ? {} : { namespace }),
        output: error ?? contentText(mcp ? result?.["content"] : item["content_items"]),
      }
    }
    default:
      return undefined
  }
}

function toolItem(payload: Json, item: Json, callId: string, at: number): CodexTranscriptEvent[] {
  if (!TOOL_ITEMS.has(item["type"])) return []
  const exitCode = item["exit_code"]
  const changes =
    item["type"] === "FileChange" && item["status"] === "completed"
      ? fileChanges(item["changes"])
      : undefined
  const call = itemCall(item)
  return [
    {
      at,
      callId,
      endedAt: millis(payload["completed_at_ms"]),
      kind: "tool-item",
      startedAt: millis(payload["started_at_ms"]),
      ...(typeof exitCode === "number" && Number.isSafeInteger(exitCode) ? { exitCode } : {}),
      ...(changes === undefined ? {} : { changes }),
      ...(call === undefined ? {} : { call }),
    },
  ]
}

export function transcriptReader(
  deliveries: CodexDeliveries = NO_DELIVERIES,
): (raw: string) => CodexTranscriptEvent[] {
  const codeModeCalls = new Set<string>()
  return (raw) => lineEvents(raw, deliveries, codeModeCalls)
}

function lineEvents(
  raw: string,
  deliveries: CodexDeliveries,
  codeModeCalls: Set<string>,
): CodexTranscriptEvent[] {
  let parsed: unknown
  try {
    parsed = JSON.parse(raw)
  } catch {
    return []
  }
  const line = record(parsed)
  const payload = record(line?.["payload"])
  if (line === undefined || payload === undefined) return []
  const at = lineTime(line)
  let entryId = text(payload["id"])
  const id = (): string =>
    (entryId ??=
      typeof line["ordinal"] === "number"
        ? `codex-line-${line["ordinal"]}`
        : `codex-${text(line["timestamp"]) ?? "undated"}-${createHash("sha256").update(raw).digest("hex").slice(0, 16)}`)
  const event = (
    origin: string,
    content?: string,
    eventKind?: AgentStreamEventKind,
  ): CodexTranscriptEvent[] => [
    {
      at,
      id: id(),
      kind: "event",
      origin,
      ...(content === undefined ? {} : { content }),
      ...(eventKind === undefined ? {} : { eventKind }),
    },
  ]
  const kind = text(payload["type"])
  switch (line["type"]) {
    case "session_meta":
      return [{ kind: "paths", values: [payload["cwd"]] }]
    case "event_msg": {
      if (kind === "task_started") {
        const turnId = text(payload["turn_id"])
        return turnId === undefined ? [] : [{ at, kind: "turn-started", turnId }]
      }
      if (kind === "task_complete" || kind === "turn_aborted") {
        const error = kind === "task_complete" ? record(payload["error"]) : undefined
        const outcome =
          kind === "turn_aborted" ? "incomplete" : error === undefined ? "completed" : "failed"
        const ended: CodexTranscriptEvent = {
          at,
          kind: "turn-ended",
          outcome,
          turnId: text(payload["turn_id"]),
        }
        if (error === undefined) return [ended]
        const words = text(error["message"])
        return [...event("Codex reply failed", words || undefined, "notice"), ended]
      }
      if (kind === "item_completed") {
        const item = record(payload["item"])
        const recordedId = text(item?.["id"])
        if (recordedId !== undefined) codeModeCalls.delete(recordedId)
        const tool =
          item === undefined || recordedId === undefined
            ? []
            : toolItem(payload, item, recordedId, at)
        if (item?.["type"] === "CollabAgentToolCall" || item?.["type"] === "SubAgentActivity") {
          const decoded = subagentItem(item)
          if (decoded === undefined) return tool
          const startedAt = millis(payload["started_at_ms"])
          const endedAt = millis(payload["completed_at_ms"])
          return [...tool, { at, endedAt, item: decoded, kind: "subagent", startedAt }]
        }
        const failedStatuses = FAILED_ITEM_STATUSES.get(text(item?.["type"]) ?? "")
        if (failedStatuses !== undefined) {
          const status = text(item?.["status"])
          return recordedId !== undefined && status !== undefined && failedStatuses.includes(status)
            ? [...tool, { at, callId: recordedId, kind: "tool-failed" }]
            : tool
        }
        if (item?.["type"] !== "UserMessage") return tool
        const itemId = text(item["id"]) ?? id()
        const words = contentText(item["content"])
        const clientId = text(item["client_id"])
        const queued = deliveries.queued(words, clientId)
        if (queued !== undefined) return [queuedEvent(queued, words, item["content"], itemId, at)]
        if (clientId !== undefined && uuidV7Time(clientId) !== undefined) {
          const origin = QUEUED_SENDER_NOT_RECORDED
          return [{ at, content: words, id: itemId, kind: "event", origin }]
        }
        if (clientId === undefined && isRealtimeDelegation(words)) {
          return [{ at, content: words, id: itemId, kind: "event", origin: NO_RECORDED_SENDER }]
        }
        return [{ at, id: itemId, kind: "user", text: words, ...userInput(item["content"]) }]
      }
      return []
    }
    case "turn_context": {
      const paths: CodexTranscriptEvent = {
        kind: "paths",
        values: [
          payload["cwd"],
          ...(Array.isArray(payload["workspace_roots"]) ? payload["workspace_roots"] : []),
        ],
      }
      const model = text(payload["model"])
      if (model === undefined) return [paths]
      const settings = record(record(payload["collaboration_mode"])?.["settings"])
      const effort = text(settings?.["reasoning_effort"]) ?? text(payload["effort"]) ?? null
      return [paths, { at, effort, kind: "settings", model }]
    }
    case "inter_agent_communication":
      return event(agentOrigin(payload["author"]), text(payload["content"]))
    case "compacted":
      return event("Codex compaction", text(payload["message"]), "compaction")
    case "response_item": {
      if (kind === "message") {
        const kinds = contentKinds(payload)
        const role = payload["role"]
        if (role === "developer" || role === "user") {
          return contextEvents(role, payload["content"], kinds, id(), at, deliveries)
        }
        if (role !== "assistant") return []
        const words = contentText(payload["content"])
        if (
          kinds?.some(
            (kind) =>
              kind === "multi_agent.inter_agent_message" ||
              kind === "multi_agent.inter_agent_completion_message",
          )
        ) {
          return event(agentOrigin(payload["author"]), words)
        }
        return [{ at, id: id(), kind: "assistant", text: words }]
      }
      if (kind === "agent_message") {
        const words = contentText(payload["content"])
        const shown = event(agentOrigin(payload["author"]), words)
        const result = agentResult(payload, words)
        if (result === undefined) return shown
        return [
          ...shown,
          { at, endedAt: undefined, item: result, kind: "subagent", startedAt: undefined },
        ]
      }
      if (kind === "compaction" || kind === "compaction_summary" || kind === "context_compaction") {
        return event("Codex compaction", undefined, "compaction")
      }
      if (kind === "configuration_update") {
        const effort = text(record(payload["reasoning"])?.["effort"])
        return event(
          "Codex configuration update",
          effort === undefined ? undefined : `Reasoning effort: ${effort}`,
          "notice",
        )
      }
      if (kind === "reasoning") {
        const summary = contentText(payload["summary"])
        return summary === "" ? [] : [{ at, id: id(), kind: "reasoning", text: summary }]
      }
      if (kind === "function_call" || kind === "custom_tool_call") {
        const callId = text(payload["call_id"])
        if (callId === undefined) return []
        if (codeModeCall(kind, payload)) rememberBounded(codeModeCalls, callId, CODE_MODE_CALLS_MAX)
        const args = payload["arguments"] ?? payload["input"]
        const namespace = text(payload["namespace"])
        return [
          {
            arguments: typeof args === "string" ? args : JSON.stringify(args ?? {}),
            at,
            callId,
            id: id(),
            kind: "tool-call",
            name: text(payload["name"]) ?? "tool",
            ...(namespace === undefined ? {} : { namespace }),
          },
        ]
      }
      if (
        kind === "local_shell_call" ||
        kind === "tool_search_call" ||
        kind === "web_search_call" ||
        kind === "image_generation_call"
      ) {
        const args =
          kind === "tool_search_call"
            ? { execution: payload["execution"], arguments: payload["arguments"] }
            : kind === "image_generation_call"
              ? { revised_prompt: payload["revised_prompt"] }
              : payload["action"]
        const callId = text(payload["call_id"]) ?? id()
        const call: CodexTranscriptEvent = {
          arguments: JSON.stringify(args ?? {}),
          at,
          callId,
          id: id(),
          kind: "tool-call",
          name: kind.slice(0, -"_call".length),
        }
        if (kind === "web_search_call") {
          return [call, { at, callId, kind: "tool-result", output: text(payload["status"]) ?? "" }]
        }
        if (kind === "image_generation_call") {
          const output =
            payload["result"] === undefined ? (text(payload["status"]) ?? "") : PICTURE_PLACEHOLDER
          return [call, { at, callId, kind: "tool-result", output }]
        }
        return [call]
      }
      if (
        kind === "function_call_output" ||
        kind === "custom_tool_call_output" ||
        kind === "tool_search_output"
      ) {
        const callId = text(payload["call_id"])
        if (callId === undefined) return []
        const output =
          kind === "tool_search_output"
            ? JSON.stringify({
                status: payload["status"],
                execution: payload["execution"],
                tools: payload["tools"],
              })
            : outputText(payload["output"])
        const result: CodexTranscriptEvent = { at, callId, kind: "tool-result", output }
        const codeMode = codeModeCalls.delete(callId)
        return codeMode && scriptFailed(payload["output"])
          ? [{ at, callId, kind: "tool-failed" }, result]
          : [result]
      }
      return []
    }
    default:
      return []
  }
}

export interface TranscriptFollower {
  stop(): void
  read(signal?: AbortSignal): Promise<void>
  withFile<T>(use: (file: FileHandle) => Promise<T>): Promise<T | undefined>
}

const TRANSCRIPT_POLL_MS = 500

export interface TranscriptLineAt {
  readonly start: number
  readonly body: Uint8Array
  readonly file: { readonly dev: number; readonly ino: number }
}

export function followTranscript(
  path: string,
  onLine: (line: string, at: TranscriptLineAt) => void,
  options: {
    readonly pollMs?: number
    readonly warn?: (text: string) => void
    readonly name?: string
    readonly caughtUp?: () => void
  } = {},
): TranscriptFollower {
  const pollMs = options.pollMs ?? TRANSCRIPT_POLL_MS
  let offset = 0
  let partial: Uint8Array[] = []
  let lineStart = 0
  let stopped = false
  let reading = false
  let again = false
  let opened: HeldFile | undefined
  let lastLine: Uint8Array | undefined
  let caughtUp = options.caughtUp
  const firstReadEnded = (): void => {
    const ended = caughtUp
    caughtUp = undefined
    ended?.()
  }
  const release = (): void => {
    letGo(opened)
    opened = undefined
  }
  let refused: string | undefined
  const refuse = (error: unknown): undefined => {
    const reason = messageFor(error)
    if (hasErrnoCode(error, "ENOENT") || reason === refused) return
    refused = reason
    options.warn?.(`could not open the ${options.name ?? "Codex"} transcript ${path}: ${reason}`)
  }
  const restart = (at: number): void => {
    offset = at
    lineStart = at
    partial = []
  }
  let watcher: FSWatcher | undefined
  let requested = 0
  const readers = new Map<number, () => void>()
  const finishRead = (through: number): void => {
    for (const [request, resolve] of readers) {
      if (request > through) break
      readers.delete(request)
      resolve()
    }
  }
  const decoder = new TextDecoder()

  const handOver = async (handle: FileHandle, file: Stats): Promise<void> => {
    const { size } = file
    if (size < offset) restart(0)
    while (offset < size && !stopped) {
      const buffer = new Uint8Array(Math.min(size - offset, 1 << 20))
      const { bytesRead } = await handle.read(buffer, 0, buffer.length, offset)
      if (bytesRead === 0) break
      const chunk = buffer.subarray(0, bytesRead)
      const chunkStart = offset
      offset += bytesRead
      let from = 0
      for (let end = chunk.indexOf(10); end !== -1; end = chunk.indexOf(10, from)) {
        const piece = chunk.subarray(from, end)
        const body = partial.length === 0 ? piece : Buffer.concat([...partial, piece])
        const start = lineStart
        partial = []
        lineStart = chunkStart + end + 1
        from = end + 1
        const line = decoder.decode(body)
        if (line.trim() !== "" && !stopped) {
          lastLine = body
          onLine(line, { body, file, start })
        }
      }
      if (from < chunk.length) partial.push(chunk.subarray(from))
    }
    if (lastLine !== undefined && lastLine.byteLength * 2 < lastLine.buffer.byteLength) {
      lastLine = lastLine.slice()
    }
  }

  const read = async (): Promise<void> => {
    if (stopped) return
    if (reading) {
      again = true
      return
    }
    reading = true
    try {
      do {
        again = false
        const through = requested
        const fresh = await open(path, "r").catch(refuse)
        if (fresh !== undefined) refused = undefined
        let file: Stats | undefined
        if (fresh !== undefined) {
          let moved: { readonly at: number; readonly file: Stats } | undefined
          try {
            const found = await fresh.stat()
            if (opened !== undefined && opened.dev === found.dev && opened.ino === found.ino) {
              file = found
            } else {
              if (opened !== undefined) await handOver(opened.handle, await opened.handle.stat())
              const at =
                opened === undefined || lastLine === undefined
                  ? 0
                  : await afterLine(fresh, found.size, lastLine)
              moved = { at, file: found }
            }
          } finally {
            if (moved === undefined) await fresh.close().catch(() => undefined)
          }
          if (moved !== undefined) {
            letGo(opened)
            opened = { handle: fresh, dev: moved.file.dev, ino: moved.file.ino, holds: 1 }
            restart(moved.at)
            file = moved.file
          }
        }
        if (opened === undefined) return
        const { handle } = opened
        await handOver(handle, file ?? (await handle.stat()))
        firstReadEnded()
        finishRead(through)
        if (watcher === undefined && !stopped) {
          try {
            watcher = watch(path, () => void read())
            watcher.on("error", () => undefined)
          } catch {}
        }
      } while (again && !stopped)
    } catch (error) {
      options.warn?.(
        `could not read the ${options.name ?? "Codex"} transcript ${path}: ${String(error)}`,
      )
    } finally {
      reading = false
      if (stopped) release()
      firstReadEnded()
    }
  }

  const timer = setInterval(() => void read(), pollMs)
  timer.unref?.()
  void read()
  return {
    read: (signal) => {
      if (signal?.aborted) return Promise.reject(signal.reason)
      if (stopped) return Promise.resolve()
      const request = ++requested
      const result = Promise.withResolvers<void>()
      const abort = (): void => {
        readers.delete(request)
        result.reject(signal?.reason)
      }
      readers.set(request, result.resolve)
      signal?.addEventListener("abort", abort, { once: true })
      void read()
      return result.promise.finally(() => signal?.removeEventListener("abort", abort))
    },
    withFile: async (use) => {
      const held = opened
      if (held === undefined) return undefined
      held.holds += 1
      try {
        return await use(held.handle)
      } finally {
        letGo(held)
      }
    },
    stop: () => {
      stopped = true
      clearInterval(timer)
      watcher?.close()
      if (!reading) release()
      finishRead(requested)
    },
  }
}

interface HeldFile {
  readonly handle: FileHandle
  readonly dev: number
  readonly ino: number
  holds: number
}

function letGo(held: HeldFile | undefined): void {
  if (held === undefined) return
  held.holds -= 1
  if (held.holds === 0) void held.handle.close().catch(() => undefined)
}

async function afterLine(handle: FileHandle, size: number, line: Uint8Array): Promise<number> {
  const chunk = new Uint8Array(Math.min(size, 1 << 20))
  const candidate = new Uint8Array(line.length)
  let lineFrom = 0
  for (let at = 0; at < size; ) {
    const { bytesRead } = await handle.read(chunk, 0, Math.min(chunk.length, size - at), at)
    if (bytesRead === 0) break
    const read = chunk.subarray(0, bytesRead)
    for (let end = read.indexOf(10); end !== -1; end = read.indexOf(10, end + 1)) {
      const newline = at + end
      if (newline - lineFrom === line.length) {
        const { bytesRead: got } = await handle.read(candidate, 0, line.length, lineFrom)
        if (got === line.length && Buffer.compare(candidate, line) === 0) return newline + 1
      }
      lineFrom = newline + 1
    }
    at += bytesRead
  }
  return 0
}

const TURN_CWD_CHUNK_BYTES = 256 * 1024
const TURN_CWD_LINE_MAX_BYTES = 1024 * 1024

export async function latestTurnCwd(transcriptPath: string | null): Promise<string | undefined> {
  if (transcriptPath === null) return undefined
  let handle: Awaited<ReturnType<typeof open>> | undefined
  try {
    handle = await open(transcriptPath, "r")
    let end = (await handle.stat()).size
    let carry = Buffer.alloc(0)
    let dropping = false
    while (end > 0) {
      const length = Math.min(end, TURN_CWD_CHUNK_BYTES)
      const chunk = Buffer.alloc(length)
      await handle.read(chunk, 0, length, end - length)
      end -= length
      const joined = dropping ? chunk : Buffer.concat([chunk, carry])
      const firstNewline = end === 0 ? -1 : joined.indexOf(10)
      if (firstNewline < 0 && end > 0) {
        if (!dropping && joined.length > TURN_CWD_LINE_MAX_BYTES) dropping = true
        carry = dropping ? Buffer.alloc(0) : joined
        continue
      }
      const stop = dropping ? Math.max(joined.lastIndexOf(10), 0) : joined.length
      dropping = false
      const whole = joined
        .subarray(firstNewline + 1, Math.max(stop, firstNewline + 1))
        .toString("utf8")
        .split("\n")
      carry = firstNewline < 0 ? Buffer.alloc(0) : joined.subarray(0, firstNewline)
      for (let index = whole.length - 1; index >= 0; index--) {
        const cwd = turnContextCwd(whole[index] ?? "")
        if (cwd !== undefined) return cwd
      }
    }
    return undefined
  } catch {
    return undefined
  } finally {
    await handle?.close().catch(() => undefined)
  }
}

function turnContextCwd(line: string): string | undefined {
  if (!line.includes('"turn_context"')) return undefined
  try {
    const parsed = JSON.parse(line) as { type?: unknown; payload?: { cwd?: unknown } }
    return parsed.type === "turn_context" && typeof parsed.payload?.cwd === "string"
      ? parsed.payload.cwd
      : undefined
  } catch {
    return undefined
  }
}

const foundTranscripts = new Map<string, string>()
const missedTranscripts = new Map<string, number>()
const TRANSCRIPT_MISS_MS = 30_000

export async function findTranscript(home: string, threadId: string): Promise<string | null> {
  if (!threadIdShape(threadId)) return null
  const key = `${home}\0${threadId}`
  const known = foundTranscripts.get(key)
  if (known !== undefined) return known
  const missed = missedTranscripts.get(key)
  if (missed !== undefined && Date.now() - missed < TRANSCRIPT_MISS_MS) return null
  const glob = new Bun.Glob(`**/rollout-*-${threadId}.jsonl`)
  const found: string[] = []
  try {
    for await (const file of glob.scan({ absolute: true, cwd: join(home, "sessions") })) {
      found.push(file)
    }
  } catch {
    return null
  }
  const newest = found.sort().at(-1)
  if (newest !== undefined) foundTranscripts.set(key, newest)
  else missedTranscripts.set(key, Date.now())
  return newest ?? null
}
