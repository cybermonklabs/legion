/**
 * Claude Code's session, as the Agents page's live view reads it (INFRA-1026).
 *
 * The mod (`../hooks/mod.ts`) sends what happens in the session over the link's socket as
 * `ModEvent`s; this turns each one into a call on the `AgentStreamPublisher` every Legion host
 * shares (`@legion/pi-shared/agent-stream`), and builds the two frames that describe the session
 * rather than its conversation: its model and thinking level, and its slash commands.
 *
 * A step's snapshots share its identity and first timestamp. Older mods have no stamp, so
 * their messages receive increasing timestamps from the receiver's clock.
 * Native response rows carry the step identity in the transcript reader's host-local index.
 *
 * Nothing here opens a socket or knows about NATS: a subject is a string its caller passes in.
 */
import {
  AGENT_STREAM_LIMITS,
  type AgentStreamCommand,
  type AgentStreamDeliveredMessage,
  type AgentStreamToolResultView,
  agentStreamCardOrigin,
  capAgentStreamText,
  isTypableCommandName,
  PICTURE_PLACEHOLDER,
} from "@legion/contracts"
import {
  type AgentStreamEvent,
  type AgentStreamHostImage,
  type AgentStreamSettingsState,
  agentStreamCard,
  modelReference,
} from "@legion/pi-shared/agent-stream"
import {
  MOD_PLUGIN_NAME,
  MOD_PLUGIN_PROMPT_FRAME,
  type ModAppendMessage,
  type ModAppendOrigin,
  type ModCommandInfo,
  type ModConfigRow,
  type ModContentBlock,
  type ModEffort,
  type ModEvent,
} from "../hooks/mod-protocol"
import {
  claudeBashCommandLine,
  claudeBashOutput,
  claudeCommandOutput,
  claudeEchoedCommandLine,
  claudeMidTurnMessage,
  claudePictureNotes,
  claudeRowText,
  isCommandBookkeeping,
} from "./claude-rows"
import {
  deliveredTaskNotification,
  TASK_NOTIFICATION_ORIGIN,
  taskNotificationEvent,
} from "./claude-task-notifications"
import { claudeImages } from "./claude-tool-kinds"
import { isPrivateAttachment, isSupplementalAttachment } from "./claude-transcript-events"
import { isPaneInput, type PaneRowSender, paneCardText } from "./legion-inbox"

/** The provider every model of Claude Code's is named under, so a frame carries the same
 *  `provider/id` reference an Oh My Pi session's does (`anthropic/claude-sonnet-5`). */
export const CLAUDE_PROVIDER = "anthropic"

/**
 * What a reasoning part says when the model's thinking arrived with no text.
 *
 * Claude Code sends the thinking block's signature and no words unless the session asked for
 * summarized thinking, so publishing the block as it stands would show the viewer an empty
 * reasoning box. Measured on 2.1.310: every `thinking` block of a plain session carries
 * `"thinking": ""`, and a session started with `--thinking-display summarized` carries the
 * summary. A terminal session turns the summaries on with the `showThinkingSummaries` setting; a
 * Legion pane gets them from the launch flag the daemon passes, which no reader of this view can
 * change, so the setting is what the sentence names.
 *
 * One sentence, published once per step however many empty blocks the step holds: a browser test
 * and the Dispatch documentation both quote it.
 */
export const CLAUDE_THINKING_HIDDEN =
  "Claude Code hides what the model thought here: it sends the thinking text only when the terminal session turns on the showThinkingSummaries setting."

/**
 * The effort levels `/effort` offers, in the order Claude Code lists them (`ModEffort`). Claude
 * Code reports a request's effort only on its `turn.step`, so this list is what a viewer can pick
 * from and the step's own `effort` is which one is in force.
 */
export const CLAUDE_EFFORT_LEVELS = [
  "low",
  "medium",
  "high",
  "xhigh",
  "max",
] as const satisfies readonly ModEffort[]

/** One content part as the publisher reads one (`conversationParts` in
 *  `@legion/pi-shared/agent-stream`): a `text`, a `thinking`, a `toolCall`, or any other `type`,
 *  which the publisher renders as the literal `[<type>]`. */
export interface ClaudeStreamPart {
  readonly type: string
  readonly text?: string
  readonly thinking?: string
  readonly id?: string
  readonly name?: string
  readonly arguments?: unknown
  /** On a call read from the transcript row that holds its `tool_use` block, the call's start
   *  (`claudeCallStart`). */
  readonly startedAt?: number
}

/** One message as the publisher reads one (`readMessage`): `role` and `timestamp` are what it
 *  needs to keep the message at all, and the rest is what each role carries. */
export interface ClaudeStreamMessage {
  readonly role: "assistant" | "user" | "toolResult"
  /** Undefined where the row has no time (`AgentStreamEvent`'s `timestamp`). */
  readonly timestamp: number | undefined
  readonly streamId?: string
  readonly content: string | readonly ClaudeStreamPart[]
  readonly provider?: string
  readonly model?: string
  readonly tag?: string
  /** The Dispatch message a card this row is delivered, whole (`AgentStreamMessage.sender`); the
   *  row's content is then empty. */
  readonly delivered?: AgentStreamDeliveredMessage
  readonly toolCallId?: string
  readonly toolName?: string
  readonly isError?: boolean
  /** On a tool result read from the transcript, what only its row's record says
   *  (`claudeResultView`); a live result's comes from the session's records instead. */
  readonly resultView?: AgentStreamToolResultView
  /** The images the row holds, by where their bytes are, never the bytes (`claudeImages`). */
  readonly images?: readonly AgentStreamHostImage[]
}

export type StreamInput = ClaudeStreamMessage | AgentStreamEvent

/** The stream id of the assistant message one `turn.step` is, by the step's id
 *  (`<turnId>:<index>`, the `stepId` a row identity keeps). The live view and the transcript
 *  reader (`./claude-transcript`) take each user and assistant message id from these builders: a
 *  history page or a restore that gave a message another id than the live view gave it would draw
 *  it twice. An event keeps its row's own id, which the shared stream contract prefixes. */
export function claudeStepStreamId(stepId: string): string {
  return `a:${stepId}`
}

