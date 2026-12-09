import { createHash } from "node:crypto"
import { type FSWatcher, watch } from "node:fs"
import { open } from "node:fs/promises"
import { join } from "node:path"
import { PICTURE_PLACEHOLDER } from "@legion/contracts"
import { envoyCardEvent } from "../envoy-card-event"
import { readSpilledEnding, spilledEnding } from "./codex-cli"
import {
  type CodexDeliveries,
  type CodexInboxItem,
  type CodexQueuedDelivery,
  NO_DELIVERIES,
} from "./codex-inbox"
import { threadIdShape } from "./codex-thread-id"

/**
 * What a Codex session's transcript says, one line at a time.
 *
 * Codex appends each session to one JSON-lines file as it runs (`<Codex home>/sessions/<date>/
 * rollout-<time>-<session id>.jsonl`; every hook is handed its path as `transcript_path`). Each
 * line is `{timestamp, ordinal?, type, payload}`. Model-facing response items, inter-agent
 * messages and compaction summaries become conversation rows, including runtime instructions
 * and hook deliveries. A row this plugin delivered is named from what its inbox kept of the
 * delivery (`CodexDeliveries`, `./codex-inbox`), never from its words: a hook context's messages,
 * and a message `codex queue` was handed, an Envoy card's or a person's Dispatch message. Every
 * other completed UserMessage is the person's own, all of its words, but a realtime delegation,
 * which Codex itself submits with no client id, in a session `codex exec` did not start and other
 * than as the prompt that opens a turn of `codex exec resume` (`isRealtimeDelegation`,
 * `RolloutSession.execResumePrompt`). Codex's own note for a local picture or sound it could not
 * attach is an item of the person's message, which that UserMessage tells apart
 * (`attachmentNote`). Turn boundaries and settings update session state;
 * bookkeeping and the system prompt never become rows.
 * Unknown response kinds are ignored. Measured on Codex CLI 0.154.0.
 */
export type CodexTranscriptEvent =
  | { readonly kind: "turn-started"; readonly turnId: string; readonly at: number }
  | { readonly kind: "turn-ended"; readonly turnId: string | undefined; readonly at: number }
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
      /** A completed UserMessage's own text items, in its order; absent on a Dispatch message
       *  the hook delivered. */
      readonly texts?: readonly string[]
      /** A completed UserMessage's local pictures and sounds; absent on a Dispatch message the
       *  hook delivered. */
      readonly attachments?: readonly CodexLocalAttachment[]
    }
  | {
      /** A person's message with an item shaped as Codex's note for a local file: the rows of
       *  its items in item order, each such item in its place as a candidate, which the
       *  UserMessage that follows tells apart (`attachmentNote`). */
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
      /** The local paths this row's message names (`contextPaths`, `permissionsPaths`), which the
       *  host hides from this row on, as it hides the paths of a `paths` event. */
      readonly paths?: readonly string[]
      readonly at: number
    }
  | { readonly kind: "assistant"; readonly id: string; readonly text: string; readonly at: number }
  | { readonly kind: "reasoning"; readonly id: string; readonly text: string; readonly at: number }
  | {
      readonly kind: "tool-call"
      readonly id: string
      readonly callId: string
      readonly name: string
      readonly arguments: string
      readonly at: number
    }
  | {
      readonly kind: "tool-result"
      readonly callId: string
      readonly output: string
      readonly at: number
    }

/** A local file a person's message attaches, by the media Codex reads it as: a completed
 *  UserMessage's `local_image` or `local_audio` item (protocol/src/user_input.rs:34-43). */
export interface CodexLocalAttachment {
  readonly media: "image" | "audio"
  readonly path: string
}

/** An item of a person's message shaped as Codex's note for a local file, with the id its row
 *  takes. */
export interface CodexNoteCandidate {
  readonly kind: "note"
  readonly id: string
  readonly text: string
}

/** Codex's note for the local file at `path`, in three parts: its own words up to what it fills
 *  in, with `[local path]` where it names the file (nothing where the path is empty); what it
 *  fills in, an error or a mime type, in which a reader hides local paths, `path` among them; and
 *  the words that end it. */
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

