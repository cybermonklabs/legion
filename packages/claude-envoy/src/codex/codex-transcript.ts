import { createHash } from "node:crypto"
import { type FSWatcher, type Stats, watch } from "node:fs"
import { type FileHandle, open } from "node:fs/promises"
import { join } from "node:path"
import {
  type AgentStreamDeliveredMessage,
  agentStreamCardOrigin,
  PICTURE_PLACEHOLDER,
} from "@legion/contracts"
import { agentStreamCard } from "@legion/pi-shared/agent-stream"
import type { LineAt } from "../file-lines"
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

/**
 * What a Codex session's transcript says, one line at a time.
 *
 * Codex appends each session to one JSON-lines file as it runs (`<Codex home>/sessions/<date>/
 * rollout-<time>-<session id>.jsonl`; every hook is handed its path as `transcript_path`). Each
 * line is `{timestamp, ordinal?, type, payload}`. Model-facing response items, inter-agent
 * messages and compaction summaries become conversation rows, including runtime instructions
 * and hook deliveries. A row this plugin delivered is named from what its inbox kept of the
 * delivery (`CodexDeliveries`, `./codex-inbox`), never from its words: a hook context's messages,
 * and a line it queued, an Envoy card's or a person's Dispatch message, where a person's Send that
 * came as a card is theirs, tagged with the Send its delivery named. A completed UserMessage no
 * delivery names is the person's own, with all of its words, except two. A line with a version-7
 * client id is a queued one: written while this plugin followed the session, it is a person's
 * hand-run `codex queue`, since the plugin records each line it queues; written at any other time,
 * its whole event shows under `QUEUED_SENDER_NOT_RECORDED`. And a whole realtime delegation block
 * with no client id: Codex submits its own delegation with no client id, and an app-server client,
 * such as `codex exec`, submits its input with none too; nothing in the rollout tells the two
 * apart. So that block is drawn whole as an event under `NO_RECORDED_SENDER`
 * (`isRealtimeDelegation`). Codex's own note for a local picture or sound it could not attach is
 * an item of the person's message, which that UserMessage tells apart (`attachmentNote`). A call
 * Codex ran is its tool call, the record Codex completes for it (`item_completed`: a command, a
 * file change, an image view, a subagent call, an MCP or a client's tool call, a web search, a
 * picture's generation, a sleep, a multi-agent V2 tool's subagent activity; `./codex-tool-items`)
 * and its output; a code-mode script's nested calls have only that record, and a hosted call's
 * record comes before the call. An output Codex writes with no call, such as the thread goal's
 * objective, shows as Codex's own. Turn boundaries and settings update session state; a turn that
 * failed, or that Codex stopped for any reason but a person's interrupt, also shows why, as Codex's
 * own row just before its end (`turnError`). Bookkeeping and the system prompt never become rows.
 * Unknown response kinds are ignored. Measured on Codex CLI 0.154.0 and 0.171.0.
 */