/** The stream id of an API response the transcript holds that no step identity names, such as
 *  one written before this process watched the session (`claudeStepStreamId`). */
export function claudeResponseStreamId(messageId: string): string {
  return `a:native:${messageId}`
}

/** The stream id of a row of the conversation, by its role and its own uuid
 *  (`claudeStepStreamId`). */
export function claudeRowStreamId(role: "assistant" | "user", uuid: string): string {
  return `${role === "user" ? "u" : "a"}:${uuid}`
}

type AppendEvent = Extract<ModEvent, { kind: "append" }>

/** Who the live view drew a row from (`appendMessages`): as a user row, or as an event under its
 *  origin. */
export type ClaudeRowSender =
  | { readonly role: "user" }
  | { readonly role: "event"; readonly origin: string }

export interface ClaudeRowIdentity {
  readonly uuid: string
  readonly at: number
  readonly stepId?: string
  readonly visible?: boolean
  /** This session claimed the row as an Envoy card (`claimedCardText`): the pane's inbox by the
   *  bridge's report of the uuid of the card line's input (`trackPaneCards`'s `take`), or the mod
   *  by the stamp on a card it wrote that names the Dispatch message it delivers (`ModEvent`'s
   *  `dispatchMessageId`). A person can write a row of a card's shape, so this claim is what makes
   *  the row a card when the transcript is read. */
  readonly card?: true
  /** The Dispatch message the live view drew the row as (`ClaudeAgentStreamDeps`, `tagFor`). The
   *  router keeps which message a row is for its newest rows only (`./user-turn-state`), and a
   *  read of the transcript reaches rows older than those, so the row's identity keeps the id: a
   *  read takes the router's answer first and this one after, and draws the row as the live view
   *  drew it, tagged with the same message. */
  readonly dispatchMessageId?: string
  /** The place the transcript follower gave the row on the conversation's timeline
   *  (`conversationPlace` from `@legion/pi-shared/agent-stream`), which the live view drew it at:
   *  a read of the transcript gives the row this place. Every row after a whole place rises from
   *  it; a slot (`slot`) moves none (`timelineStep`). */
  readonly place?: number
  /** The follower gave `place` as a slot: the row, which takes no place of its own, was read
   *  before the mod reported it. */
  readonly slot?: true
  /** The sender the live view drew the row from. Its delivery decided it, by claims this session
   *  holds for its newest rows only (`appendedRow`), so a read of the transcript draws the row from
   *  this sender rather than deciding it again. An identity line can lack it; a read then decides
   *  the row's sender by its delivery's rules. */
  readonly sender?: ClaudeRowSender
}

/** The effort the last `turn.step` of the session ran under, and the model it ran on. Claude Code
 *  names no effort for a model that has none, so the absent `effort` is the fact that there is no
 *  thinking level to show. */
interface ObservedEffort {
  readonly model: string
  readonly effort: ModEffort | undefined
}

export interface ClaudeAgentStreamDeps {
  readonly now: () => number
  /** Hold projected frames during an active journal read without delaying the mod observer.
   *  Returns whether the publisher took the message as a new snapshot, or undefined while the
   *  message is held: a step it refused leaves no rows to note (`noteRow`). */
  readonly record: (
    subject: string,
    message: StreamInput,
    streaming: boolean,
    dispatchMessageId: string | undefined,
    source: Extract<ModEvent, { kind: "append" | "step" }>,
  ) => boolean | undefined
  readonly noteRow?: (identity: ClaudeRowIdentity) => void
  /**
   * Whether this session is a Legion pane rather than a terminal one. A pane is seeded with one
   * command before anything else happens in it (`PANE_SEEDED_COMMAND`), which is the daemon
   * naming the pane rather than a person writing to the agent, so the view draws neither the
   * prompt that carried it nor the echo Claude Code wrote of it.
   */
  readonly isPane: boolean
  /**
   * The Dispatch message a row of the conversation is, where it is one
   * (`./user-turn-state`). A person's own message would otherwise reach the page twice - as the
   * message Dispatch stored and as the row the session took it as - and the row's tag is how the
   * page knows the two are one message (`conversation.ts` in the Agents page). A row of the
   * session's own keeps its own id as its tag, as every row did before.
   */
  readonly tagFor?: (row: string) => string | undefined
  /**
   * Whether a row of the `command` door is the echo row a `$.command.run` of this session's
   * claimed (`./mod-session`, `runsCommandRow`), asked by the row's own id. Absent where no run
   * of this session's can exist, and every command row is a person's own or Claude Code's.
   */
  readonly runsCommandRow?: (row: string) => boolean
  /**
   * Whether a row of the `prompt` door is the row Claude Code wrote for this session's prompt
   * at the messages a turn never read (`./mod-session`, `runsUnreadPrompt`), asked by the row's
   * own id. That prompt quotes rows this view has already drawn, so drawn it shows a viewer
   * each of those messages twice (INFRA-1026). A card submitted to an idle session is the other
   * prompt this plugin submits without `asUser`, and it is drawn: the card reaches the
   * conversation nowhere else.
   */
  readonly runsUnreadPrompt?: (row: string) => boolean
  /**
   * Whether this session wrote the row (`./mod-session`, `appendedRow`), by its UUID.
   * A claimed row is either a tagged Dispatch user message or a card delivered by Envoy.
   */
  readonly appendedRow?: (row: string) => boolean
  /**
   * Who put in a pane's input row (`./legion-inbox`, `isPaneInput`), by the bridge's report of the
   * row's input and the record of the line it names (`InboxNotifier`'s `senderOf`), asked by the
   * row's own id. Absent outside a pane, and in a pane whose inbox keeps no records, where no
   * record names any such row.
   */
  readonly paneSender?: (row: string) => PaneRowSender
}