/** A tool call's output as text: Codex writes a string, or a list of content parts. */
function outputText(output: unknown): string {
  if (typeof output === "string") return output
  const asRecord = record(output)
  if (asRecord !== undefined) return contentText(asRecord["content"] ?? asRecord["body"])
  return contentText(output)
}

function lineTime(line: Json, fallback: number): number {
  const stamp = text(line["timestamp"])
  const parsed = stamp === undefined ? Number.NaN : Date.parse(stamp)
  return Number.isFinite(parsed) ? parsed : fallback
}

/** Codex's content annotations are positional, one kind per content item. */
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

/** A hook prompt's tags and the attribute that opens it (`isHookPrompt`). */
const HOOK_PROMPT_OPEN = "<hook_prompt"
const HOOK_PROMPT_RUN_ID = 'hook_run_id="'
const HOOK_PROMPT_CLOSE = "</hook_prompt>"

/** An internal context item's tags (`isInternalContext`). */
const INTERNAL_CONTEXT_OPEN = '<codex_internal_context source="'
const INTERNAL_CONTEXT_CLOSE = "</codex_internal_context>"

/** An external context item's open tag, up to its name (`isExternalContext`). */
const EXTERNAL_CONTEXT_OPEN = "<external_"

/** Whether the character at `at` is whitespace as a pattern's `\s` reads it: `trim` takes off
 *  the same characters. */
function isWhitespace(text: string, at: number): boolean {
  return text[at]?.trim() === ""
}

/** Whether the code unit `code` is a lowercase ASCII letter, or with `rest`, also a digit or
 *  `_`: the first character of an internal context's source, and each one after it. */
function isSourceCharacter(code: number, rest: boolean): boolean {
  return (
    (code >= 0x61 && code <= 0x7a) || (rest && ((code >= 0x30 && code <= 0x39) || code === 0x5f))
  )
}

/** Whether `trimmed` is one whole hook prompt: `<hook_prompt`, whitespace, `hook_run_id="`, a run
 *  id that holds no `"` and not only whitespace, `">`, the prompt, and `</hook_prompt>` at its
 *  end. The open tag is read forward once and the close is only the text's end, so the time
 *  grows with the text's length and no faster; the close holds no `"`, so it cannot overlap the
 *  open tag's `">`. */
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

/** Whether `trimmed` is one whole internal context item: `<codex_internal_context source="`, a
 *  source of a lowercase letter and then lowercase letters, digits or `_`, `">`, the context, and
 *  `</codex_internal_context>` at its end, read as `isHookPrompt` reads its tags. */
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

/** Whether `trimmed` is one whole external context item: `<external_`, a name that holds no `>`
 *  and may be empty, `>`, the context, and `</external_`, the same name and `>` at its end. The
 *  name runs to the first `>`, found once forward, and the close is only the text's end, so the
 *  time grows with the text's length and no faster. */
function isExternalContext(trimmed: string): boolean {
  if (!trimmed.startsWith(EXTERNAL_CONTEXT_OPEN)) return false
  const nameEnd = trimmed.indexOf(">", EXTERNAL_CONTEXT_OPEN.length)
  if (nameEnd === -1) return false
  const name = trimmed.slice(EXTERNAL_CONTEXT_OPEN.length, nameEnd)
  return trimmed.endsWith(`</external_${name}>`)
}

/** The legacy text matchers in Codex core/src/context/contextual_user_message.rs (0.154.0).
 *  Unmatched text is left to item_completed/UserMessage, not guessed to be context. */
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

function agentOrigin(author: unknown): string {
  return typeof author === "string" && author !== ""
    ? `Codex agent message from ${author}`
    : "Codex agent message"
}

/** Whether `words` are one whole `RealtimeDelegation` block
 *  (core/src/context/realtime_delegation.rs), the words Codex 0.154.0 submits as typed input for
 *  a realtime conversation's handoff to the agent (core/src/session/turn_input.rs
 *  `route_realtime_text_input`). The words alone are no sender: a person can type them. Codex
 *  submits its own with no client id and no thread settings (`TurnInputRequest::user_input`,
 *  protocol/src/turn_input.rs:81-87), so the reader names such a block Codex's only in a
 *  UserMessage with no client id, in a session `codex exec` did not start, that is not the first
 *  UserMessage of a turn `codex exec resume` opened (`lineEvents`,
 *  `RolloutSession.execResumePrompt`). */