export type CodexTranscriptEvent =
  | { readonly kind: "turn-started"; readonly turnId: string; readonly at: number }
  | {
      readonly kind: "turn-ended"
      readonly turnId: string | undefined
      readonly at: number
      /** The turn was stopped (`turn_aborted`) rather than completed. */
      readonly aborted?: true
      /** Why the turn failed, where Codex reads its end as its agent erring: the error a turn
       *  completed with, or the reason it was stopped for (`turnFailure`). */
      readonly failure?: string
    }
  | { readonly kind: "paths"; readonly values: readonly unknown[] }
  | {
      /** The rollout keeps the record of every call Codex completes (`history_mode` `paginated`,
       *  rollout/src/policy.rs:238-286 at rust-v0.171.0), so a command with no such record yet
       *  still runs; a legacy rollout keeps no command's record. */
      readonly kind: "history"
      readonly paginated: boolean
    }
  /** The nickname Codex gave the subagent whose rollout this is (`session_meta`
   *  `agent_nickname`). */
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
      /** The Envoy card this row's Dispatch message arrived as: who wrote the message, and the
       *  card's notes on it, each a part of its own after `text`, the body
       *  (`AgentStreamDeliveredMessage`). Absent on a row the session took as its own turn. */
      readonly card?: Pick<AgentStreamDeliveredMessage, "notes" | "sender">
      /** The take the session records at this row: a message this plugin queued is taken where
       *  the rollout holds the row Codex wrote for it (`CodexQueuedDelivery.take`). */
      readonly take?: TakenMessage
      /** A completed UserMessage's own text items, in its order; absent on a row the hook
       *  delivered. */
      readonly texts?: readonly string[]
      /** A completed UserMessage's local pictures and sounds; absent on a row the hook
       *  delivered. */
      readonly attachments?: readonly CodexLocalAttachment[]
      /** A completed UserMessage's pictures given inline. */
      readonly images?: readonly CodexImage[]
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
      /** The take the session records at this row, as a person's row's `take` is. */
      readonly take?: TakenMessage
      /** What kind of row the runtime records: a compaction, which the view draws as a divider. */
      readonly eventKind?: "compaction"
      /** For a subagent's notice to its parent, the subagent as its JSON body names it
       *  (`agent_path`, `notifiedAgentPath`). */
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
      /** The namespace Codex names the tool in, where it names one: `mcp__<server>` for an MCP
       *  server's tool, a client's own for its tools (`codex_tui`), `multi_agent_v1` for the
       *  multi-agent tools a `tool_search` brings in. */
      readonly namespace?: string
      readonly arguments: string
      /** The call's record says the Responses API encrypted none of its arguments: its
       *  `encrypted_function_args` is an empty list (protocol/src/models.rs:1236-1238 at
       *  rust-v0.171.0). */
      readonly plaintextArguments?: true
      readonly at: number
    }
  | {
      readonly kind: "tool-result"
      readonly callId: string
      readonly output: string
      readonly at: number
      /** The output's own id, which names its row where no call of the session's names its
       *  `callId`. */
      readonly id?: string
      /** The pictures the output holds inline. */
      readonly images?: readonly CodexImage[]
    }
  | {
      /** The record Codex completed for a call (`item_completed`), by its id: the call's
       *  `call_id` for a call of the model's own, a new id for a code-mode script's nested call. */
      readonly kind: "tool-item"
      readonly id: string
      readonly item: CodexToolItem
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

/** A tool call's output as text: Codex writes a string, or a list of content parts. A result
 *  reads each picture it lists (`images`) as the line every publisher writes in a picture's place,
 *  so that a viewer that drops one such line for each picture it lists shows as many of them as
 *  the tool wrote itself. */
function outputText(output: unknown, images?: readonly CodexImage[]): string {
  if (typeof output === "string") return output
  const pictures = images === undefined ? undefined : new Set(images.map((image) => image.part))
  const asRecord = record(output)
  if (asRecord !== undefined) return contentText(asRecord["content"] ?? asRecord["body"], pictures)
  return contentText(output, pictures)
}

/** The time the reader gives a line that holds no timestamp of its own: the epoch, so its row
 *  takes the place just after the row before it (`at`, `./codex-agent-stream`) in every process
 *  that reads the rollout, and never the clock of the one that read it. */
const UNDATED_LINE_AT = 0

function lineTime(line: Json): number {
  const stamp = text(line["timestamp"])
  const parsed = stamp === undefined ? Number.NaN : Date.parse(stamp)
  return Number.isFinite(parsed) ? parsed : UNDATED_LINE_AT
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

/** The tags Codex writes a subagent's notice to its parent between, around a JSON body of the
 *  subagent's `agent_path` and its `status` (core/src/context/subagent_notification.rs:37-47 at
 *  rust-v0.171.0). */
const SUBAGENT_NOTIFICATION_OPEN = "<subagent_notification>"
const SUBAGENT_NOTIFICATION_CLOSE = "</subagent_notification>"

/** The subagent a notice of Codex's to its parent names: its place in the tree of agents where it
 *  has one, else its thread id (`child_reference`, core/src/agent/control/spawn.rs:1038-1048 at
 *  rust-v0.171.0). Undefined for words that hold no such notice. */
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

/** Whether `words` are one whole `RealtimeDelegation` block
 *  (core/src/context/realtime_delegation.rs), the words Codex 0.154.0 submits as typed input for
 *  a realtime conversation's handoff to the agent (core/src/session/turn_input.rs
 *  `route_realtime_text_input`). The words are a shape, not a sender: a person can type them, and
 *  an app-server client can submit them. */
function isRealtimeDelegation(words: string): boolean {
  const trimmed = words.trim()
  return trimmed.startsWith("<realtime_delegation>") && trimmed.endsWith("</realtime_delegation>")
}

/** The source heading of a UserMessage that is one whole realtime delegation block
 *  (`isRealtimeDelegation`) with no client id and no delivery of this plugin's. Codex submits its
 *  own delegation with no client id (`TurnInputRequest::user_input`,
 *  protocol/src/turn_input.rs:81-87), and `codex exec` submits its prompt with none as well
 *  (exec/src/lib.rs:1133-1146). Neither the session's source, nor the lines around the message,
 *  nor its words tell the two apart, so the row says that no sender was recorded. */
const NO_RECORDED_SENDER = "sender not recorded: a realtime delegation or an app-server input"

/** The source heading of a UserMessage with a version-7 client id, a queued line, that no record
 *  names: written while this plugin did not follow the session, an older plugin, or one whose
 *  records are gone, may have queued it for a person, another session, Dispatch or a notice, or a
 *  person may have run `codex queue`; under a client id this plugin's record names with other
 *  words, a program in the session queued it under an id it reused. */
const QUEUED_SENDER_NOT_RECORDED =
  "sender not recorded: a person, another session, Dispatch or a notice"

/** The source heading of a hook context no record of this plugin's names: Codex writes every
 *  hook's context so, and one of this plugin's hooks may have carried messages in it. */
const HOOK_SENDERS_NOT_RECORDED =
  "senders not recorded: a hook, a person, another session, Dispatch or a notice"

/** The source heading of a developer item that no record names on a rollout whose items carry no
 *  kind, which may be Codex's instructions or a hook's context. */
const DEVELOPER_SENDERS_NOT_RECORDED =
  "senders not recorded: Codex, a hook, a person, another session, Dispatch or a notice"

/** The source heading of a context of this plugin's own SessionStart hooks. */
const PLUGIN_HOOK = "Codex hook"

/** The source heading of the error a turn's end shows (`turnError`): Codex's own, whose terminal
 *  draws a failed turn's error in the turn's place, live and in a resumed session
 *  (tui/src/chatwidget/protocol.rs:529-562, turn_runtime.rs:413-416 at rust-v0.171.0). */
const TURN_ERROR = "Codex"

/** The source heading of Codex's record of a goal change from its user-facing goal API
 *  (`thread/goal/set` with origin User, as Codex's `/goal` sends it), which Codex records under
 *  its own kind and never for a goal the model or a tool created
 *  (core/src/context/user_goal.rs:1-24 at rust-v0.171.0). */
const PERSON_GOAL = "A person's Codex goal"
const isPersonGoal = (kind: string | undefined): boolean =>
  kind === "user.goal" || kind === "user.goal.omitted"
const PERSON_GOAL_OPEN = '<codex_internal_context source="user_goal">'
const PERSON_GOAL_CLOSE = "</codex_internal_context>"

/** The words of a goal change inside the tags Codex wraps them in: Codex's own sentence naming
 *  the objective or the status (core/src/context/user_goal.rs:92-118 at rust-v0.171.0). */
function personGoalWords(words: string): string {
  const trimmed = words.trim()
  return trimmed.startsWith(PERSON_GOAL_OPEN) && trimmed.endsWith(PERSON_GOAL_CLOSE)
    ? trimmed.slice(PERSON_GOAL_OPEN.length, -PERSON_GOAL_CLOSE.length).trim()
    : trimmed
}

/** The sentences that say a `model.instructions` item replaces or removes the base instructions
 *  (core/src/context/model_instructions.rs:8-11 at rust-v0.171.0). */
const BASE_INSTRUCTIONS_CHANGED = [
  "The following instructions replace the previous base instructions:",
  "The previous base instructions no longer apply. No replacement base instructions are active.",
]
const CURRENT_MODEL = "The current model is "
const MODEL_INSTRUCTIONS_TAG = "<model_instructions>"

/** Codex's record of a change of model or of base instructions (`model.instructions`), whose first
 *  line names the model (core/src/context/model_instructions.rs:39-41, in the body at :37-53, at
 *  rust-v0.171.0). The model shows; replacement instructions are a prompt, so they show only as a
 *  change, as `model_switch.instructions` does (`holdsPrompt`). Codex writes the tag only under
 *  this kind (since rust-v0.164.0), so a kindless item that opens with it is another sender's. */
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

/** The names of the tools an `additional_tools` item declares, each namespace's own tools in its
 *  place (protocol/src/models.rs:1141-1150 at rust-v0.171.0); a declaration's description and
 *  schema are not a sender's words, so they stay out. */
function declaredToolNames(tools: unknown): string[] {
  if (!Array.isArray(tools)) return []
  return tools.flatMap((tool) => {
    const declared = record(tool)
    if (Array.isArray(declared?.["tools"])) return declaredToolNames(declared["tools"])
    const name = text(declared?.["name"])
    return name === undefined ? [] : [name]
  })
}

/** An Envoy message this plugin delivered as `words`, `renderInbound`'s text, as its row: what the
 *  live view shows of the card (`agentStreamCard`, which every host shares), its sender and the
 *  words of a sender, else the card whole; or, where the words read as no card, the words under
 *  Envoy; then `ending`, the line a text this plugin queued cut ends with (`queuedEvent`). */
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

/** A Dispatch message a card delivers, as its row's tag, body and card: where its delivery named
 *  the message (`CodexInboxItem.cardDispatchMessageId`) and the card holds the message's words
 *  (`agentStreamCard`'s `message`), under the author the card recorded at delivery. */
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

/** The row of a message this plugin delivered as `words` for `delivery`: a person's Dispatch
 *  message theirs, with all of its words and its tag; a card that delivers a Dispatch message that
 *  message's row, tagged with it, in its words and under its author (`cardSend`); the rest of a
 *  SessionStart context the plugin's hook's; else an Envoy message Envoy's. `ending` follows the
 *  words. */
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

/** The UserMessage `words`, of the input `content`, that this plugin queued as `queued` says
 *  (`deliveredRow`), with the take `queued` holds. A text `fitArgument` cut (it cuts every queued
 *  text past its bound) shows the start Codex got, read as a card where it reads as one, then the
 *  line naming the file that holds all of it, a local path of this plugin's, hidden. A card that
 *  delivers a Dispatch message is read from that file instead where the file still holds the
 *  whole card, so its body is the stored body: the inbox's record of this very line names the
 *  file, so the path is this plugin's own. A line an earlier release queued, whose record says
 *  nothing of a cut, shows its file hidden only where the plugin's spill confirms it
 *  (`CodexDeliveries.spilled`). */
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

/** The rows of a hook context whose messages the inbox kept (`CodexDeliveries.context`), each in
 *  its place (`deliveredRow`). None carries a take: the hook records its own once Codex has its
 *  context. */
function hookEvents(
  items: readonly CodexInboxItem[],
  id: string,
  at: number,
): CodexTranscriptEvent[] {
  return items.map((item, index) => deliveredRow(item, item.content, `${id}:${index}`, at))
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

/** A completed UserMessage's own texts, local files and inline pictures: its `content` is the
 *  person's input, each item tagged by its `type` (protocol/src/items.rs:80-86,
 *  protocol/src/user_input.rs:11-55). */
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
 *    context. A goal change from Codex's goal API (`user.goal`) has no UserMessage, so it shows
 *    in its place under `PERSON_GOAL`.
 *  - An item that holds a prompt shows only its heading, and a change of model or of base
 *    instructions shows the model's name alone (`modelInstructionsRow`).
 *  - A developer item is a hook's context or Codex instructions, except the marker of an
 *    interrupted turn, which is named by its kind as its user item is. A hook's context that the
 *    session's inbox handed Codex, named by the record bound to the line's byte `start`, shows
 *    each message the inbox kept of it (`hookEvents`), and one of the plugin's SessionStart hooks
 *    shows whole as that hook's. A hook's context no record names shows whole under
 *    `HOOK_SENDERS_NOT_RECORDED`, and, on a rollout whose items carry no kind, any developer item
 *    no record names under `DEVELOPER_SENDERS_NOT_RECORDED`. A user item is named by its kind, or,
 *    where Codex wrote none or `unknown` (a hook prompt in 0.154.0), by Codex's own text matchers.
 *    Every row of a message carries the local paths its permissions item (`permissionsPaths`) and
 *    its environment and AGENTS.md items (`contextPaths`) name.
 *  A message of one item keeps the message's id; a bundle's item is `<id>:<its place>`. */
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
    // A goal change is the one user item no UserMessage repeats, so it shows here.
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
    if (role === "developer" && kind === "model.instructions") {
      return [modelInstructionsRow(words, itemId, at)]
    }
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
      // The hook's context goes in under its own kind, and under none on an older rollout.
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

/**
 * A reader of one session's rollout, which names each row this plugin delivered from what that
 * session's own inbox kept (`deliveries`, `inboxDeliveries`). It reads each line alone, with the
 * byte of the rollout it starts at, to which each record of a delivery is bound
 * (`CodexDeliveries`), so a reader of the same deliveries reads the same rows from a line live,
 * after a restart and for a history page. A line read with no byte names no delivery.
 *
 * A subagent forked from its parent's history keeps a copy of that history after its own
 * `session_meta`, which names the first ordinal of its own (`subagent_history_start_ordinal`,
 * protocol/src/protocol.rs:3589-3594 at rust-v0.171.0): the reader reads no line before that one
 * as the subagent's, as Codex projects none of them into the subagent's turns.
 */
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

/** Why the turn a `task_complete` or `turn_aborted` event ends failed, where Codex reads that end
 *  as its agent erring (core/src/agent/status.rs:9-19 at rust-v0.171.0): the error a turn
 *  completed with, and a turn stopped for a reason other than an interrupt or its budget
 *  (`replaced`, `review_ended`; protocol/src/protocol.rs:4713-4720), with its error's words where
 *  it holds one, else that reason. */
function turnFailure(kind: "task_complete" | "turn_aborted", payload: Json): string | undefined {
  const error = text(record(payload["error"])?.["message"])
  if (kind === "task_complete") return error
  const reason = text(payload["reason"])
  return reason === undefined || reason === "interrupted" || reason === "budget_limited"
    ? undefined
    : (error ?? reason)
}

/** The words Codex's terminal shows for a turn stopped at its budget
 *  (tui/src/chatwidget/input_restore.rs:469-472 at rust-v0.171.0), which it draws as a red line
 *  after `■ ` and nothing else (tui/src/history_cell/notices.rs:363-368). */
const BUDGET_STOP = "Goal budget reached - the turn was stopped."

/** The words of Codex's own row that a `task_complete` or `turn_aborted` event draws before the
 *  turn's end, where Codex's terminal draws an error line for that end: the error a turn
 *  completed with (tui/src/chatwidget/protocol.rs:529-562 at rust-v0.171.0), and for a turn
 *  stopped for any reason but a person's interrupt its error's words where it holds one, else for
 *  a budget stop the words the terminal shows for it (`BUDGET_STOP`) and for another stop its
 *  reason. Codex's terminal shows `replaced` and `review_ended` as an interrupt only because its
 *  app server reads every stop as one (app-server-protocol/src/protocol/
 *  thread_history_projection.rs:51-67), while the record names the reason and Codex's agent
 *  status reads it as an error (core/src/agent/status.rs:13-19). */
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
  // No process-local counter or clock enters an identity, including on old, unnumbered rollouts.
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
      // A legacy rollout keeps a multi-agent V2 tool's activity as an event of its own
      // (rollout/src/policy.rs:157-159 at rust-v0.171.0).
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
        const failure = turnFailure(kind, payload)
        const words = turnError(kind, payload)
        const end: CodexTranscriptEvent = {
          at,
          kind: "turn-ended",
          turnId,
          ...(kind === "turn_aborted" && { aborted: true }),
          ...(failure !== undefined && { failure }),
        }
        // The rollout keeps a turn's error only here: Codex's live `error` event never enters it
        // (rollout/src/policy.rs:161-162 at rust-v0.171.0). Drawn before the end, the row stands
        // inside the turn that end closes.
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
        // A queued line carries a version-7 client id, which no delivery of this plugin's names
        // here: one whose id this plugin's record names with other words, or names for an earlier
        // line, a client reused; else, written while the plugin followed the session, which
        // queues only lines it records, a person ran `codex queue`; written at any other time, its
        // sender is unknown. The file a line names as holding the whole of its text is hidden only
        // where it is the plugin's.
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
        // A person's message typed at Codex's terminal carries a client id too. A whole realtime
        // delegation block with none has no recorded sender (`NO_RECORDED_SENDER`), in any
        // session; every other message, `codex exec`'s prompt among them, is the person's.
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
          return event(agentOrigin(payload["author"]), words)
        }
        return [{ at, id: id(), kind: "assistant", text: words }]
      }
      if (kind === "agent_message") {
        return event(agentOrigin(payload["author"]), contentText(payload["content"]))
      }
      // An encrypted compaction keeps no words a person can read: it is a divider alone.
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
        if (callId === undefined) {
          // An output with no call: the thread goal's objective (`goal_objective`), else Codex's
          // own. Every other name is a key a client chose for its added context
          // (context-fragments/src/additional_context.rs:34-45 at rust-v0.171.0), and names no
          // sender.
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

export interface TranscriptFollower {
  stop(): void
  /** Reads through a size snapshot taken after this call, even when another read is in flight.
   *  A file not yet at its path waits for a later poll; one that left its path after a read is
   *  read on through the handle opened then. Stop releases pending reads without reading more. */
  read(signal?: AbortSignal): Promise<void>
  /** Runs `use` with the file the follower reads now, the one at the path or the one that left
   *  it, and answers what `use` answers, or undefined while the follower holds no file. The file
   *  stays open until `use` settles, whatever the follower does meanwhile. */
  withFile<T>(use: (file: FileHandle) => Promise<T>): Promise<T | undefined>
}

const TRANSCRIPT_POLL_MS = 500

/** Where a completed line of a transcript was read (`followTranscript`). Its bytes belong to the
 *  follower and stay as they are only for the call they are handed to. */
export interface TranscriptLineAt extends LineAt {
  /** The file the line was read from, as its open handle named it. */
  readonly file: { readonly dev: number; readonly ino: number }
}

/** Where a follower stands in a file it read: the file, the byte after the last line it handed
 *  to `onLine`, and that line's bytes (`TranscriptFileFollower.place`). */
export interface TranscriptPlace {
  readonly file: { readonly dev: number; readonly ino: number }
  readonly next: number
  readonly line: Uint8Array
}

/** A follower of one transcript file at its path (`followTranscript`). */
export interface TranscriptFileFollower extends TranscriptFollower {
  /** Where it stands in the file it holds, once it has handed a line on; a follower started
   *  from that place (`from`) reads on after the lines handed on. */
  place(): TranscriptPlace | undefined
}

/**
 * Hands every line of the transcript at `path` to `onLine`, from its first line, then each line
 * Codex appends, whole lines only: a line still being written waits for its newline. A line is cut
 * at the byte of its newline and decoded alone, so `at` gives its place in the file in bytes
 * whatever characters the lines before it hold. A file that does not exist yet is waited for. A
 * file that leaves its path is read on through the handle last opened there: Codex appends to the
 * rollout it opened, which can be moved away while the session runs. When another file takes the
 * path's place, the file held is first read to its end, and the new file is then read on from
 * after its first line that holds exactly the last line handed to `onLine`, or from its first line
 * where none does: Codex's rollout recorder reopens the path to append after a write fails, which
 * makes a file of new lines alone there (rollout/src/recorder.rs:1843-1904, :1740-1760 at
 * rust-v0.171.0), and puts a whole copy back at the path when it appends to a rollout it
 * compressed (rollout/src/compression.rs:115-180). So a copy put back at the path is read on
 * after the lines already handed over only when it holds the last of them; one taken before that
 * line was written is read whole again. Codex numbers each line of a paginated rollout, the
 * default for a new session (`ordinal`), and dates every line to the millisecond in any rollout,
 * so the last line is not expected twice in one file. A file shorter than what was read is read
 * again from its first line. A follower started from where an earlier one stood (`from`) reads
 * that file on from the byte after the last line handed on, and any other file at the path as it
 * would read one that took the path's place. Change notifications wake it early; a poll covers a
 * filesystem that sends none.
 */
export function followTranscript(
  path: string,
  onLine: (line: string, at: TranscriptLineAt) => void,
  options: {
    readonly pollMs?: number
    readonly warn?: (text: string) => void
    readonly name?: string
    readonly from?: TranscriptPlace
  } = {},
): TranscriptFileFollower {
  const pollMs = options.pollMs ?? TRANSCRIPT_POLL_MS
  let offset = 0
  /** The bytes read of the line no newline has ended yet, and the byte it starts at. */
  let partial: Uint8Array[] = []
  let lineStart = 0
  let stopped = false
  let reading = false
  let again = false
  /** The file last opened at `path`, held until another is opened there or the follower stops. */
  let opened: HeldFile | undefined
  /** The last line handed to `onLine`, which a file that takes the path's place is searched for. */
  let lastLine: Uint8Array | undefined = options.from?.line
  /** Where an earlier follower stood, until a file at the path is first opened. */
  let resumed = options.from
  const release = (): void => {
    letGo(opened)
    opened = undefined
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

  /** Hands `onLine` each whole line of `handle` after `offset`, through the size `file` gives. */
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
    // A view of a read's buffer keeps all of it, up to 1 MiB, for as long as it is the last line.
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
        // A request made after this pass starts needs another pass: this one's size snapshot
        // may already be stale, even while its lines are still being awaited.
        const through = requested
        const fresh = await open(path, "r").catch(() => undefined)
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
                resumed !== undefined &&
                resumed.file.dev === found.dev &&
                resumed.file.ino === found.ino
                  ? resumed.next
                  : lastLine === undefined
                    ? 0
                    : await afterLine(fresh, found.size, lastLine)
              resumed = undefined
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
        finishRead(through)
        if (watcher === undefined && !stopped) {
          try {
            watcher = watch(path, () => void read())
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
      reading = false
      if (stopped) release()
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
    place: () =>
      opened === undefined || lastLine === undefined
        ? undefined
        : { file: { dev: opened.dev, ino: opened.ino }, line: lastLine, next: lineStart },
    stop: () => {
      stopped = true
      clearInterval(timer)
      watcher?.close()
      if (!reading) release()
      finishRead(requested)
    },
  }
}

/** A file a transcript follower opened: one hold while the follower reads it and one for each
 *  `withFile` call that uses it, closed when the last hold is let go. */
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

/** Runs `use` with the file at `path`, opened for it alone, and answers what `use` answers, or
 *  undefined where the file cannot be opened. */
export async function withOpenedFile<T>(
  path: string,
  use: (file: FileHandle) => Promise<T>,
): Promise<T | undefined> {
  let file: FileHandle
  try {
    file = await open(path, "r")
  } catch {
    return undefined
  }
  try {
    return await use(file)
  } finally {
    await file.close().catch(() => undefined)
  }
}

/** All of `file` as it is now, read by position, so a follower that reads the same handle
 *  (`TranscriptFollower.withFile`) reads on from where it was. */
export async function fileBody(file: FileHandle): Promise<Uint8Array> {
  const { size } = await file.stat()
  const body = Buffer.allocUnsafe(size)
  let used = 0
  while (used < size) {
    const { bytesRead } = await file.read(body, used, size - used, used)
    if (bytesRead === 0) break
    used += bytesRead
  }
  return body.subarray(0, used)
}

/** The byte after the newline of the first line in the first `size` bytes of `handle` that holds
 *  exactly `line`, or 0 where none does. */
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