export interface ClaudeAgentStream {
  /** Record what `event` says on `subject`, which is where the publisher sends its frames. An
   *  event that is no message of the conversation records nothing. `paneCard` is the card text
   *  the pane's inbox claimed the row as (`./legion-inbox`, `paneCardText`). */
  readonly record: (subject: string, event: ModEvent, paneCard?: string) => void
  /** Project the row's content after the caller checks its claims (`canShowNativeAppend`).
   *  `claimedCard` is the text of the card this session claimed the row as: the pane inbox's
   *  (`./legion-inbox`, `paneCardText`), or the card the mod wrote (`writtenCardText`), live or as
   *  the claim the row's identity keeps (`ClaudeRowIdentity`, `card`). `dispatchMessageId` is the
   *  Dispatch message the caller read the row as, which a read of the transcript takes from the
   *  row's identity once the router's record of the row is gone (`ClaudeRowIdentity`,
   *  `dispatchMessageId`); where it is absent the projection asks the router (`tagFor`).
   *  `sender` is the sender the row's identity records (`ClaudeRowIdentity`, `sender`): the row is
   *  drawn from it, in the words the projection reads. */
  readonly appendMessages: (
    event: AppendEvent,
    at: number | undefined,
    mode?: "metadata",
    claimedCard?: string,
    dispatchMessageId?: string,
    sender?: ClaudeRowSender,
  ) => Iterable<StreamInput>
  /** Whether a native row may be drawn: no claim of this process's holds it, and the live view
   *  did not note it hidden (`visible`). The claims can change after the row was indexed. */
  readonly canShowNativeAppend: (
    uuid: string,
    door: AppendEvent["door"],
    visible: boolean | undefined,
  ) => boolean
  /**
   * The settings frame's state for the session's `model` (`$.session.model()`'s answer) and the
   * `/config` rows `$.config.list()` answered with. Unreported until the rows have been read:
   * they are the only list of the models a pick may name.
   */
  readonly settings: (
    model: string | undefined,
    rows: readonly ModConfigRow[] | undefined,
  ) => AgentStreamSettingsState
  /**
   * The effort a person's pick put in force. Claude Code reports an effort only on a request's
   * own `turn.step`, so until the session's next turn its report is the level before the pick;
   * the pick itself is what set the effort the mod puts on every later request that names an
   * effort of its own (`../hooks/mod`, `turn.step`), so from the moment it lands the settings
   * frame says so and keeps saying so until another pick changes it or a step reports that the
   * request ran at another level, or at none - which is what a model with no effort to set does.
   */
  readonly pickedEffort: (effort: ModEffort) => void
  /** Forget the conversation's timestamps and the effort read off it: the session id moved, and
   *  the publisher was reset with it. */
  readonly reset: () => void
}

/** One block of a row as a part the publisher reads. A kind it does not know crosses as its type
 *  alone, which the viewer shows as `[image]` and the like. */
export function partOf(block: ModContentBlock): ClaudeStreamPart {
  const text = block["text"]
  if (block.type === "text" && typeof text === "string") {
    // A line a person typed while a turn was running reaches the view inside framing Claude Code
    // wrote for the model, and the view shows the person's words alone (`./claude-rows`,
    // `claudeMidTurnMessage`), as it shows a command without the tags it was recorded in. Read
    // here rather than in `recordAppend` so that a row carrying this block beside others keeps
    // every other block exactly as it crosses today.
    return { type: "text", text: claudeMidTurnMessage(text) ?? text }
  }
  const thinking = block["thinking"]
  if (block.type === "thinking" && typeof thinking === "string") {
    return { type: "thinking", thinking }
  }
  const id = block["id"]
  if (block.type === "tool_use" && typeof id === "string") {
    const name = block["name"]
    return {
      arguments: block["input"],
      id,
      name: typeof name === "string" ? name : "tool",
      type: "toolCall",
    }
  }
  return { type: block.type }
}

/**
 * When a call started: the time of the transcript row `row` that holds its `tool_use` block,
 * undefined where the row has none. Claude Code writes each block of a response as a row of its
 * own and runs a call once its block is written, so the calls of one response start at times of
 * their own, later than the response's first row and its step's first snapshot.
 */
export function claudeCallStart(row: Record<string, unknown>): number | undefined {
  const { timestamp } = row
  const time = typeof timestamp === "string" ? Date.parse(timestamp) : Number.NaN
  return Number.isFinite(time) ? time : undefined
}

/** The `tool_use` block `block` of the transcript row `row` as a part, with its call's start
 *  (`claudeCallStart`). */
export function claudeCallPart(
  block: ModContentBlock,
  row: Record<string, unknown>,
): ClaudeStreamPart {
  const startedAt = claudeCallStart(row)
  return { ...partOf(block), ...(startedAt === undefined ? {} : { startedAt }) }
}

/** Whether a part puts anything in front of a reader: text or thinking with characters in it, a
 *  tool call, or a kind the publisher names in brackets (`[image]`). An empty text part is the
 *  one that shows nothing, since `conversationParts` keeps it as the empty string it is. */
function shows(part: ClaudeStreamPart): boolean {
  if (part.type === "text") return part.text !== ""
  if (part.type === "thinking") return part.thinking !== ""
  return true
}

/** The role of an ordinary row, separate from the source of an event. */
function roleOf(message: ModAppendMessage): "assistant" | "user" {
  if (message.role !== undefined) return message.role
  return message.type === "assistant" ? "assistant" : "user"
}

/** A person's own row by its origin: typed at the composer, or this plugin's in their name. */
function isPersonOrigin(origin: ModAppendOrigin): boolean {
  return (
    origin.kind === "user" ||
    origin.kind === "composer" ||
    (origin.kind === "plugin" && origin.asUser === true)
  )
}

/** Whether the mod's row `event` is an attachment the engine delivered, whose public words are
 *  only those the transcript's projection of its row shows (`readClaudeTranscriptEvent`): it waits
 *  for its own line rather than going out early when a row reported after it is read. */
export function isEngineAttachment(event: AppendEvent): boolean {
  return event.origin.kind === "engine" && event.message.type === "attachment"
}

/** How every card `renderInbound` writes as TOON opens. */
const CARD_HEAD = "envoy:\n"

/**
 * The text of the card the mod wrote as a row: the row's one text block, without the framing
 * Claude Code puts in front of a prompt this plugin submitted, where it opens as a card does.
 * Undefined for a row of any other shape. A person can write a row of this shape too, so the
 * shape is no claim: the mod's stamp on the row it wrote is, live, and a read of the transcript
 * takes that claim from the row's identity (`ClaudeRowIdentity`, `card`).
 */