function isRealtimeDelegation(words: string): boolean {
  const trimmed = words.trim()
  return trimmed.startsWith("<realtime_delegation>") && trimmed.endsWith("</realtime_delegation>")
}

/** An Envoy message this plugin delivered as `words`, `renderInbound`'s text, as its row: a
 *  card's sender and words (`envoyCardEvent`), or, where the words read as no card, the words
 *  under Envoy; then `ending`, the line a text `codex queue` was handed cut ends with
 *  (`queuedEvent`). */
function envoyEvent(words: string, id: string, at: number, ending = ""): CodexTranscriptEvent {
  const card = envoyCardEvent(words)
  return {
    at,
    card: true,
    content: `${card?.content ?? words}${ending}`,
    id,
    kind: "event",
    origin: card?.origin ?? "Envoy message",
  }
}

/** The UserMessage `words`, of the input `content`, that this plugin handed `codex queue` as
 *  `queued` says: a person's Dispatch message, theirs and tagged with it, else an Envoy message.
 *  A text `fitArgument` cut (it cuts every queued text past its bound) shows the start Codex got,
 *  read as a card where it reads as one, then the line naming the file that holds all of it, a
 *  local path of this plugin's, hidden. */
function queuedEvent(
  queued: CodexQueuedDelivery,
  words: string,
  content: unknown,
  id: string,
  at: number,
): CodexTranscriptEvent {
  const cut = queued.cut === true ? readSpilledEnding(words) : undefined
  const start = cut === undefined ? words : words.slice(0, cut.start)
  const ending = cut === undefined ? "" : spilledEnding(cut.bytes, "[local path]")
  if (queued.dispatchMessageId === undefined) return envoyEvent(start, id, at, ending)
  return {
    at,
    dispatchMessageId: queued.dispatchMessageId,
    id,
    kind: "user",
    text: `${start}${ending}`,
    ...userInput(content),
  }
}

/** The rows of a hook context whose messages the inbox kept (`CodexDeliveries.context`), each in
 *  its place: a person's Dispatch message theirs, with all of its words and its tag, and an Envoy
 *  message Envoy's. */
function hookEvents(
  items: readonly CodexInboxItem[],
  id: string,
  at: number,
): CodexTranscriptEvent[] {
  return items.map((item, index): CodexTranscriptEvent => {
    const itemId = `${id}:${index}`
    return item.dispatchMessageId === undefined
      ? envoyEvent(item.content, itemId, at)
      : {
          at,
          dispatchMessageId: item.dispatchMessageId,
          id: itemId,
          kind: "user",
          text: item.content,
        }
  })
}

/** Whether a context item holds the model's base or personality prompt: by its own kind, or, on
 *  a rollout with no kinds, by the tag Codex renders it in. Codex writes those tags only in
 *  developer messages (core/src/context/model_switch_instructions.rs:22-24,
 *  personality_spec_instructions.rs:20-22), so in a user item they are a person's words. */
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

/** The notes Codex 0.154.0 writes into a person's message, as `user.text` items, in place of a
 *  local picture or sound it could not attach (protocol/src/models.rs). Each is the words before
 *  the path, which Codex prints as `path.display()`, the words after it, whether Codex fills in a
 *  part of its own next, and the words that end the note:
 *  - a picture or sound it could not read, with the error (:1616-1626, written at :2012-2016 and
 *    :2029-2033);
 *  - a sound in a format it does not send (:1781-1788, written at :1795-1796);
 *  - a picture in a format it does not send, with the mime type, or one it cannot decode, with
 *    the error (:1711-1732), written only where Codex prepares a picture as it records it
 *    (:1734-1773), which it does not for a person's message in 0.154.0
 *    (core/src/session/mod.rs:3323-3327). */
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

/** The note an item `candidate` of a person's message is, judged by the message's completed
 *  UserMessage `user`, or undefined where it is none. Codex records the message, then the
 *  UserMessage of the same input (core/src/session/mod.rs:4554-4581). The message writes each of
 *  the person's texts as its own item and each local file Codex could not attach as its note, all
 *  `user.text` (mod.rs:3323-3356, protocol/src/models.rs:1970-2042), while the UserMessage holds
 *  only the person's input: their texts, and their local files by path
 *  (protocol/src/user_input.rs:11-55). So an item is Codex's note where it is none of the
 *  UserMessage's texts and is the whole of a note above for a file the UserMessage attaches as
 *  that media: a person who typed the same words keeps only their own row. */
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

