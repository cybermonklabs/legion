import { createHash } from "node:crypto"
import { open } from "node:fs/promises"
import { join } from "node:path"
import {
  type AgentStreamDeliveredMessage,
  agentStreamCardOrigin,
  PICTURE_PLACEHOLDER,
} from "@legion/contracts"
import { agentStreamCard } from "@legion/pi-shared/agent-stream"
import type { TakenMessage } from "../taken-messages"
import {
  type CodexDeliveries,
  type CodexInboxItem,
  type CodexQueuedDelivery,
  NO_DELIVERIES,
  QUEUED_UNDER_REUSED_ID,
  uuidV7Time,
} from "./codex-inbox"
import { contentText, finite, type Json, record, text } from "./codex-json"
import { type CodexImage, dataImage, outputImages } from "./codex-pictures"
import { readSpilledEnding, readSpilledText, spilledEnding } from "./codex-spill"
import { threadIdShape } from "./codex-thread-id"
import { type CodexToolItem, subagentActivity, toolItem } from "./codex-tool-items"

export type CodexTranscriptEvent =
  | { readonly kind: "turn-started"; readonly turnId: string; readonly at: number }
  | {
      readonly kind: "turn-ended"
      readonly turnId: string | undefined
      readonly at: number
      readonly aborted?: true
      readonly failed?: true
    }
  | { readonly kind: "paths"; readonly values: readonly unknown[] }
  | {
      readonly kind: "history"
      readonly paginated: boolean
    }
  | { readonly kind: "agent"; readonly nickname: string }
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
      readonly images?: readonly CodexImage[]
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
      readonly card?: true
      readonly paths?: readonly string[]
      readonly take?: TakenMessage
      readonly eventKind?: "compaction"
      readonly agentPath?: string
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
      readonly plaintextArguments?: true
      readonly at: number
    }
  | {
      readonly kind: "tool-result"
      readonly callId: string
      readonly output: string
      readonly at: number
      readonly id?: string
      readonly images?: readonly CodexImage[]
    }
  | {
      readonly kind: "tool-item"
      readonly id: string
      readonly item: CodexToolItem
      readonly at: number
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

function outputText(output: unknown, images?: readonly CodexImage[]): string {
  if (typeof output === "string") return output
  const pictures = images === undefined ? undefined : new Set(images.map((image) => image.part))
  const asRecord = record(output)
  if (asRecord !== undefined) return contentText(asRecord["content"] ?? asRecord["body"], pictures)
  return contentText(output, pictures)
}

const UNDATED_LINE_AT = 0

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

const SUBAGENT_NOTIFICATION_OPEN = "<subagent_notification>"
const SUBAGENT_NOTIFICATION_CLOSE = "</subagent_notification>"

function notifiedAgentPath(words: string): string | undefined {
  const trimmed = words.trim()
  if (
    !trimmed.startsWith(SUBAGENT_NOTIFICATION_OPEN) ||
    !trimmed.endsWith(SUBAGENT_NOTIFICATION_CLOSE)
  ) {
    return undefined
  }
  try {
    const body: unknown = JSON.parse(
      trimmed.slice(SUBAGENT_NOTIFICATION_OPEN.length, -SUBAGENT_NOTIFICATION_CLOSE.length),
    )
    return text(record(body)?.["agent_path"])
  } catch {
    return undefined
  }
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

const PLUGIN_HOOK = "Codex hook"

const TURN_ERROR = "Codex"

const PERSON_GOAL = "A person's Codex goal"
const isPersonGoal = (kind: string | undefined): boolean =>
  kind === "user.goal" || kind === "user.goal.omitted"
const PERSON_GOAL_OPEN = '<codex_internal_context source="user_goal">'
const PERSON_GOAL_CLOSE = "</codex_internal_context>"

function personGoalWords(words: string): string {
  const trimmed = words.trim()
  return trimmed.startsWith(PERSON_GOAL_OPEN) && trimmed.endsWith(PERSON_GOAL_CLOSE)
    ? trimmed.slice(PERSON_GOAL_OPEN.length, -PERSON_GOAL_CLOSE.length).trim()
    : trimmed
}

const BASE_INSTRUCTIONS_CHANGED = [
  "The following instructions replace the previous base instructions:",
  "The previous base instructions no longer apply. No replacement base instructions are active.",
]
const CURRENT_MODEL = "The current model is "
const MODEL_INSTRUCTIONS_TAG = "<model_instructions>"

function modelInstructionsRow(words: string, id: string, at: number): CodexTranscriptEvent {
  const start = words.trimStart()
  const body = (
    start.startsWith(MODEL_INSTRUCTIONS_TAG) ? start.slice(MODEL_INSTRUCTIONS_TAG.length) : start
  ).trimStart()
  const first = body.split("\n", 1)[0] ?? ""
  const changed = BASE_INSTRUCTIONS_CHANGED.some((notice) => body.includes(notice))
  return {
    at,
    id,
    kind: "event",
    origin: changed ? "Codex instructions changed" : "Codex model",
    ...(first.startsWith(CURRENT_MODEL) && { content: first }),
  }
}

function declaredToolNames(tools: unknown): string[] {
  if (!Array.isArray(tools)) return []
  return tools.flatMap((tool) => {
    const declared = record(tool)
    if (Array.isArray(declared?.["tools"])) return declaredToolNames(declared["tools"])
    const name = text(declared?.["name"])
    return name === undefined ? [] : [name]
  })
}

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
  delivery: Pick<CodexQueuedDelivery, "cardDispatchMessageId" | "dispatchMessageId" | "start">,
  words: string,
  id: string,
  at: number,
  ending = "",
): CodexTranscriptEvent {
  if (delivery.start) {
    return { at, content: `${words}${ending}`, id, kind: "event", origin: PLUGIN_HOOK }
  }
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
  deliveries: CodexDeliveries,
): CodexTranscriptEvent {
  const cut = queued.cut === true ? readSpilledEnding(words) : deliveries.spilled(words)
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

function userInput(content: unknown): {
  texts: string[]
  attachments: CodexLocalAttachment[]
  images?: CodexImage[]
} {
  const texts: string[] = []
  const attachments: CodexLocalAttachment[] = []
  const images: CodexImage[] = []
  for (const [part, value] of (Array.isArray(content) ? content : []).entries()) {
    const item = record(value)
    const type = item?.["type"]
    if (type === "text") {
      const words = text(item?.["text"])
      if (words !== undefined) texts.push(words)
    } else if (type === "local_image" || type === "local_audio") {
      const path = text(item?.["path"])
      if (path !== undefined) {
        attachments.push({ media: type === "local_image" ? "image" : "audio", path })
      }
    } else if (type === "image") {
      const image = dataImage(item?.["image_url"])
      if (image !== undefined) images.push({ bytes: image.bytes, mimeType: image.mimeType, part })
    }
  }
  return { attachments, texts, ...(images.length > 0 && { images }) }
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
  start: number | undefined,
): CodexTranscriptEvent[] {
  const items: readonly unknown[] =
    typeof content === "string" ? [{ text: content }] : Array.isArray(content) ? content : []
  const named: string[] = []
  const shown = items.flatMap((item, index): (CodexTranscriptEvent | CodexNoteCandidate)[] => {
    const kind = kinds?.[index]
    const words = text(record(item)?.["text"])
    const itemId = items.length === 1 ? id : `${id}:${index}`
    // Codex writes no UserMessage for a goal change, so its row comes from this item.
    if (role === "user" && isPersonGoal(kind)) {
      return words === undefined
        ? []
        : [{ at, content: personGoalWords(words), id: itemId, kind: "event", origin: PERSON_GOAL }]
    }
    if (kind?.startsWith("user.") && kind !== "user.audio") {
      return role === "user" &&
        kind === "user.text" &&
        words !== undefined &&
        ATTACHMENT_NOTES.some((form) => words.startsWith(form.before))
        ? [{ id: itemId, kind: "note", text: words }]
        : []
    }
    if (words === undefined) return []
    // Codex writes `<model_instructions>` only under this kind (since rust-v0.164.0), so a
    // kindless item that opens with it is another sender's.
    if (role === "developer" && kind === "model.instructions") {
      return [modelInstructionsRow(words, itemId, at)]
    }
    if (holdsPrompt(role, words, kind)) {
      return [{ at, id: itemId, kind: "event", origin: "Codex instructions changed" }]
    }
    if (role === "developer" && kind !== "generic.turn_aborted") {
      if (
        kind === "permissions.instructions" ||
        (kind === undefined && words.trimStart().startsWith("<permissions instructions>"))
      ) {
        named.push(...permissionsPaths(words))
      }
      const delivered =
        start !== undefined && (kind === "hooks.additional_context" || kind === undefined)
          ? deliveries.context(words, start)
          : undefined
      if (delivered === "start") {
        return [{ at, content: words, id: itemId, kind: "event", origin: PLUGIN_HOOK }]
      }
      if (delivered !== undefined) return hookEvents(delivered, itemId, at)
      const origin =
        kind === "hooks.additional_context"
          ? HOOK_SENDERS_NOT_RECORDED
          : kind === undefined
            ? DEVELOPER_SENDERS_NOT_RECORDED
            : "Codex instructions"
      return [{ at, content: words, id: itemId, kind: "event", origin }]
    }
    const origin =
      kind === undefined || kind === "unknown" ? legacyContextOrigin(words) : contextOrigin(kind)
    if (origin === undefined) return []
    named.push(...contextPaths(origin, words))
    const agentPath = origin === "Codex agent message" ? notifiedAgentPath(words) : undefined
    return [
      {
        at,
        content: words,
        id: itemId,
        kind: "event",
        origin,
        ...(kind === "compaction.summary" && { eventKind: "compaction" as const }),
        ...(agentPath !== undefined && { agentPath }),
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

export function transcriptReader(
  deliveries: CodexDeliveries = NO_DELIVERIES,
): (raw: string, start?: number) => CodexTranscriptEvent[] {
  let first = true
  let ownFrom: number | undefined
  return (raw, start) => {
    const line = parsedLine(raw)
    if (line === undefined) return []
    if (first) {
      first = false
      // A forked subagent's rollout copies its parent's history before the ordinal its
      // `session_meta` names (protocol/src/protocol.rs:3589-3594 at rust-v0.171.0).
      if (line["type"] === "session_meta") {
        ownFrom = finite(record(line["payload"])?.["subagent_history_start_ordinal"])
      }
    } else if (ownFrom !== undefined) {
      const ordinal = finite(line["ordinal"])
      if (ordinal !== undefined && ordinal < ownFrom) return []
    }
    return lineEvents(raw, line, deliveries, start)
  }
}

function parsedLine(raw: string): Json | undefined {
  try {
    return record(JSON.parse(raw))
  } catch {
    return undefined
  }
}

// Codex's terminal's words for a turn stopped at its budget
// (tui/src/chatwidget/input_restore.rs:469-472 at rust-v0.171.0).
const BUDGET_STOP = "Goal budget reached - the turn was stopped."

// Codex's agent status reads every stop but an interrupt as an error
// (core/src/agent/status.rs:13-19 at rust-v0.171.0), though its app server shows `replaced` and
// `review_ended` as interrupts.
function turnError(kind: "task_complete" | "turn_aborted", payload: Json): string | undefined {
  const error = text(record(payload["error"])?.["message"])
  if (kind === "task_complete") return error
  const reason = text(payload["reason"])
  if (reason === undefined || reason === "interrupted") return undefined
  return error ?? (reason === "budget_limited" ? BUDGET_STOP : reason)
}

function lineEvents(
  raw: string,
  line: Json,
  deliveries: CodexDeliveries,
  start: number | undefined,
): CodexTranscriptEvent[] {
  const payload = record(line["payload"])
  if (payload === undefined) return []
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
    eventKind?: "compaction",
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
  const agentEvent = (author: unknown, content: string | undefined): CodexTranscriptEvent[] => {
    const from = text(author)
    return [
      {
        at,
        id: id(),
        kind: "event",
        origin: agentOrigin(author),
        ...(content === undefined ? {} : { content }),
        ...(from === undefined ? {} : { agentPath: from }),
      },
    ]
  }
  const kind = text(payload["type"])
  switch (line["type"]) {
    case "session_meta": {
      const spawned = record(record(record(payload["source"])?.["subagent"])?.["thread_spawn"])
      const nickname = text(payload["agent_nickname"]) ?? text(spawned?.["agent_nickname"])
      return [
        { kind: "paths", values: [payload["cwd"]] },
        { kind: "history", paginated: payload["history_mode"] === "paginated" },
        ...(nickname === undefined ? [] : [{ kind: "agent" as const, nickname }]),
      ]
    }
    case "event_msg": {
      if (kind === "task_started") {
        const turnId = text(payload["turn_id"])
        return turnId === undefined ? [] : [{ at, kind: "turn-started", turnId }]
      }
      if (kind === "sub_agent_activity") {
        const activityId = text(payload["event_id"])
        const occurred = finite(payload["occurred_at_ms"])
        const endedAt = occurred !== undefined && occurred > 0 ? occurred : at
        const tool = subagentActivity(payload, endedAt === UNDATED_LINE_AT ? {} : { endedAt })
        return activityId === undefined || tool === undefined
          ? []
          : [{ at, id: activityId, item: tool, kind: "tool-item" }]
      }
      if (kind === "task_complete" || kind === "turn_aborted") {
        const turnId = text(payload["turn_id"])
        const words = turnError(kind, payload)
        const end: CodexTranscriptEvent = {
          at,
          kind: "turn-ended",
          turnId,
          ...(kind === "turn_aborted" && { aborted: true }),
          ...(words !== undefined &&
            text(payload["reason"]) !== "budget_limited" && { failed: true }),
        }
        // Codex's live `error` event never enters the rollout (rollout/src/policy.rs:161-162 at
        // rust-v0.171.0). Drawn before the end, the row stays inside its turn.
        return words === undefined ? [end] : [...event(TURN_ERROR, words), end]
      }
      if (kind === "item_completed") {
        const item = record(payload["item"])
        if (item === undefined) return []
        if (item["type"] !== "UserMessage") {
          const itemId = text(item["id"])
          const tool =
            itemId === undefined
              ? undefined
              : toolItem(item, payload, at === UNDATED_LINE_AT ? undefined : at)
          return itemId === undefined || tool === undefined
            ? []
            : [{ at, id: itemId, item: tool, kind: "tool-item" }]
        }
        const itemId = text(item["id"]) ?? id()
        const words = contentText(item["content"])
        const clientId = text(item["client_id"])
        const queued = start === undefined ? undefined : deliveries.queued(words, clientId, start)
        if (queued !== undefined && queued !== QUEUED_UNDER_REUSED_ID) {
          return [queuedEvent(queued, words, item["content"], itemId, at, deliveries)]
        }
        // While the plugin follows the session it records every line it queues, so a queued line
        // with no record then is one a person queued with `codex queue`.
        const made = clientId === undefined ? undefined : uuidV7Time(clientId)
        if (
          queued === QUEUED_UNDER_REUSED_ID ||
          (made !== undefined && !deliveries.followed(made))
        ) {
          const spill = deliveries.spilled(words)
          const content =
            spill === undefined
              ? words
              : `${words.slice(0, spill.start)}${spilledEnding(spill.bytes, "[local path]")}`
          return [{ at, content, id: itemId, kind: "event", origin: QUEUED_SENDER_NOT_RECORDED }]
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
      return agentEvent(payload["author"], text(payload["content"]))
    case "compacted":
      return event("Codex compaction", text(payload["message"]), "compaction")
    case "response_item": {
      if (kind === "message") {
        const kinds = contentKinds(payload)
        const role = payload["role"]
        if (role === "developer" || role === "user") {
          return contextEvents(role, payload["content"], kinds, id(), at, deliveries, start)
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
          return agentEvent(payload["author"], words)
        }
        return [{ at, id: id(), kind: "assistant", text: words }]
      }
      if (kind === "agent_message") {
        return agentEvent(payload["author"], contentText(payload["content"]))
      }
      if (kind === "compaction" || kind === "compaction_summary" || kind === "context_compaction") {
        return event("Codex compaction", undefined, "compaction")
      }
      if (kind === "additional_tools") {
        const names = declaredToolNames(payload["tools"])
        return names.length === 0 ? [] : event("Codex tools", `Added tools: ${names.join(", ")}.`)
      }
      if (kind === "configuration_update") {
        const effort = text(record(payload["reasoning"])?.["effort"])
        return event(
          "Codex configuration update",
          effort === undefined ? undefined : `Reasoning effort: ${effort}`,
        )
      }
      if (kind === "reasoning") {
        const summary = contentText(payload["summary"])
        return summary === "" ? [] : [{ at, id: id(), kind: "reasoning", text: summary }]
      }
      if (kind === "function_call" || kind === "custom_tool_call") {
        const callId = text(payload["call_id"])
        if (callId === undefined) return []
        const args = payload["arguments"] ?? payload["input"]
        const namespace = text(payload["namespace"])
        const sealed = payload["encrypted_function_args"]
        return [
          {
            arguments: typeof args === "string" ? args : JSON.stringify(args ?? {}),
            at,
            callId,
            id: id(),
            kind: "tool-call",
            name: text(payload["name"]) ?? "tool",
            ...(namespace !== undefined && { namespace }),
            ...(Array.isArray(sealed) && sealed.length === 0 && { plaintextArguments: true }),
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
        if (callId === undefined) {
          if (kind !== "function_call_output") return []
          const origin = payload["name"] === "goal_objective" ? "Codex goal" : "Codex tool output"
          return event(origin, outputText(payload["output"]))
        }
        const images = kind === "tool_search_output" ? undefined : outputImages(payload["output"])
        const output =
          kind === "tool_search_output"
            ? JSON.stringify({
                status: payload["status"],
                execution: payload["execution"],
                tools: payload["tools"],
              })
            : outputText(payload["output"], images)
        return [
          {
            at,
            callId,
            id: id(),
            kind: "tool-result",
            output,
            ...(images !== undefined && { images }),
          },
        ]
      }
      return []
    }
    default:
      return []
  }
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