export function writtenCardText(content: readonly ModContentBlock[]): string | undefined {
  const [block] = content
  const text = block?.["text"]
  if (content.length !== 1 || block?.type !== "text" || typeof text !== "string") return undefined
  const card = text.startsWith(MOD_PLUGIN_PROMPT_FRAME)
    ? text.slice(MOD_PLUGIN_PROMPT_FRAME.length)
    : text
  return card.startsWith(CARD_HEAD) ? card : undefined
}

/** A source for model context, never inferred from the words in a message. */
function contextOrigin(origin: ModAppendOrigin): string | undefined {
  switch (origin.kind) {
    case "engine":
      return "Claude Code"
    case "plugin":
      return origin.name ? `Claude Code plugin ${origin.name}` : "Claude Code plugin"
    case "model":
      return origin.model ? `Claude Code model ${origin.model}` : "Claude Code model"
    case "peer":
      return "Claude Code peer session"
    case "tool":
      return origin.tool ? `Claude Code tool ${origin.tool}` : "Claude Code tool"
    case "hook":
      return origin.event ? `Claude Code ${origin.event} hook` : "Claude Code hook"
    case "channel":
      return origin.server ? `Claude Code channel ${origin.server}` : "Claude Code channel"
    default:
      return undefined
  }
}

/** Read only typed text and image placeholders. Tool records are not event words. */
function eventText(blocks: readonly ModContentBlock[], firstText?: string): string {
  let content = ""
  let replacement = firstText
  for (const block of blocks) {
    const text =
      block.type === "text"
        ? (replacement ?? block["text"])
        : block.type === "image"
          ? PICTURE_PLACEHOLDER
          : undefined
    if (block.type === "text") replacement = undefined
    if (typeof text !== "string" || text === "") continue
    if (content !== "") content += "\n"
    content += text
  }
  return content
}

/** What the live view shows of a card (`agentStreamCard`, which every host shares): a Dispatch
 *  event's card whole, and for a plain Envoy message the sender's words and notes instead of the
 *  model's envelope and suggested reply tool call. `claimedCard` is the text of the card this
 *  session claimed the row as (`appendMessages`): the pane inbox's, or the card the mod wrote. */
function cardEvent(blocks: readonly ModContentBlock[], prompt: boolean, claimedCard?: string) {
  // In a notice, `from` and `summary` can describe the failed delivery, not this row.
  // Check the notice field only in a card this session claimed the row as.
  if (claimedCard?.startsWith("envoy:\n  notice: ")) {
    return { origin: agentStreamCardOrigin(undefined), content: claimedCard }
  }
  const text = claimedCard ?? blocks.find((block) => block.type === "text")?.["text"]
  const raw =
    typeof text === "string"
      ? prompt && text.startsWith(MOD_PLUGIN_PROMPT_FRAME)
        ? text.slice(MOD_PLUGIN_PROMPT_FRAME.length)
        : text
      : undefined
  const projected = raw === undefined ? undefined : agentStreamCard(raw)
  const shown = projected === undefined ? undefined : (projected.words ?? raw)
  return {
    origin: agentStreamCardOrigin(projected?.from),
    content: claimedCard === undefined ? eventText(blocks, shown) : (shown ?? claimedCard),
  }
}

/** Row `uuid`'s projection (`appendMessages`) drawn from the sender its identity records
 *  (`ClaudeRowSender`): the projection's words, under the recorded role and origin. */
function fromSender(message: StreamInput, sender: ClaudeRowSender, uuid: string): StreamInput {
  if (message.role === "event") {
    if (sender.role === "event") {
      return message.origin === sender.origin ? message : { ...message, origin: sender.origin }
    }
    return {
      content: typeof message.content === "string" ? message.content : "",
      role: "user",
      streamId: claudeRowStreamId("user", uuid),
      tag: uuid,
      timestamp: message.timestamp,
    }
  }
  if (message.role !== "user" || sender.role === "user") return message
  const { delivered } = message
  return {
    content:
      delivered === undefined
        ? message.content
        : [delivered.body, ...delivered.notes].map((text) => ({ text, type: "text" })),
    id: uuid,
    origin: sender.origin,
    role: "event",
    timestamp: message.timestamp,
  }
}

/** A terminal's whole escape sequence: a CSI (ESC `[` or its 8-bit byte, parameter bytes,
 *  intermediate bytes, one final byte), such as a colour; an OSC, DCS, SOS, PM or APC string
 *  (ESC `]`, `P`, `X`, `^` or `_`, or the 8-bit byte of each, up to BEL or ST), such as a title
 *  or an OSC 8 link; and any other escape (ESC, intermediate bytes, one final byte), such as
 *  `ESC (B` or `ESC 7`. The CSI and the strings are tried first, since the last form also
 *  matches their first two bytes alone. A string's body holds no byte that opens a string, as a
 *  terminal starts a new string at each: so a body ends where the next string could open, and an
 *  output of many strings that never end is read in time that grows with its length, not with
 *  its square. */
const TERMINAL_SEQUENCE =
  // biome-ignore lint/suspicious/noControlCharactersInRegex: ESC and BEL are bytes it matches.
  /(?:\u001b\[|\u009b)[0-?]*[ -/]*[@-~]|(?:\u001b[\]PX^_]|[\u0090\u0098\u009d-\u009f])[^\u0007\u001b\u0090\u0098\u009c-\u009f]*(?:\u0007|\u001b\\|\u009c)|\u001b[ -/]*[0-~]/g

/** Every control byte a terminal acts on rather than prints, but a newline and a tab. */
// biome-ignore lint/suspicious/noControlCharactersInRegex: control bytes are what it matches.
const CONTROL_BYTE = /[\u0000-\u0008\u000b-\u001f\u007f-\u009f]/g

/** How many times `withoutTerminalCodes` takes sequences out. Each pass can take out at most one
 *  level of sequences joined by the pass before, so a run of escapes built to nest deeper would
 *  cost one pass over the whole output for each level; no terminal writes one. */
const TERMINAL_PASSES_MAX = 8