/** A completed UserMessage's own texts and local files: its `content` is the person's input, each
 *  item tagged by its `type` (protocol/src/items.rs:80-86, protocol/src/user_input.rs:11-55). */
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

/** What Codex writes for `&`, `<`, `>`, `"` and `'` in a value it puts in an XML element
 *  (`push_xml_escaped_text`, core/src/context/environment_context.rs:199-210). */
const XML_ESCAPES: Readonly<Record<string, string>> = {
  "&amp;": "&",
  "&lt;": "<",
  "&gt;": ">",
  "&quot;": '"',
  "&apos;": "'",
}

/**
 * The local paths a user context item of `origin` names, which its message hides before its
 * turn's `turn_context` names them: Codex records a turn's context items before its
 * `turn_context` (core/src/session/mod.rs:4340-4355), so a directory a turn changes to, or a
 * workspace root that only the environment item and that `turn_context` name, is named here first.
 * - An environment item names each environment's directory as `<cwd>`
 *   (core/src/context/world_state/environment.rs:315-319) and the primary one's workspace roots as
 *   the `<root>` items of `<workspace_roots>` (core/src/context/environment_context.rs:59-67),
 *   each escaped for XML, so each is hidden both as Codex wrote it and as the path itself.
 * - An AGENTS.md item names its directory in its heading, `# AGENTS.md instructions for <dir>`
 *   (core/src/context/user_instructions.rs:27-33).
 */