/** `text` without a terminal's escape codes. Taking one sequence out can join the bytes on
 *  either side of it into another - ESC, then `ESC (B`, then `[31m` leaves ESC `[31m` - so
 *  sequences are taken out until none is left, at most `TERMINAL_PASSES_MAX` times, and then
 *  each control byte no whole sequence held, such as a lone ESC, goes too. */
function withoutTerminalCodes(text: string): string {
  let words = text
  for (let pass = 0; pass < TERMINAL_PASSES_MAX; pass += 1) {
    const next = words.replace(TERMINAL_SEQUENCE, "")
    if (next === words) break
    words = next
  }
  return words.replace(CONTROL_BYTE, "")
}

/** What a row of the `command` door says a command printed, and the origin the view shows it
 *  under, or `undefined` where the row is no output row: a `!` command's output
 *  (`claudeBashOutput`), and a slash command's (`claudeCommandOutput`), each read only off a
 *  row whose whole text is the shape Claude Code writes. Claude Code writes either row itself,
 *  and the model reads it, whoever ran the command. The words are the terminal's, escape codes
 *  and all - a terminal's `/context` row holds its drawing of the table (`./mod-session`,
 *  `resultOutput`) - and a reader of the page is shown them without the codes. */
function commandPrinted(
  content: readonly ModContentBlock[],
): { readonly origin: string; readonly words: string } | undefined {
  const bash = claudeBashOutput(content)
  const printed = bash ?? claudeCommandOutput(content)
  if (printed === undefined) return undefined
  return {
    origin: bash === undefined ? "Claude Code command output" : "Claude Code bash output",
    words: withoutTerminalCodes(printed).trim(),
  }
}

/** The command the daemon's bridge seeds a fresh Legion pane with before anything else
 *  (`packages/daemon/internal/claudebridge/bridge.go:210-213`), which names the pane. */
const PANE_SEEDED_COMMAND = "/rename"

function isPaneSeededRename(line: string): boolean {
  return line === PANE_SEEDED_COMMAND || line.startsWith(`${PANE_SEEDED_COMMAND} `)
}

/** The sender a pane's input row is drawn under where no record names who put it in
 *  (`paneSender`): any client of the bridge's inbox can write a line, so the row's words name no
 *  one. */
export const PANE_SENDER_NOT_RECORDED =
  "sender not recorded: Claude Code, Legion, a person, another session, Dispatch, a notice or a program the session runs"

/** The sender of a pane's input row the bridge reports it put in itself, the daemon's task, or that
 *  this plugin's record names as a phase reminder it wrote. */
export const PANE_SENDER_LEGION = "Legion"

/**
 * A streamed tool call's arguments as the publisher should render them. They arrive as JSON text
 * a piece at a time, so a snapshot taken mid-block does not parse: the parsed value is handed
 * over once there is one, and until then the text as it arrived, which is what the viewer shows
 * while the call is still being written.
 */
function callArguments(args: string): unknown {
  if (args === "") return undefined
  try {
    return JSON.parse(args)
  } catch {
    return args
  }
}

/**
 * The models a person's pick may send back, from the `/config` rows.
 *
 * The `model` row's `options` are carried and its `value` is not. Measured on 2.1.310: the value
 * is the model's own name while the session names one (`claude-sonnet-4-5`), and the row's label
 * for the default while it does not (`Default (recommended)`), which is no name any pick can
 * send. The options are the row's own choices, so every one of them is a value `/config` takes —
 * a shorter list of picks that all run beats a longer one holding a pick that cannot.
 */
export function listedModels(rows: readonly ModConfigRow[]): string[] {
  const row = rows.find((candidate) => candidate.key === "model")
  const options = row?.options ?? []
  return options.flatMap((option) => modelReference(CLAUDE_PROVIDER, option) ?? [])
}

/**
 * Claude Code's slash commands as the viewer offers them: the name without its slash, and the
 * source mapped onto the four the frame knows. A name a person could not type is dropped
 * (`isTypableCommandName`), and nothing is marked `terminalOnly`: Claude Code says of no command
 * whether running it opens a dialog, so marking any would be a guess.
 */
export function claudeAgentStreamCommands(
  commands: readonly ModCommandInfo[],
): AgentStreamCommand[] {
  const listed: AgentStreamCommand[] = []
  for (const command of commands) {
    const name = command.name.startsWith("/") ? command.name.slice(1) : command.name
    if (!isTypableCommandName(name)) continue
    listed.push({
      name,
      source:
        command.source === "builtin"
          ? "builtin"
          : command.source === "plugin"
            ? "extension"
            : "prompt",
      ...(command.description === "" ? {} : { description: command.description }),
    })
  }
  return listed
}