function contextPaths(origin: string, words: string): string[] {
  if (origin === "Codex AGENTS.md instructions") {
    const directory = /^# AGENTS\.md instructions for (.+)/.exec(words.trimStart())?.[1]
    return directory === undefined ? [] : [directory]
  }
  if (origin !== "Codex environment") return []
  const written = [...words.matchAll(/<cwd>([^<]*)<\/cwd>/g)]
  // Each `<workspace_roots>` runs to the first close tag after it, searched for from where the
  // last one ended, so the time grows with the text's length: a lazy pattern scans to the text's
  // end again from each open tag that no close tag follows.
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

/** What opens a permissions item's sentence of writable roots (`writableRoots`). */
const WRITABLE_ROOTS = " The writable root"

/**
 * The list of roots of the first sentence of writable roots in `words`, as written, or undefined
 * where `words` holds none: ` The writable root`, an optional `s`, ` is ` or ` are `, then one or
 * more roots joined by `, `, each in backticks with no backtick and no line break inside, then
 * `.`. Each list is read forward from its first backtick, and each sentence is looked for with
 * `indexOf` after the one before it. A later sentence can open inside a root of an earlier one
 * whose list failed, and its list then runs over that list's backticks, in step with it or
 * reading its closing backticks as opening ones. So each opening backtick a failed list read is
 * kept, and a list that comes to one fails there: no backtick opens a root twice, and the time
 * grows with the text's length.
 */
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

/**
 * The local paths a developer permissions item names (prompts/src/permissions_instructions.rs),
 * each as the path itself: its writable roots, ` The writable root is `<root>`.` or ` The
 * writable roots are `<root>`, `<root>`.` (:328-344), and each path it denies reading, a
 * `- path `<path>`` line under `## Denied filesystem reads` (:346-366), whose `- glob` lines are
 * patterns, not paths. Codex writes the permissions before the environment
 * (core/src/session/world_state.rs:161-241), at a turn's start and in a change mid-turn
 * (core/src/session/mod.rs:3416-3448), and a root from the configuration is in no other item.
 */
function permissionsPaths(words: string): string[] {
  const roots = writableRoots(words)
  const named = [...(roots ?? "").matchAll(/`([^`\n]*)`/g)]
  const denied = words.indexOf("\n## Denied filesystem reads\n")
  if (denied >= 0) named.push(...words.slice(denied).matchAll(/^- path `([^`\n]*)`$/gm))
  return named.flatMap(([, path = ""]) => (path === "" ? [] : [path]))
}

/** A developer or user message's rows: one per content item, in the message's order, each judged
 *  by its own kind. Codex writes one kind per item (core/src/context_manager/updates.rs:12-30) and
 *  puts several items in one message: a full context render writes most of its developer items as
 *  one message, giving a few their own, and all its user items as another
 *  (core/src/session/mod.rs:4114-4157), and a turn's world-state changes merge each run of items
 *  of one role into one message (updates.rs:32-60).
 *  - A `user.` item is the person's own input, as Codex itself reads it
 *    (core/src/context_manager/history_user_authorization.rs:69-73), and its completed
 *    UserMessage is its row. A `user.text` item that starts as Codex's note for a local picture or
 *    sound it could not attach is a candidate in its place: the message then goes out whole as
 *    `attachment-notes`, for that UserMessage to tell apart (`attachmentNote`). A `user.audio`
 *    item is the person's sound, which has no text and so no row, or the text Codex puts in its
 *    place when it could not prepare it (utils/audio/src/lib.rs:90-101), which shows as Codex
 *    context.
 *  - An item that holds a prompt shows only its heading.
 *  - A developer item is a hook's context or Codex instructions, except the marker of an
 *    interrupted turn, which is named by its kind as its user item is. A hook's context that the
 *    session's inbox handed Codex shows each message the inbox kept of it (`hookEvents`), any
 *    other one as the hook's whole text. A user item is named by its kind, or, where Codex wrote
 *    none or `unknown` (a hook prompt in 0.154.0), by Codex's own text matchers. Every row of a
 *    message carries the local paths its permissions item (`permissionsPaths`) and its
 *    environment and AGENTS.md items (`contextPaths`) name.
 *  A message of one item keeps the message's id; a bundle's item is `<id>:<its place>`. */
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
      return [{ at, id: itemId, kind: "event", origin: "Codex instructions changed" }]
    }
    // Codex 0.154.0 writes its marker of an interrupted turn as a developer item in a multi-agent
    // V2 session, and as a user item elsewhere; either way it is the same row of Codex's.
    if (role === "developer" && kind !== "generic.turn_aborted") {
      if (
        kind === "permissions.instructions" ||
        (kind === undefined && words.trimStart().startsWith("<permissions instructions>"))
      ) {
        named.push(...permissionsPaths(words))
      }
      const origin = kind === "hooks.additional_context" ? "Codex hook" : "Codex instructions"
      // The hook's context goes in under its own kind, and under none on an older rollout.
      const delivered =
        kind === "hooks.additional_context" || kind === undefined
          ? deliveries.context(words)
          : undefined
      return delivered === undefined
        ? [{ at, content: words, id: itemId, kind: "event", origin }]
        : hookEvents(delivered, itemId, at)
    }
    const origin =
      kind === undefined || kind === "unknown" ? legacyContextOrigin(words) : contextOrigin(kind)
    if (origin === undefined) return []
    named.push(...contextPaths(origin, words))
    return [{ at, content: words, id: itemId, kind: "event", origin }]
  })
  const carried =
    named.length === 0
      ? shown
      : shown.map((item) => (item.kind === "event" ? { ...item, paths: named } : item))
  const rows = carried.filter((item): item is CodexTranscriptEvent => item.kind !== "note")
  return rows.length === carried.length ? rows : [{ at, items: carried, kind: "attachment-notes" }]
}

/** A reader of one session's rollout, handed each line in order from the first. */
export interface TranscriptReader {
  (raw: string, now?: number): CodexTranscriptEvent[]
  /** What the reader keeps of the last `session_meta` line it read, a new object at each such
   *  line: a reader that reads a row's line again for a history page reads that line first
   *  (`./codex-history`), so it names the row as this one did. */
  readonly meta: object | undefined
  /** Whether the next UserMessage this reader reads is the prompt that opened a turn of `codex
   *  exec resume` (`RolloutSession.execResumePrompt`). A reader that reads a row's line again for
   *  a history page is set to what this one held before that line (`./codex-history`), so it
   *  names the row as this one did. */
  execResumePrompt: boolean
}

/** What the reader of one rollout knows beyond the line it reads. */
interface RolloutSession {
  readonly deliveries: CodexDeliveries
  /** The session's source as its `session_meta` names it, once that line is read. */
  meta?: { readonly source: unknown }
  /** Whether the last `event_msg`, `response_item` or `turn_context` line read was a
   *  `thread_settings_applied` line. A line of another type leaves it as it was. */
  settingsApplied: boolean
  /**
   * Whether the next UserMessage is the prompt that opened a turn of `codex exec resume`: set at
   * a `task_started` line read directly after a `thread_settings_applied` line
   * (`settingsApplied`), and cleared by the turn's first UserMessage and at the turn's end. In
   * Codex 0.154.0 `codex exec` starts each turn with its `cwd` and `approval_policy`
   * (exec/src/lib.rs:1150,1152). Input that carries any setting is a settings update
   * (core/src/session/turn_input.rs:94-95), which Codex writes as `thread_settings_applied` as it
   * starts the turn (:169-171), before it spawns the turn's task (:279-302), in both of the
   * rollout's history modes (rollout/src/policy.rs:119). A realtime delegation's input carries no
   * setting (`TurnInputRequest::user_input`, protocol/src/turn_input.rs:81-87), so its turn opens
   * with no such line. A `thread_settings_applied` line written after `task_started`, as a
   * compaction writes one (core/src/session/mod.rs:3839-3842), opens no turn.
   */
  execResumePrompt: boolean
}

/**
 * A reader of one session's rollout, which names each row this plugin delivered from what that
 * session's own inbox kept (`deliveries`, `inboxDeliveries`), and keeps the session's source from
 * the rollout's first line, `session_meta`, and whether the running turn is one `codex exec
 * resume` opened. A reader of the same rollout and the same inbox reads the same rows live, after
 * a restart and for a history page.
 */
export function transcriptReader(deliveries: CodexDeliveries = NO_DELIVERIES): TranscriptReader {
  const session: RolloutSession = { deliveries, execResumePrompt: false, settingsApplied: false }
  const read = (raw: string, now: number = Date.now()): CodexTranscriptEvent[] =>
    lineEvents(raw, now, session)
  return Object.defineProperties(read, {
    execResumePrompt: {
      get: () => session.execResumePrompt,
      set: (value: boolean) => {
        session.execResumePrompt = value
      },
    },
    meta: { get: () => session.meta },
  }) as TranscriptReader
}