export function createClaudeAgentStream(deps: ClaudeAgentStreamDeps): ClaudeAgentStream {
  const { isPane, record, now } = deps
  /** Each snapshot keeps the first time and identity of its step. */
  const steps = new Map<string, { readonly timestamp: number; readonly streamId: string }>()
  let allocated = 0
  let activeStep: { readonly at: number; readonly id: string; readonly turnId: string } | undefined
  let observed: ObservedEffort | undefined
  /** The effort the last pick put in force, which is the effort the mod puts on every later
   *  request that names an effort of its own, until a step disagrees or another pick changes it. */
  let picked: ModEffort | undefined

  const positionFor = (event: Extract<ModEvent, { kind: "step" }>) => {
    const key = `${event.turnId}:${event.index}`
    const kept = steps.get(key)
    if (kept !== undefined) return kept
    const sourceTime = event.at !== undefined && Number.isFinite(event.at)
    if (!sourceTime) allocated = Math.max(now(), allocated + 1)
    const position = {
      streamId: claudeStepStreamId(key),
      timestamp: sourceTime ? event.at : allocated,
    }
    steps.set(key, position)
    return position
  }

  /** One `turn.step` snapshot as the assistant message of that step. */
  const recordStep = (subject: string, event: Extract<ModEvent, { kind: "step" }>): void => {
    // The step reports the effort its own request carried, which is the truth about that
    // request: a pick stands only while the steps agree with it. A step whose own effort is
    // another level, or none at all, ends the pick and leaves the step itself to answer -
    // measured live on 2.1.310, a pick of `low` with `claude-haiku-4-5` in force left the header
    // reading `low` while the session's next request carried no effort at all (INFRA-1026).
    if (event.effort !== picked) picked = undefined
    observed = { model: event.model, effort: event.effort }
    const content: ClaudeStreamPart[] = []
    let hiddenThinkingShown = false
    for (const part of event.parts) {
      if (part.type === "text") {
        content.push({ text: part.text, type: "text" })
      } else if (part.type === "reasoning") {
        if (part.text !== "") {
          content.push({ thinking: part.text, type: "thinking" })
        } else if (!hiddenThinkingShown) {
          hiddenThinkingShown = true
          content.push({ thinking: CLAUDE_THINKING_HIDDEN, type: "thinking" })
        }
      } else {
        content.push({
          arguments: callArguments(part.args),
          id: part.id,
          name: part.name,
          type: "toolCall",
        })
      }
    }
    const position = positionFor(event)
    const id = `${event.turnId}:${event.index}`
    const at = position.timestamp
    const accepted = record(
      subject,
      {
        content,
        model: event.model,
        provider: CLAUDE_PROVIDER,
        role: "assistant",
        ...position,
      },
      !event.done,
      undefined,
      event,
    )
    if (event.done) {
      if (activeStep?.id === id) activeStep = undefined
    } else if (accepted !== false) {
      activeStep = { at, id, turnId: event.turnId }
    }
  }

  // Claimed unread prompts quote turns the viewer already has. Claimed command echoes name
  // what Claude ran (e.g. /usage), not what the person sent (e.g. /cost). The claim is by UUID:
  // matching the prompt's words would also hide a person's message quoting the same prompt.
  const appendVisibility = (
    uuid: string,
    door: AppendEvent["door"],
    visible?: boolean,
  ): "claimed" | "visible" | undefined => {
    if (
      (door === "prompt" && deps.runsUnreadPrompt?.(uuid) === true) ||
      (door === "command" && deps.runsCommandRow?.(uuid) === true)
    ) {
      return "claimed"
    }
    return visible === false ? undefined : "visible"
  }

  /** Project the same public row for live output and native history. The live path checks the
   *  row's claims (`appendVisibility`) before it projects the row, and the native reader before
   *  it draws one (`canShowNativeAppend`). `claimedCard` is the text of the card this session
   *  claimed the row as, `dispatchMessageId` the Dispatch message the caller read the row as, and
   *  `sender` the sender the row's identity records (`ClaudeAgentStream["appendMessages"]`). */
  function* appendMessages(
    event: AppendEvent,
    at: number | undefined,
    mode?: "metadata",
    claimedCard?: string,
    dispatchMessageId?: string,
    sender?: ClaudeRowSender,
  ): Iterable<StreamInput> {
    for (const message of projectAppend(
      event,
      at,
      mode,
      claimedCard,
      dispatchMessageId,
      sender !== undefined,
    )) {
      yield sender === undefined ? message : fromSender(message, sender, event.uuid)
    }
  }

  /** The row's projection by the rules its delivery's claims decide. `recorded` says the row's
   *  identity records the sender the live view drew it from, which a row that shows nothing of its
   *  own (`isMeta`) has only where this session wrote it. */
  function* projectAppend(
    event: AppendEvent,
    at: number | undefined,
    mode: "metadata" | undefined,
    claimedCard: string | undefined,
    dispatchMessageId: string | undefined,
    recorded: boolean,
  ): Iterable<StreamInput> {
    const { door, message, origin, uuid } = event
    if (door === "response") return
    const timestamp = at
    const row = (
      role: "assistant" | "user",
      content: readonly ClaudeStreamPart[],
    ): ClaudeStreamMessage => {
      const images = role === "user" ? claudeImages(uuid, undefined, message.content) : undefined
      return {
        content,
        role,
        tag: uuid,
        timestamp,
        streamId: claudeRowStreamId(role, uuid),
        ...(images === undefined ? {} : { images }),
      }
    }
    // These rows record runtime or transport metadata, not conversation events.
    if (
      message.name === "prompt_snapshot" ||
      message.name === "command_permissions" ||
      message.name === "system_prompt" ||
      message.name === "task_notification" ||
      message.name === "turn_duration" ||
      message.name === "stop_hook_summary" ||
      message.name === "hook_success" ||
      message.name === "hook_non_blocking_error" ||
      message.name === "deferred_tools_record" ||
      message.name === "compact_boundary" ||
      message.name === "microcompact_boundary" ||
      (message.type === "attachment" && isPrivateAttachment(message.name)) ||
      isSupplementalAttachment(message.name)
    ) {
      return
    }
    const dispatchId = dispatchMessageId ?? deps.tagFor?.(uuid)
    // Claude Code writes its notes beside a prompt's pictures as one `isMeta` row, whatever door
    // and origin it arrives by (`claudePictureNotes`): the notes of where it put the bytes are left
    // out, and the notes of sizes alone are Claude Code's words to the model. A row a Dispatch
    // message names is a person's Send, and stays their row whatever its words are.
    const pictureSizes =
      message.isMeta === true && dispatchId === undefined
        ? claudePictureNotes(message.content)
        : undefined
    if (pictureSizes !== undefined) {
      if (pictureSizes === "") return
      yield {
        content:
          mode === "metadata"
            ? ""
            : capAgentStreamText(pictureSizes, AGENT_STREAM_LIMITS.partChars),
        id: uuid,
        origin: "Claude Code",
        role: "event",
        timestamp,
      }
      return
    }
    const claimed = deps.appendedRow?.(uuid) === true
    const foreignMeta = message.isMeta === true && !claimed && !recorded
    const personOrigin = isPersonOrigin(origin)
    // The command a pane is seeded with arrives by this door, written to the session's input by
    // the daemon's bridge before anything else happens in the pane: it names the pane, and no
    // person sent it.
    if (door === "prompt" && isPane && isPaneSeededRename(claudeRowText(message.content))) return
    if (door === "tool-result") {
      if (foreignMeta) return
      for (const block of message.content) {
        const toolCallId = block["tool_use_id"]
        // A tool result's slot is its call's id; a block naming none joins no call, and the
        // publisher would drop it.
        if (typeof toolCallId !== "string") continue
        const images = claudeImages(uuid, toolCallId, block["content"])
        yield {
          content: mode === "metadata" ? "" : claudeRowText(block["content"]),
          isError: block["is_error"] === true,
          role: "toolResult",
          timestamp: at,
          toolCallId,
          ...(origin.tool === undefined ? {} : { toolName: origin.tool }),
          ...(images === undefined ? {} : { images }),
        }
      }
      return
    }
    // A row a Dispatch message names is the person's Send, whatever its words are (`tagFor`). Any
    // other row Claude Code delivers as a task notification or as an attachment of its own goes
    // out with no more than its row's projection in the transcript shows
    // (`readClaudeTranscriptEvent`), and not at all where that projection is the record the
    // follower publishes at the row's own time: a row of the task-notification origin, or the
    // engine's bare wrapper by the delivery door.
    if (dispatchId === undefined) {
      if (origin.kind === TASK_NOTIFICATION_ORIGIN) return
      const notification = deliveredTaskNotification(
        door,
        isPersonOrigin(origin) || (origin.kind !== "engine" && contextOrigin(origin) !== undefined),
        message.content,
      )
      if (notification?.bare === true && door === "delivery" && origin.kind === "engine") return
      if (notification !== undefined) {
        const projected = taskNotificationEvent(uuid, timestamp, notification.text)
        yield mode === "metadata" && projected.content !== undefined
          ? { ...projected, content: "" }
          : projected
        return
      }
      // Only the transcript holds an engine attachment's public words, which the follower's event
      // brings; where it projects none, the row shows its sender alone.
      if (isEngineAttachment(event)) {
        if (isCommandBookkeeping(message.content) || eventText(message.content) === "") return
        yield { id: uuid, origin: "Claude Code", role: "event", timestamp }
        return
      }
    }
    if (door === "command") {
      if (foreignMeta) return
      // A row a Dispatch message names (`tagFor`) is the message a person sent, whatever its
      // words are: their row, with its tag and all of its words.
      if (dispatchId !== undefined) {
        const content = message.content.map(partOf)
        if (content.some(shows)) yield row("user", content)
        return
      }
      // Claude Code files any user row that starts with one of its command tags by this door
      // under the row's own origin, and a row of its own and a prompt of the same words reach
      // this door alike. So a prompt - a person's by its origin, or any other a client submitted
      // (`submitted`), an SDK client's among them - holds the words someone sent, whatever their
      // shape, and goes the way every other row does, below. Every other row of this door is
      // Claude Code's, read only where its whole text is the shape Claude Code writes
      // (`./claude-rows`) - all but the echo, whose tags are read wherever they are in its text
      // (`claudeEchoedCommandLine`). A `!` command a person ran in bash mode is their row, drawn
      // as the line they typed - `!ls` - rather than as the tags Claude Code wrote it in, after
      // whatever they put before it, such as a picture.
      if (!personOrigin && event.submitted !== true) {
        const typed = claudeBashCommandLine(message.content)
        if (typed !== undefined) {
          const content = message.content.map(
            (block, index): ClaudeStreamPart =>
              index === typed.at ? { text: typed.line, type: "text" } : partOf(block),
          )
          yield row("user", content)
          return
        }
        const printed = commandPrinted(message.content)
        if (printed !== undefined) {
          if (printed.words === "") return
          yield {
            content:
              mode === "metadata"
                ? ""
                : capAgentStreamText(printed.words, AGENT_STREAM_LIMITS.partChars),
            id: uuid,
            origin: printed.origin,
            role: "event",
            timestamp,
          }
          return
        }
        // A slash command a person ran writes its caveat, the echo of what was typed and its
        // output (`./claude-rows`, `COMMAND_OUTPUT_TAGS`). The echo is the person's message,
        // drawn as the plain command line the person would have typed - `/clear`, `/effort low`
        // - rather than as the tags Claude Code wrote it in; the caveat is drawn nowhere. A row
        // that is neither goes the way every other row does, below.
        const line = claudeEchoedCommandLine(message.content)
        if (line !== undefined) {
          if (isPane && isPaneSeededRename(line)) return
          yield row("user", [{ text: line, type: "text" }])
          return
        }
        if (isCommandBookkeeping(message.content)) return
      }
    }
    // A card this session claimed that a Dispatch message names (`tagFor`) delivers that message,
    // whoever wrote it, and the tag outranks the card claim: it is the message's row, the message
    // the card holds under the sender the card recorded at delivery (`agentStreamCard`'s
    // `message`). The Agents page checks the body against its own copy before the row takes that
    // message's place (`dispatchTurns` in
    // `packages/dispatch/web/src/features/agent-view/conversation.ts`). The tag comes from the
    // card's delivery, never from its words (`ModEvent`'s `dispatchMessageId`).
    const delivered =
      claimedCard !== undefined && dispatchId !== undefined && !personOrigin
        ? agentStreamCard(claimedCard)?.message
        : undefined
    if (delivered !== undefined) {
      yield { ...row("user", []), delivered }
      return
    }
    // A row this session wrote that a Dispatch message names is the person's own turn, but a card
    // never is: a card that holds no body of its message is the card it is, below. The mod stamps
    // a person's Send it wrote as theirs (`person`), however its words open.
    const person =
      personOrigin ||
      event.person === true ||
      (claimed && claimedCard === undefined && dispatchId !== undefined)
    if (!person) {
      const contextDoor =
        door === "note" || door === "tool-message" || door === "delivery" || door === "notice"
      // A pane's input row is named only by the bridge's report of its input and this plugin's
      // record of the line that report names (`paneSender`): any client of the inbox can write a
      // line of any words and shape, so neither names who put it in. A Dispatch tag or a card
      // claim names the row first, and a Send's record draws it as the person's row, below.
      const paneSender =
        isPane &&
        !claimed &&
        claimedCard === undefined &&
        dispatchId === undefined &&
        isPaneInput(event)
          ? (deps.paneSender?.(uuid) ?? { kind: "unrecorded" })
          : undefined
      const recordedCard =
        paneSender?.kind === "card"
          ? (paneCardText(message.content) ?? eventText(message.content))
          : claimedCard
      const card =
        claimed ||
        recordedCard !== undefined ||
        (door === "prompt" && origin.kind === "plugin" && origin.name === MOD_PLUGIN_NAME)
      const paneOrigin =
        paneSender?.kind === "unrecorded"
          ? PANE_SENDER_NOT_RECORDED
          : paneSender?.kind === "bridge" || paneSender?.kind === "reminder"
            ? PANE_SENDER_LEGION
            : undefined
      const source = paneOrigin ?? contextOrigin(origin)
      if (card || contextDoor || source !== undefined) {
        if (!card && paneOrigin === undefined && isCommandBookkeeping(message.content)) return
        const projectedCard = card
          ? cardEvent(message.content, door === "prompt", recordedCard)
          : undefined
        const content = projectedCard?.content ?? eventText(message.content)
        if (content === "") return
        const projected: AgentStreamEvent = {
          content,
          id: uuid,
          origin: projectedCard?.origin ?? source ?? "Claude Code",
          role: "event",
          timestamp,
        }
        yield projected
        return
      }
      if (foreignMeta) return
    }
    const content = message.content.map(partOf)
    if (!content.some(shows)) return
    yield row(roleOf(message), content)
  }

  const recordAppend = (subject: string, event: AppendEvent, paneCard?: string): void => {
    const { uuid } = event
    if (event.door === "response") {
      // In the pinned engine a step yields its first chunk (and sends a snapshot) before
      // `session.append` reports each response block. Those rows arrive before `done`, even
      // when the engine executes a streaming tool call and appends its result in between.
      if (activeStep !== undefined && event.origin.kind === "model") {
        deps.noteRow?.({ at: activeStep.at, stepId: activeStep.id, uuid })
      }
      return
    }
    const sourceTime = event.at !== undefined && Number.isFinite(event.at)
    const at = sourceTime ? event.at : Math.max(now(), allocated + 1)
    if (appendVisibility(uuid, event.door) === "claimed") {
      // Keep the claim after the live session's bounded claim set is gone.
      deps.noteRow?.({ at, uuid, visible: false })
      return
    }
    // The card claim: the pane inbox's, or the card the mod wrote as this row and stamped with the
    // Dispatch message it delivers (`ModEvent`'s `dispatchMessageId` on a row this session claimed,
    // `appendedRow`). The prompt the composer took for a person's Send carries that stamp too, and
    // is the person's own by its origin; a Send the mod wrote is the person's by its stamp
    // (`person`), whatever its words open with.
    const claimedCard =
      paneCard ??
      (event.dispatchMessageId !== undefined &&
      event.person !== true &&
      deps.appendedRow?.(uuid) === true &&
      !isPersonOrigin(event.origin)
        ? writtenCardText(event.message.content)
        : undefined)
    const tag = deps.tagFor?.(uuid)
    let visible = false
    let drawnAs: string | undefined
    let sender: ClaudeRowSender | undefined
    for (const message of appendMessages(event, at, undefined, claimedCard, tag)) {
      visible = true
      if (!sourceTime) allocated = at
      const dispatchMessageId = message.role === "user" ? tag : undefined
      drawnAs ??= dispatchMessageId
      sender ??=
        message.role === "user"
          ? { role: "user" }
          : message.role === "event"
            ? { origin: message.origin, role: "event" }
            : undefined
      record(subject, message, false, dispatchMessageId, event)
    }
    if (visible) {
      // The card claim, the Dispatch message the row was drawn as and the sender it was drawn from
      // are kept with the row's identity, so a read of the transcript draws the row as the live
      // view drew it once the session's own claim and the router's record of the row are gone.
      deps.noteRow?.({
        at,
        uuid,
        visible,
        ...(claimedCard !== undefined && { card: true }),
        ...(drawnAs !== undefined && { dispatchMessageId: drawnAs }),
        ...(sender !== undefined && { sender }),
      })
    }
  }

  return {
    appendMessages,
    canShowNativeAppend: (uuid, door, visible) =>
      appendVisibility(uuid, door, visible) === "visible",
    record(subject, event, paneCard): void {
      if (event.kind === "step") recordStep(subject, event)
      else if (event.kind === "append") recordAppend(subject, event, paneCard)
      else if (
        event.kind === "turn-start" ||
        (event.kind === "turn-complete" && activeStep?.turnId === event.turnId)
      ) {
        activeStep = undefined
      }
      // Every other event says something about the session rather than its conversation: its id,
      // its model, a turn's boundaries, a request going out. The server reads those; the view
      // shows no message for them.
    },
    pickedEffort(effort: ModEffort): void {
      picked = effort
    },
    settings(
      model: string | undefined,
      rows: readonly ModConfigRow[] | undefined,
    ): AgentStreamSettingsState {
      if (rows === undefined) return { reported: false }
      const reference = modelReference(CLAUDE_PROVIDER, model)
      return {
        models: listedModels(rows),
        reported: true,
        // Claude Code reports the effort on each request's `turn.step` and nowhere else, so a
        // pick is the only other thing that knows one: it set the effort the mod puts on every
        // later request that names an effort of its own, so from the moment it lands it is the
        // level in force, and it survives a model pick whose later step reports that same
        // effort. A step that reports another level, or none at all - a model Claude Code names
        // no effort for takes none whatever the pick set - ends the pick and answers for itself
        // (`recordStep`). Before this session's first request and before any pick there is a
        // selector and no level to show; a step that named no effort is a model with no thinking
        // to adjust. A step of another model is no answer about this one.
        thinking:
          picked !== undefined
            ? { level: String(picked), levels: CLAUDE_EFFORT_LEVELS }
            : observed !== undefined && observed.model === model
              ? observed.effort === undefined
                ? null
                : { level: String(observed.effort), levels: CLAUDE_EFFORT_LEVELS }
              : { level: null, levels: CLAUDE_EFFORT_LEVELS },
        ...(reference === undefined ? {} : { model: reference }),
      }
    },
    reset(): void {
      steps.clear()
      allocated = 0
      activeStep = undefined
      observed = undefined
      picked = undefined
    },
  }
}