function lineEvents(raw: string, now: number, session: RolloutSession): CodexTranscriptEvent[] {
  let parsed: unknown
  try {
    parsed = JSON.parse(raw)
  } catch {
    return []
  }
  const line = record(parsed)
  const payload = record(line?.["payload"])
  if (line === undefined || payload === undefined) return []
  const at = lineTime(line, now)
  // No process-local counter or clock enters an identity, including on old, unnumbered rollouts.
  let entryId = text(payload["id"])
  const id = (): string =>
    (entryId ??=
      typeof line["ordinal"] === "number"
        ? `codex-line-${line["ordinal"]}`
        : `codex-${text(line["timestamp"]) ?? "undated"}-${createHash("sha256").update(raw).digest("hex").slice(0, 16)}`)
  const event = (origin: string, content?: string): CodexTranscriptEvent[] => [
    { at, id: id(), kind: "event", origin, ...(content === undefined ? {} : { content }) },
  ]
  const kind = text(payload["type"])
  // Whether this line comes directly after a `thread_settings_applied` line, as the `task_started`
  // of a turn `codex exec resume` opened does (`RolloutSession.execResumePrompt`).
  const afterSettings = session.settingsApplied
  if (
    line["type"] === "event_msg" ||
    line["type"] === "response_item" ||
    line["type"] === "turn_context"
  ) {
    session.settingsApplied = line["type"] === "event_msg" && kind === "thread_settings_applied"
  }
  switch (line["type"]) {
    case "session_meta":
      session.meta = { source: payload["source"] }
      return [{ kind: "paths", values: [payload["cwd"]] }]
    case "event_msg": {
      if (kind === "task_started") {
        session.execResumePrompt = afterSettings
        const turnId = text(payload["turn_id"])
        return turnId === undefined ? [] : [{ at, kind: "turn-started", turnId }]
      }
      if (kind === "task_complete" || kind === "turn_aborted") {
        session.execResumePrompt = false
        return [{ at, kind: "turn-ended", turnId: text(payload["turn_id"]) }]
      }
      if (kind === "item_completed") {
        const item = record(payload["item"])
        if (item?.["type"] !== "UserMessage") return []
        const itemId = text(item["id"]) ?? id()
        // Only a turn's first UserMessage can be the prompt `codex exec resume` opened it with.
        const execResumePrompt = session.execResumePrompt
        session.execResumePrompt = false
        const words = contentText(item["content"])
        const clientId = text(item["client_id"])
        const queued = session.deliveries.queued(words, clientId)
        if (queued !== undefined) return [queuedEvent(queued, words, item["content"], itemId, at)]
        // A person's message typed at Codex's terminal or handed to `codex queue` carries a client
        // id; Codex submits a realtime delegation with none (`TurnInputRequest::user_input`,
        // protocol/src/turn_input.rs:81-87). `codex exec` submits its prompt with none as well
        // (exec/src/lib.rs:1133-1146): in a session it started the block is its person's, and so
        // is the first UserMessage of a turn `codex exec resume` opened in any other session
        // (`RolloutSession.execResumePrompt`). A later UserMessage of that turn, steered into it,
        // keeps this rule.
        if (
          clientId === undefined &&
          !execResumePrompt &&
          session.meta !== undefined &&
          session.meta.source !== "exec" &&
          isRealtimeDelegation(words)
        ) {
          return [
            { at, content: words, id: itemId, kind: "event", origin: "Codex realtime delegation" },
          ]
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
      return event("Codex compaction", text(payload["message"]))
    case "response_item": {
      if (kind === "message") {
        const kinds = contentKinds(payload)
        const role = payload["role"]
        if (role === "developer" || role === "user") {
          return contextEvents(role, payload["content"], kinds, id(), at, session.deliveries)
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
        return event(agentOrigin(payload["author"]), contentText(payload["content"]))
      }
      if (kind === "compaction" || kind === "compaction_summary" || kind === "context_compaction") {
        return event("Codex compaction")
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
        return [
          {
            arguments: typeof args === "string" ? args : JSON.stringify(args ?? {}),
            at,
            callId,
            id: id(),
            kind: "tool-call",
            name: text(payload["name"]) ?? "tool",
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
        // A hosted call is one rollout item that holds its own outcome; a shell or search call's
        // output is an item of its own, read below.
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
        return [{ at, callId, kind: "tool-result", output }]
      }
      return []
    }
    default:
      return []
  }
}

export interface TranscriptFollower {
  stop(): void
  /** Reads what is available now, sharing any read already in progress. */
  flush(): Promise<void>
  readonly caughtUp: boolean
  /** Calls once after the initial read or stop. The returned function cancels the call. */
  onCaughtUp(callback: () => void): () => void
}

const TRANSCRIPT_POLL_MS = 500

/** Where a completed line of a transcript was read (`followTranscript`). */
export interface TranscriptLineAt {
  /** The byte of the file the line starts at. */
  readonly start: number
  /** The line's bytes, without its newline. They belong to the follower and stay as they are only
   *  for the call they are handed to. */
  readonly body: Uint8Array
  /** The file the line was read from, as its open handle named it. */
  readonly file: { readonly dev: number; readonly ino: number }
}

/**
 * Hands every line of the transcript at `path` to `onLine`, from its first line, then each line
 * Codex appends, whole lines only: a line still being written waits for its newline. A line is cut
 * at the byte of its newline and decoded alone, so `at` gives its place in the file in bytes
 * whatever characters the lines before it hold. A file that does not exist yet is waited for. A
 * file shorter than what was read is read again from its first line. Change notifications wake it
 * early; a poll covers a filesystem that sends none.
 */
export function followTranscript(
  path: string,
  onLine: (line: string, at: TranscriptLineAt) => void,
  options: {
    readonly pollMs?: number
    readonly warn?: (text: string) => void
    readonly name?: string
  } = {},
): TranscriptFollower {
  const pollMs = options.pollMs ?? TRANSCRIPT_POLL_MS
  let offset = 0
  /** The bytes read of the line no newline has ended yet, and the byte it starts at. */
  let partial: Uint8Array[] = []
  let lineStart = 0
  let stopped = false
  let reading: Promise<void> | undefined
  let again = false
  let watcher: FSWatcher | undefined
  let caughtUp = false
  const catchUpCallbacks = new Set<() => void>()
  const decoder = new TextDecoder()
  const finishCatchUp = (): void => {
    if (caughtUp) return
    caughtUp = true
    for (const callback of catchUpCallbacks) {
      catchUpCallbacks.delete(callback)
      callback()
    }
  }

  const read = async (): Promise<void> => {
    if (stopped) return
    try {
      do {
        again = false
        let handle: Awaited<ReturnType<typeof open>> | undefined
        try {
          handle = await open(path, "r")
        } catch {
          return
        }
        try {
          const file = await handle.stat()
          const { size } = file
          if (size < offset) {
            offset = 0
            partial = []
            lineStart = 0
          }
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
              if (line.trim() !== "" && !stopped) onLine(line, { body, file, start })
            }
            if (from < chunk.length) partial.push(chunk.subarray(from))
          }
          finishCatchUp()
        } finally {
          await handle.close()
        }
        if (watcher === undefined && !stopped) {
          try {
            watcher = watch(path, () => void flush())
            watcher.on("error", () => undefined)
          } catch {
            // No change notifications here: the poll below reads the file anyway.
          }
        }
      } while (again && !stopped)
    } catch (error) {
      options.warn?.(
        `could not read the ${options.name ?? "Codex"} transcript ${path}: ${String(error)}`,
      )
    } finally {
      reading = undefined
    }
  }

  const flush = (): Promise<void> => {
    if (reading === undefined) reading = read()
    else again = true
    return reading
  }
  const timer = setInterval(() => void flush(), pollMs)
  timer.unref?.()
  void flush()
  return {
    get caughtUp() {
      return caughtUp
    },
    onCaughtUp: (callback) => {
      if (caughtUp) {
        callback()
        return () => undefined
      }
      catchUpCallbacks.add(callback)
      return () => {
        catchUpCallbacks.delete(callback)
      }
    },
    flush,
    stop: () => {
      stopped = true
      clearInterval(timer)
      watcher?.close()
      finishCatchUp()
    },
  }
}

const TURN_CWD_CHUNK_BYTES = 256 * 1024
/** The longest line `latestTurnCwd` keeps whole; a `turn_context` line is a few kilobytes. */
const TURN_CWD_LINE_MAX_BYTES = 1024 * 1024

/**
 * The directory the session's newest turn ran in, from the last `turn_context` line of its
 * transcript (`payload.cwd`, which Codex writes at every turn, measured on 0.154.0): where a
 * `/cd` moved the session, and not the directory `SessionStart` named. It reads the file back
 * from its end a chunk at a time until it meets such a line, so a long turn costs only the reads
 * it takes to pass it. Undefined when the file cannot be read or holds no such line.
 */
export async function latestTurnCwd(transcriptPath: string | null): Promise<string | undefined> {
  if (transcriptPath === null) return undefined
  let handle: Awaited<ReturnType<typeof open>> | undefined
  try {
    handle = await open(transcriptPath, "r")
    let end = (await handle.stat()).size
    // The bytes after the earliest newline read so far: the start of a line a later chunk completes.
    let carry = Buffer.alloc(0)
    // Set once that line has grown past `TURN_CWD_LINE_MAX_BYTES`: no `turn_context` is that long,
    // so the rest of it is skipped rather than copied at every chunk.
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

/**
 * The transcript of thread `threadId` under the Codex home `home`: Codex writes each session to
 * `sessions/<yyyy>/<mm>/<dd>/rollout-<time>-<thread id>.jsonl` (measured on 0.154.0). The newest
 * such file when there are several; null when there is none or the id is not a thread id's shape.
 * A found path is kept for the life of the process, since the scan reads the whole tree.
 */
const foundTranscripts = new Map<string, string>()
const missedTranscripts = new Map<string, number>()
/** How long a thread `findTranscript` found no transcript for is not looked for again. */
const TRANSCRIPT_MISS_MS = 30_000

export async function findTranscript(home: string, threadId: string): Promise<string | null> {
  if (!threadIdShape(threadId)) return null
  const key = `${home}\0${threadId}`
  const known = foundTranscripts.get(key)
  if (known !== undefined) return known
  // A thread with no transcript (a fork's) is looked for again only after a while, not at every
  // call, since the scan reads the whole tree.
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
  // A thread's transcript keeps its path, so a found one is not searched for again.
  if (newest !== undefined) foundTranscripts.set(key, newest)
  else missedTranscripts.set(key, Date.now())
  return newest ?? null
}
