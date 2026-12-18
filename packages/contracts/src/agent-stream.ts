/**
 * The live agent conversation stream: what an Oh My Pi session publishes about its own turns,
 * and what the Dispatch server relays to a browser watching it (LEGION-232).
 *
 * Nothing here is ever stored. The subjects deliberately sit outside `notifications.`, the only
 * prefix family the `ENVOY_NOTIFICATIONS` JetStream stream captures (`bus/stream.go`), so every
 * frame travels over core NATS and the bus retains none of it; the Dispatch server relays frames
 * to an attached viewer and writes no row and no log line carrying a frame body. A session's own
 * transcript on its host stays the record.
 *
 * The frame shape is assistant-ui's `ThreadMessageLike` reduced to what a session can produce, so
 * the dashboard's adapter is a rename rather than a translation and no harness knowledge reaches
 * the browser.
 */

import type {
  AgentStreamImage,
  AgentStreamPlan,
  AgentStreamStateFrameName,
  AgentStreamSubagent,
  AgentStreamToolCallView,
  AgentStreamToolKind,
  AgentStreamToolResultView,
  AgentStreamToolStatus,
} from "./agent-stream-tools";
import { DISPATCH_EVENT_BODY_MAX } from "./dispatch-tools-constants";

export const AGENT_STREAM_SUBJECT_PREFIX = "agentstream." as const;

export const AGENT_STREAM_PROTOCOL = 1 as const;

export function agentStreamFramesSubject(sessionID: string): string {
  return `${AGENT_STREAM_SUBJECT_PREFIX}${sessionID}.frames`;
}

export function agentStreamControlSubject(sessionID: string): string {
  return `${AGENT_STREAM_SUBJECT_PREFIX}${sessionID}.control`;
}

/**
 * How long a `watch` or `replay` keeps a session publishing. A session with no viewer inside
 * this window puts nothing on the wire at all, which is why the relay pings while a viewer is
 * attached; it must therefore ping well inside the window.
 */
export const AGENT_STREAM_WATCH_TTL_MS = 30_000;

export const AGENT_STREAM_WATCH_INTERVAL_MS = 10_000;

export const AGENT_STREAM_REPLAY_TIMEOUT_MS = 2_000;

/** How long Dispatch waits for a stop answer. */
export const AGENT_STREAM_INTERRUPT_ANSWER_MS = 5_000;

/** How long Dispatch collects late stop answers after the answer deadline. */
export const AGENT_STREAM_INTERRUPT_LATE_ANSWER_MS = 60_000;

/**
 * Caps for the live stream and its stop protocol. NATS refuses a payload over 1 MiB, and
 * a tool that reads a large file would otherwise re-send it on every snapshot.
 */
export const AGENT_STREAM_LIMITS = {
  /** Assistant or user prose, and reasoning, per part. */
  partChars: 16_000,
  /** A tool call's rendered arguments, and a tool result's output. */
  toolChars: 8_000,
  /** `AgentStreamMessage.model`: an identifier, not prose, so this is far tighter than the part
   *  and tool caps above — generous for any real `provider/model` pair, bounding only the
   *  pathological case of a host (or a forged frame) naming something absurd. */
  modelChars: 200,
  historyMessages: 200,
  historyBytes: 512 * 1024,
  snapshotIntervalMs: 100,
  commands: 500,
  commandNameChars: 100,
  commandDescriptionChars: 200,
  /** The opaque id of a turn, in Unicode code points. */
  turnIdChars: 200,
  /** The session's reason it cannot stop a turn, in Unicode code points. */
  stopReasonChars: 200,
  /** Dispatch message ids in a stopped answer. */
  withdrawnMessages: 100,
} as const;

export const AGENT_STREAM_TRUNCATION_SUFFIX = "\n… truncated";

/** Sequence for a transcript-only copy, so it never replaces a live or replayed copy. */
export const AGENT_STREAM_TRANSCRIPT_SEQ = 1;

/** A SHA-256 digest encoded as unpadded base64url, including zero padding bits. */
export const AGENT_STREAM_HISTORY_TIE_PATTERN = /^[A-Za-z0-9_-]{42}[AEIMQUYcgkosw048]$/;

export function isAgentStreamHistoryTie(value: unknown): value is string {
  return typeof value === "string" && AGENT_STREAM_HISTORY_TIE_PATTERN.test(value);
}

interface AgentStreamHistoryPosition {
  readonly at: number;
  readonly historyTie?: string;
}

function wireHistoryTie(position: AgentStreamHistoryPosition): string | undefined {
  return position.historyTie;
}

/** Compare times, then ties bytewise. At the same time, positions without a tie come last.
 *  A caller can break any remaining equality using its own sequence or identity rules. */
export function compareAgentStreamHistoryPosition<T extends AgentStreamHistoryPosition>(
  left: T,
  right: T,
  tieOf: (position: T) => string | undefined = wireHistoryTie
): number {
  if (left.at !== right.at) return left.at - right.at;
  const leftTie = tieOf(left);
  const rightTie = tieOf(right);
  if (leftTie === rightTie) return 0;
  if (leftTie === undefined) return 1;
  if (rightTie === undefined || leftTie < rightTie) return -1;
  return 1;
}

export type AgentStreamPart =
  | { readonly type: "text"; readonly text: string }
  | { readonly type: "reasoning"; readonly text: string }
  | {
      readonly type: "tool-call";
      readonly toolCallId: string;
      readonly toolName: string;
      /** The call's arguments as pretty JSON; the viewer renders it, never re-parses it. */
      readonly argsText: string;
      /** What the call does, from the publisher's table of kinds (`agent-stream-tools.ts`). A
       *  call from an older publisher has none, and draws by its name and arguments. */
      readonly kind?: AgentStreamToolKind;
      /** ACP's one-line title of the call, such as the command it runs or the file it reads: the
       *  tool's name where the publisher has nothing better. An older publisher may send none. */
      readonly title?: string;
      /** How the call stands when this snapshot went out: `pending` while its arguments stream,
       *  `in_progress` once the runtime runs it. Its result's `status`, once a result exists,
       *  stands over it. */
      readonly status?: AgentStreamToolStatus;
      /** Epoch ms on the session's clock when the runtime started the call. */
      readonly startedAt?: number;
      /** What the arguments say, by the call's kind. */
      readonly view?: AgentStreamToolCallView;
    };

export const AGENT_STREAM_EVENT_ID_PREFIX = "e:";

export function isAgentStreamEventId(id: string): boolean {
  return id.startsWith(AGENT_STREAM_EVENT_ID_PREFIX);
}

const PI_CARD_ID_PREFIX = "c";
const PI_CARD_ID_SEPARATOR = ":";
const PI_CARD_ID = new RegExp(
  String.raw`^${PI_CARD_ID_PREFIX}-?\d+(?:\.\d+)?(?:e[+-]?\d+)?${PI_CARD_ID_SEPARATOR}`
);

export function agentStreamPiCardId(timestamp: number, card: string): string {
  return `${PI_CARD_ID_PREFIX}${timestamp}${PI_CARD_ID_SEPARATOR}${card}`;
}

/** Pi Envoy card ids use the host timestamp's JavaScript string form, including decimals and exponents. */
export function isAgentStreamPiCardId(id: string): boolean {
  return PI_CARD_ID.test(id);
}

export const AGENT_STREAM_SOURCE_HEADING_SUFFIX = ":";

const PI_CARD_SOURCE = "Envoy message";
const PI_CARD_FROM = `${PI_CARD_SOURCE} from `;
const PI_CARD_HEADING_END = `${AGENT_STREAM_SOURCE_HEADING_SUFFIX}\n\n`;
const PI_CARD_BARE_HEADING = `${PI_CARD_SOURCE}${AGENT_STREAM_SOURCE_HEADING_SUFFIX}`;
const PI_CARD_BARE_PREFIX = `${PI_CARD_SOURCE}${PI_CARD_HEADING_END}`;

/** The heading an Envoy card is shown under on every host, `Envoy message from <sender>`, or
 *  `Envoy message` for a card that names nobody; a frame writes it with the source heading's
 *  suffix (`AGENT_STREAM_SOURCE_HEADING_SUFFIX`). */
export function agentStreamCardOrigin(sender: string | undefined): string {
  return sender === undefined ? PI_CARD_SOURCE : `${PI_CARD_FROM}${sender}`;
}

export function formatAgentStreamPiCardText(from: string | undefined, body: string): string {
  return `${agentStreamCardOrigin(from)}${PI_CARD_HEADING_END}${body}`;
}

/** A card with no heading in its first text part uses the whole part as its body. */
export function splitAgentStreamPiCardText(text: string): { heading: string; body: string } {
  if (text.startsWith(PI_CARD_FROM)) {
    const end = text.indexOf(PI_CARD_HEADING_END, PI_CARD_FROM.length);
    if (end !== -1) {
      return {
        heading: text.slice(0, end + AGENT_STREAM_SOURCE_HEADING_SUFFIX.length),
        body: text.slice(end + PI_CARD_HEADING_END.length),
      };
    }
  }
  return {
    heading: PI_CARD_BARE_HEADING,
    body: text.startsWith(PI_CARD_BARE_PREFIX) ? text.slice(PI_CARD_BARE_PREFIX.length) : text,
  };
}

/** A Dispatch message an Envoy card delivered, as the frame that delivers it carries it
 *  (`AgentStreamMessage.sender`). */
export interface AgentStreamDeliveredMessage {
  /** Who wrote it, as the card recorded them at delivery. */
  readonly sender: string;
  /** Its body as the card holds it: the stored body alone, or the part its event carried. */
  readonly body: string;
  /** What the frame carries after the body, each a part of its own: the card's notes (`note: …`,
   *  `body_note: …`) and a placeholder for each picture the card carries. */
  readonly notes: readonly string[];
}

/** The heading a frame that delivers a Dispatch message names its sender by, which a viewer shows
 *  the card under: `Envoy message from <sender>:`. */
export function agentStreamDeliveredHeading(sender: string): string {
  return `${agentStreamCardOrigin(sender)}${AGENT_STREAM_SOURCE_HEADING_SUFFIX}`;
}

/** The text parts of a frame that delivers `message`: the heading naming its sender, its body,
 *  then each of its notes. The body is always the second part, an empty one included, so a reader
 *  never takes a note or a picture for it (`readAgentStreamDeliveredMessage`). */
export function formatAgentStreamDeliveredMessage(message: AgentStreamDeliveredMessage): string[] {
  return [agentStreamDeliveredHeading(message.sender), message.body, ...message.notes];
}

/** The delivered message a frame's message carries, read as `formatAgentStreamDeliveredMessage`
 *  writes it, or undefined for a message that names no sender or whose first text part is not the
 *  heading naming that sender. */
export function readAgentStreamDeliveredMessage(
  message: Pick<AgentStreamMessage, "parts" | "sender">
): AgentStreamDeliveredMessage | undefined {
  const { sender } = message;
  if (sender === undefined) return undefined;
  const [heading, body = "", ...notes] = message.parts.flatMap((part) =>
    part.type === "text" ? [part.text] : []
  );
  return heading === agentStreamDeliveredHeading(sender) ? { body, notes, sender } : undefined;
}

export interface AgentStreamMessage {
  /** `e:` is reserved for runtime events. Pi Envoy cards use `c<timestamp>:<card>`. */
  readonly id: string;
  readonly role: "user" | "assistant";
  /**
   * The message's place in the conversation, in epoch milliseconds. A publisher makes it rise in
   * its transcript's order: a row stands at its own time or a millisecond after the row before it,
   * whichever is later, so a queued user message or card written after newer turns stands after
   * them. A row the transcript does not hold yet stands after the rows it holds, and moves to the
   * place its write gives it; a row the transcript holds that takes a place only once its host
   * reports it, and is reported after the publisher has read past it, stands within the millisecond
   * after the row before it; a row the host never writes stands within the millisecond before the
   * place a written row of its time would take. A current publisher puts no two rows at one place.
   * Viewers draw this time and sort by it alone.
   */
  readonly at: number;
  /** Optional history tie-breaker in `AGENT_STREAM_HISTORY_TIE_PATTERN` format, compared bytewise
   *  at the same position. Readers ignore absent or unrecognized ties, not the enclosing frame.
   *  The tie does not change the message's identity. */
  readonly historyTie?: string;
  /** A runtime event's first text part is its source heading (`<origin>:`); later parts carry the
   *  body. A Pi Envoy card puts `Envoy message:` or `Envoy message from <sender>:` at the start of
   *  its first text part, then a blank line and the body. A card that delivers a Dispatch message
   *  (`sender`) is written and read by one pair, `formatAgentStreamDeliveredMessage` and
   *  `readAgentStreamDeliveredMessage`. */
  readonly parts: readonly AgentStreamPart[];
  readonly streaming: boolean;
  /**
   * The Dispatch message this user message delivered: a person's direct message the session took
   * as its user's own turn (`packages/pi-envoy/README.md`, "A person's message from Dispatch",
   * says which turns go untagged), or any Dispatch message the session took as an Envoy card
   * (`sender`). A viewer checks the words against its own stored copy before it draws the stored
   * message in this one's place.
   */
  readonly dispatchMessageId?: string;
  /**
   * Who wrote the Dispatch message an Envoy card delivered, as the card recorded them at delivery.
   * Set on such a card alone, beside `dispatchMessageId`; a person's own turn carries none. Its
   * parts are that message as `formatAgentStreamDeliveredMessage` writes it, whose body is the
   * stored body alone, or, where the session could not read a body its event carried in part, that
   * part, which is the server's own cut (`dispatchEventBody`). An older viewer ignores the field
   * and shows the parts as they are.
   */
  readonly sender?: string;
  /**
   * `provider/model` that produced this assistant turn (e.g. `anthropic/claude-opus-5`), read off
   * the host's own assistant message (LEGION-548). Absent on a user message, and on an assistant
   * message whose publishing host carries no model identity it can report (an adapter with no
   * access to it, or a build older than this field).
   */
  readonly model?: string;
  /** The images the message holds, each with a cursor for its bytes, at most
   *  `AGENT_STREAM_TOOL_LIMITS.images`, in the message's order; its parts carry a placeholder for
   *  each, as an older viewer shows them. */
  readonly images?: readonly AgentStreamImage[];
  /** The images past `images`' cap, left out. */
  readonly imagesOmitted?: number;
  /** On a runtime event (an `e:` id), what kind of event its runtime's record says it is: a
   *  `compaction`, whose body is the summary the runtime kept, which a viewer draws as a divider,
   *  or a `notice`, the default. A viewer that does not know the field draws the event as before. */
  readonly eventKind?: AgentStreamEventKind;
}

export type AgentStreamEventKind = "notice" | "compaction";

export function readAgentStreamEventKind(value: unknown): AgentStreamEventKind | undefined {
  return value === "notice" || value === "compaction" ? value : undefined;
}

export interface AgentStreamToolResult {
  readonly toolCallId: string;
  readonly toolName: string;
  readonly at: number;
  readonly output: string;
  readonly isError: boolean;
  /** How the call stands now: `completed` or `failed`, as `isError` says, or `incomplete` for a
   *  call whose session process ended before the work it started did. It is `in_progress` while
   *  the runtime's own record says the work the call started still runs (a job the call put in
   *  the background), and a later frame of the same result, under a higher `seq`, carries the
   *  status the runtime's record of the work's end gives. */
  readonly status?: AgentStreamToolStatus;
  /** Epoch ms on the session's clock when the call ended. */
  readonly endedAt?: number;
  /** What only the result says, by the call's kind. */
  readonly view?: AgentStreamToolResultView;
  /** The images the result holds, as on a message. */
  readonly images?: readonly AgentStreamImage[];
  /** As on a message. */
  readonly imagesOmitted?: number;
}

/**
 * One slash command a person can send the session from Dispatch (LEGION-394). The session runs a
 * Send or Aside that starts with `/name` as typed input, as its own terminal would, and lists what
 * its terminal picker offers, in that picker's order, each name once: `builtin`, a built-in its
 * host can run headless, or one only the terminal's own interface runs (`/new`, `/resume`), listed
 * with `terminalOnly`, which gets the session's reply that it did not run; `extension`, a command
 * an extension registered; `prompt`, a TypeScript custom command, an MCP prompt, a markdown file
 * command (`commands/*.md`) or a prompt template (`prompts/*.md`), each expanded into the person's
 * user message; and `skill`, a skill (`skill:<name>`).
 */
export interface AgentStreamCommand {
  /** The command without its slash: `compact`, `skill:dispatch`; see `isTypableCommandName`. */
  readonly name: string;
  readonly description?: string;
  readonly source: "builtin" | "extension" | "prompt" | "skill";
  readonly terminalOnly?: true;
}

/** Whether `name` is a command name a person can type after the slash: one non-empty token, with
 *  no whitespace and no control character. The session lists only such names, and a viewer
 *  refuses a list holding any other. */
export function isTypableCommandName(name: string): boolean {
  return /^[^\s\p{Cc}]+$/u.test(name);
}

/**
 * The model and thinking level the session runs now, as its own `/model` and `/effort` report them:
 * the whole state each time it changes, kept in every replay after any `turn` frame and before
 * the context slot and `commands`. A person switches by sending `/model <provider/id>`
 * or `/effort <level>`, which the session runs as typed input. This frame only shows the result.
 */
export interface AgentStreamSettingsReported {
  readonly v: typeof AGENT_STREAM_PROTOCOL;
  readonly kind: "settings";
  readonly seq: number;
  readonly reported: true;
  /** The current model as `provider/id`, exactly as the host names it; absent when the session has
   *  no model selected. */
  readonly model?: string;
  /** Every model the session lists as available to it, each `provider/id`, in the host's
   *  `getAvailableModels()` order. Never cut and never truncated: a pick sends the exact id. */
  readonly models: readonly string[];
  /**
   * Null when the current model has no adjustable thinking (the host offers no effort selector).
   * `level` is the configured level `/effort` reports, null when the model's default applies;
   * `levels` are the selectors `/effort` offers for the current model, in the host's order.
   */
  readonly thinking: {
    readonly level: string | null;
    readonly levels: readonly string[];
  } | null;
}

/**
 * A session whose plugin can report its settings but cannot read them from its host: the host has
 * no `AgentRegistry` export, lists no live session under this id, or lacks one of the getters.
 * A session that sends no `settings` frame at all runs a plugin older than the frame.
 */
export interface AgentStreamSettingsUnreported {
  readonly v: typeof AGENT_STREAM_PROTOCOL;
  readonly kind: "settings";
  readonly seq: number;
  readonly reported: false;
}

export type AgentStreamSettings = AgentStreamSettingsReported | AgentStreamSettingsUnreported;

/** Announces the active chain on the frames subject, including when the chain is empty.
 *  `id` is stable across publisher restarts. `seq` orders announcements, not identities. */
export interface AgentStreamConversationFrame {
  readonly v: typeof AGENT_STREAM_PROTOCOL;
  readonly kind: "conversation";
  readonly seq: number;
  readonly id: string;
  /** This publisher observed a replacement rather than just taking up an existing chain. */
  readonly changed?: true;
}

/**
 * Sent only on the live frames subject, on the first arm of a transcript attachment or after
 * keeping more records while unwatched. `seq` is the attachment's sequence or the last such
 * record's sequence, not a transcript restore sequence. A new attachment can follow a process
 * that left unpublished turns on disk. The viewer can ask for a bounded replay and page from it.
 */
export interface AgentStreamReplayNeededFrame {
  readonly v: typeof AGENT_STREAM_PROTOCOL;
  readonly kind: "replay-needed";
  readonly seq: number;
}

/**
 * The latest turn state for this session. The session sends it at start, at each turn's start and
 * end, and when its stop ability changes. The frame opens the replay's tail, before settings,
 * context and commands. Read the state with the highest `seq`.
 */
export type AgentStreamTurnFrame = {
  readonly v: typeof AGENT_STREAM_PROTOCOL;
  readonly kind: "turn";
  readonly seq: number;
} & (
  | { readonly running: true; readonly turnId: string }
  | { readonly running: false; readonly turnId?: never }
) &
  (
    | { readonly stoppable: true; readonly reason?: never }
    | { readonly stoppable: false; readonly reason: string }
  );

/**
 * A conversation or state frame. Live and replay frames use the session's own `seq` counter,
 * monotonic across the session's processes too: a session relaunched with `--resume` numbers its
 * frames above what the page already applied. The publisher seeds it from its clock
 * (milliseconds × 1,000), so that holds while a process averages under
 * 1,000 frames a millisecond and the clock does not run back across a relaunch. Frames for one
 * message arrive in any order the host's concurrent handlers produce them, so a viewer applies a
 * frame only when its `seq` beats the one it already holds for that id.
 * A history page may use a lower sequence for a transcript-only copy, which must not replace
 * the version already held by a viewer.
 * Output frames can also carry epoch milliseconds for live timing: the session's `publishedAt`
 * and Dispatch's `relayedAt`. Neither changes the message's own `at` or how frames are applied.
 */
export type AgentStreamFrame =
  | {
      readonly v: typeof AGENT_STREAM_PROTOCOL;
      readonly kind: "message";
      readonly seq: number;
      /** The latest conversation-cleared seq, so a replacement can arrive before its marker. */
      readonly conversationSeq?: number;
      readonly message: AgentStreamMessage;
      readonly publishedAt?: number;
      readonly relayedAt?: number;
    }
  | {
      readonly v: typeof AGENT_STREAM_PROTOCOL;
      readonly kind: "tool-result";
      readonly seq: number;
      /** As on a message frame. */
      readonly conversationSeq?: number;
      readonly result: AgentStreamToolResult;
      readonly publishedAt?: number;
      readonly relayedAt?: number;
    }
  /** Replaces the conversation on the same subject. Only conversation frames newer than this
   *  fence belong to the replacement; header state is unaffected. Older viewers ignore it. */
  | {
      readonly v: typeof AGENT_STREAM_PROTOCOL;
      readonly kind: "conversation-cleared";
      readonly seq: number;
    }
  | AgentStreamConversationFrame
  | AgentStreamTurnFrame
  | AgentStreamSettings
  /**
   * The slash commands the session takes from Dispatch, the whole list each time it changes, and
   * the last frame of a replay. A host without `sendUserInput` sends none, and a viewer then offers
   * no completion. A host that has the method can still answer `unavailable` in a guest or embedder;
   * its list remains useful, and that pick gets the session's refusal reply.
   */
  | {
      readonly v: typeof AGENT_STREAM_PROTOCOL;
      readonly kind: "commands";
      readonly seq: number;
      readonly commands: readonly AgentStreamCommand[];
    }
  /**
   * The session's newest to-do list, whole, each time it changes, kept in every replay that names
   * it (`AgentStreamControlMessage.frames`) after `context` and before `commands`, so a viewer pins
   * the current plan after a reload even when the list's last update is older than the replay. An
   * empty list is the runtime's own clearing of it. An older viewer gets it only live, and drops a
   * frame of a kind it does not know.
   */
  | {
      readonly v: typeof AGENT_STREAM_PROTOCOL;
      readonly kind: "plan";
      readonly seq: number;
      readonly plan: AgentStreamPlan;
      /** The call whose update this is, where a call made it. */
      readonly toolCallId?: string;
    }
  /**
   * The subagents the session started, newest last, each time one changes, kept in every replay
   * that names it, after `plan`: a child that still runs stays pinned after a reload even when
   * the call that started it is older than the replay. A list past its cap leaves out finished
   * children, oldest first, before any child that still runs (`capAgentStreamSubagents`), keeps
   * its order, and counts what it left out in `omitted`.
   */
  | {
      readonly v: typeof AGENT_STREAM_PROTOCOL;
      readonly kind: "subagents";
      readonly seq: number;
      readonly subagents: readonly AgentStreamSubagent[];
      /** The children the session started that `subagents` leaves out. */
      readonly omitted?: number;
    }
  /**
   * How much of its context window the session fills now, as the host's own `getContextUsage()`
   * reports it (INFRA-812). The publisher sends it after each message of a turn, at each turn
   * start and after a compaction, at most one time in each of its own intervals, and keeps in
   * every replay the newest reading or the `context-cleared` frame, whichever came last. The frame
   * carries the two figures, and may carry the number of the interval it went out in; the share
   * the figures make is the viewer's to draw.
   *
   * They travel in a frame of their own rather than beside the model on `settings` because a
   * viewer drops a whole frame whose fields do not validate, and a bad figure here would take
   * the model picker and the thinking level down with it.
   */
  | {
      readonly v: typeof AGENT_STREAM_PROTOCOL;
      readonly kind: "context";
      readonly seq: number;
      /** Context tokens the conversation holds now, as the host estimates them. */
      readonly tokens: number;
      /**
       * The current model's context window, in tokens. Always above zero: a session whose host
       * reports no window sends `context-cleared` instead.
       */
      readonly contextWindow: number;
      /**
       * The number of the publisher's interval this reading went out in, absent from a publisher
       * older than it, as are `at` and `readAt`. The session's first frame is the one after the
       * last it numbered; a reading the interval held back goes out when that interval is up,
       * numbered the next; a reading that goes out at once is numbered on by every whole interval
       * since the last one opened, so an interval that sent nothing is a number no frame carries.
       * No viewer reads the three: they are the session's own record of when it read and
       * published, which its frames' order can be checked against with no clock of the reader's.
       */
      readonly interval?: number;
      /** Epoch ms on the session's clock: when the reading went out under `interval`, which for
       *  a reading the interval held back is the moment that interval was up. */
      readonly at?: number;
      /** Epoch ms on the session's clock: when the reading was taken. */
      readonly readAt?: number;
    }
  /**
   * The session reports no context window now: its host answers no usage, or a window of zero
   * (INFRA-4325). A viewer draws no ring and no figure. The frame shares the `context` frame's
   * slot, and a viewer applies whichever of the two carries the higher `seq`. A viewer that
   * predates it drops it: a page built before it drops a frame of a kind it does not know. The
   * answer of no window goes through the publisher's interval as a reading does, and the frame
   * may carry the same record of it, `interval`, `at` and `readAt`, as the `context` frame does.
   */
  | {
      readonly v: typeof AGENT_STREAM_PROTOCOL;
      readonly kind: "context-cleared";
      readonly seq: number;
      /** As on the `context` frame. */
      readonly interval?: number;
      /** As on the `context` frame. */
      readonly at?: number;
      /** As on the `context` frame. */
      readonly readAt?: number;
    };

/** What the relay asks a session for, and the ping that keeps it publishing. */
export interface AgentStreamControlMessage {
  readonly v: typeof AGENT_STREAM_PROTOCOL;
  readonly type: "replay" | "watch";
  /** On a replay, the state frames the viewer reads (`AGENT_STREAM_STATE_FRAMES`): the replay
   *  carries a `plan` or `subagents` frame only when its request names it. An older publisher
   *  ignores the field, and an older relay sends none. */
  readonly frames?: readonly AgentStreamStateFrameName[];
}

export const AGENT_STREAM_HISTORY_PROBE = "probe" as const;
export const AGENT_STREAM_HISTORY_CURSOR_BYTES = 256;

/** A page request on the control subject. It needs a reply subject and does not arm a viewer. */
export interface AgentStreamHistoryRequest {
  readonly v: typeof AGENT_STREAM_PROTOCOL;
  readonly type: "history";
  readonly before: string;
}

const historyCursorEncoder = new TextEncoder();

export function parseAgentStreamHistoryRequest(value: unknown): AgentStreamHistoryRequest | null {
  if (!isWireObject(value)) return null;
  const { v, type, before } = value;
  if (
    v !== AGENT_STREAM_PROTOCOL ||
    type !== "history" ||
    typeof before !== "string" ||
    before.length === 0 ||
    before.length > AGENT_STREAM_HISTORY_CURSOR_BYTES ||
    historyCursorEncoder.encode(before).length > AGENT_STREAM_HISTORY_CURSOR_BYTES
  ) {
    return null;
  }
  return { v, type, before };
}

/** A stop request on the control subject. It needs a reply subject and does not arm a viewer. */
export type AgentStreamInterrupt = {
  readonly v: typeof AGENT_STREAM_PROTOCOL;
  readonly type: "interrupt";
  readonly turnId: string;
};

/** A stop answer on the request's reply subject. It does not repeat the turn id. */
export type AgentStreamInterruptAnswer = { readonly v: typeof AGENT_STREAM_PROTOCOL } & (
  | { readonly outcome: "stopped"; readonly withdrawn: string[]; readonly reason?: never }
  | { readonly outcome: "nothing_to_stop"; readonly withdrawn?: never; readonly reason?: never }
  | { readonly outcome: "cannot_stop"; readonly withdrawn?: never; readonly reason: string }
);

function isWireObject(value: unknown): value is Record<string, unknown> {
  return typeof value === "object" && value !== null && !Array.isArray(value);
}

// Count code points, as Go counts runes. An ordinary ASCII value needs no scan.
function isBoundedStopText(value: unknown, limit: number): value is string {
  if (typeof value !== "string" || value.length === 0) return false;
  if (value.length <= limit) return true;
  if (value.length > limit * 2) return false;
  let chars = 0;
  for (const _ of value) {
    chars += 1;
    if (chars > limit) return false;
  }
  return true;
}

export function isAgentStreamTurnFrame(value: unknown): value is AgentStreamTurnFrame {
  if (
    !isWireObject(value) ||
    value["v"] !== AGENT_STREAM_PROTOCOL ||
    value["kind"] !== "turn" ||
    typeof value["seq"] !== "number" ||
    !Number.isSafeInteger(value["seq"]) ||
    value["seq"] < 1 ||
    typeof value["running"] !== "boolean" ||
    typeof value["stoppable"] !== "boolean"
  ) {
    return false;
  }
  return (
    (value["running"]
      ? isBoundedStopText(value["turnId"], AGENT_STREAM_LIMITS.turnIdChars)
      : !("turnId" in value)) &&
    (value["stoppable"]
      ? !("reason" in value)
      : isBoundedStopText(value["reason"], AGENT_STREAM_LIMITS.stopReasonChars))
  );
}

export function parseAgentStreamInterrupt(value: unknown): AgentStreamInterrupt | null {
  if (
    !isWireObject(value) ||
    value["v"] !== AGENT_STREAM_PROTOCOL ||
    value["type"] !== "interrupt" ||
    !isBoundedStopText(value["turnId"], AGENT_STREAM_LIMITS.turnIdChars)
  ) {
    return null;
  }
  return value as AgentStreamInterrupt;
}

function isWithdrawnMessageList(value: unknown): value is string[] {
  if (!Array.isArray(value) || value.length > AGENT_STREAM_LIMITS.withdrawnMessages) return false;
  for (const id of value) {
    if (typeof id !== "string") return false;
  }
  return true;
}

function isInterruptAnswer(value: unknown): value is AgentStreamInterruptAnswer {
  if (!isWireObject(value) || value["v"] !== AGENT_STREAM_PROTOCOL) return false;
  switch (value["outcome"]) {
    case "stopped":
      return !("reason" in value) && isWithdrawnMessageList(value["withdrawn"]);
    case "nothing_to_stop":
      return !("withdrawn" in value) && !("reason" in value);
    case "cannot_stop":
      return (
        !("withdrawn" in value) &&
        isBoundedStopText(value["reason"], AGENT_STREAM_LIMITS.stopReasonChars)
      );
    default:
      return false;
  }
}

export function parseAgentStreamInterruptAnswer(value: unknown): AgentStreamInterruptAnswer | null {
  return isInterruptAnswer(value) ? value : null;
}

/**
 * Whether the session is answering the relay on its control subject, sent as the stream's
 * `responder` event whenever the answer changes and once at the start of every connection.
 *
 * Nobody answering is not an empty history: the session's plugin predates the live view, or the
 * session is not running. Only the session itself can tell the two apart, and it does so by
 * replying at all, which every release that can stream does. The relay retries the replay on
 * each watch tick while nobody answers, so a session restarted onto a newer plugin turns this
 * true and delivers its history without the viewer reloading.
 */
export interface AgentStreamResponder {
  readonly v: typeof AGENT_STREAM_PROTOCOL;
  readonly responding: boolean;
}

/** What a session answers a replay request with: everything it still holds, oldest first. */
export interface AgentStreamReplay {
  readonly v: typeof AGENT_STREAM_PROTOCOL;
  readonly session_id: string;
  readonly frames: readonly AgentStreamFrame[];
  /** The active chain on this route. Older publishers omit it and their replays still merge. */
  readonly conversation?: AgentStreamConversationFrame;
  /** Omitted without a history source, null at the start, or a cursor for an older page. */
  readonly earlier?: string | null;
  /** Covers any queued `replay-needed` notice through this sequence, even if some turns need a page. */
  readonly unwatchedThrough?: number;
}

/** A session's answer on the request's reply subject, strictly before `before`, oldest first. */
export interface AgentStreamHistoryPage {
  readonly v: typeof AGENT_STREAM_PROTOCOL;
  readonly kind: "history";
  readonly session_id: string;
  readonly frames: readonly AgentStreamFrame[];
  /** Omitted when there is nothing older to request. */
  readonly earlier?: string;
}

/** A history page as a viewer reads it: its frames as sent, each read as the viewer reads a live
 *  frame, and the cursor of the page before it, where it names one. */
export interface AgentStreamHistoryPageRead {
  readonly frames: readonly unknown[];
  readonly earlier?: string;
}

/** The history page of `sessionID` that `value` holds, or undefined for any other shape, for
 *  another session's page, and for an image piece, which a viewer reads as no page of turns
 *  (`readAgentStreamImagePiece`). */
export function readAgentStreamHistoryPage(
  value: unknown,
  sessionID: string
): AgentStreamHistoryPageRead | undefined {
  if (
    !isWireObject(value) ||
    value["v"] !== AGENT_STREAM_PROTOCOL ||
    value["kind"] !== "history" ||
    value["session_id"] !== sessionID ||
    !Array.isArray(value["frames"]) ||
    "image" in value
  ) {
    return undefined;
  }
  const earlier = value["earlier"];
  return {
    frames: value["frames"],
    ...(typeof earlier === "string" && earlier !== "" ? { earlier } : {}),
  };
}

/**
 * Keeps up to `limit` UTF-16 code units without splitting a surrogate pair, then marks any cut.
 * Text ending with the marker stays unchanged if its length is at most `limit` plus the marker length.
 * Applying the same cap again therefore preserves its output.
 */
export function capAgentStreamText(text: string, limit: number): string {
  if (text.length <= limit) return text;
  if (
    text.length <= limit + AGENT_STREAM_TRUNCATION_SUFFIX.length &&
    text.endsWith(AGENT_STREAM_TRUNCATION_SUFFIX)
  ) {
    return text;
  }
  const code = text.codePointAt(limit - 1);
  const end = code !== undefined && code > 0xffff ? limit - 1 : limit;
  return text.slice(0, end) + AGENT_STREAM_TRUNCATION_SUFFIX;
}

/**
 * The body Dispatch's server puts on an event for `body`, and whether that is only its first
 * part: the server's own cut (`model.EventBody` in packages/envoy/internal/dispatch/model/model.go),
 * so a reader can tell a stored body's carried part from other words. A body of at most
 * `DISPATCH_EVENT_BODY_MAX` UTF-16 units rides whole. A longer one keeps that many units, less a
 * surrogate pair the bound falls inside, then is cut back to its last blank line, else its last
 * line break, where one stands after its first character. A JavaScript string counts UTF-16
 * units, as the server counts them; a stored body holds no lone surrogate.
 */
export function dispatchEventBody(body: string): { readonly body: string; readonly cut: boolean } {
  if (body.length <= DISPATCH_EVENT_BODY_MAX) return { body, cut: false };
  const before = body.charCodeAt(DISPATCH_EVENT_BODY_MAX - 1);
  const at = body.charCodeAt(DISPATCH_EVENT_BODY_MAX);
  const astride = before >= 0xd800 && before <= 0xdbff && at >= 0xdc00 && at <= 0xdfff;
  const head = body.slice(0, astride ? DISPATCH_EVENT_BODY_MAX - 1 : DISPATCH_EVENT_BODY_MAX);
  const blank = head.lastIndexOf("\n\n");
  if (blank > 0) return { body: head.slice(0, blank), cut: true };
  const line = head.lastIndexOf("\n");
  return { body: line > 0 ? head.slice(0, line) : head, cut: true };
}

/** The command a person's message says to run, or undefined for a message that is no command: the
 *  body whose first character is `!`, without that one character and trimmed, as the CLI's own
 *  bang handler trims it. A body that is a bare `!`, or a `!` and blank space, leaves no command
 *  at all: it is no command, and reaches the model as the prompt it is rather than starting an
 *  empty shell. */
export function shellCommandFrom(body: string): string | undefined {
  if (!body.startsWith("!")) return undefined;
  const command = body.slice(1).trim();
  return command === "" ? undefined : command;
}

/**
 * What a `!command`'s report puts between the person's own line and the rest of it: the output,
 * fenced, and how the command ended (dispatch://INFRA-812, R4). The session writes the report
 * (`shellCommandReport` in `packages/pi-envoy/src/typed-shell.ts`) and publishes it as the
 * person's own user message, because they ran the line and the host wrote nothing; the Agents
 * page reads it back to show the pair once rather than one under the other. The rule is spelt
 * here so neither side can drift from the other.
 */
export const SHELL_COMMAND_REPORT_SEPARATOR = "\n\n";

/** How many characters of a command's output a Dispatch report keeps. */
export const SHELL_OUTPUT_MAX = 8_000;

/** The reason used when the host has moved to another session, in reports and refusals. */
export const MOVED_SESSION_REASON = "this session is no longer the one open here.";

/** The reply a session posts on an accepted plain message when its relay closed before the host
 *  took it, so the message comes back for replay: no turn of that session follows it, and the
 *  Agents page reads it to stop waiting for that turn. */
export const MOVED_ACCEPTED_SEND_REPLY =
  "The session closed before the agent saw this message. The message can reach the agent if this session resumes.";

const EXIT_STATUS_PREFIX = "The command ended with exit status ";
const SIGNAL_PREFIX = "The command was killed by ";
const TIMEOUT_PREFIX = "The command was stopped after ";
const TIMEOUT_SUFFIX = " ms.";
const SPAWN_FAILURE_PREFIX = "The command could not start: ";
const STATUS_END = ".";
const LINE_BREAKS = /[\r\n\u2028\u2029]+/gu;

/** The sentences the session writes and the completed-report parser accepts. */
export const SHELL_COMMAND_REPORT_TEXT = {
  empty: "The command printed nothing.",
  cut: `The output was cut at ${SHELL_OUTPUT_MAX} characters.`,
  withheld: `The agent was not handed this output: ${MOVED_SESSION_REASON}`,
  stopped: "The command was stopped.",
  exitStatus: (code: number | null) => `${EXIT_STATUS_PREFIX}${code}${STATUS_END}`,
  signal: (signal: string) => `${SIGNAL_PREFIX}${signal}${STATUS_END}`,
  timeout: (limitMs: number) => `${TIMEOUT_PREFIX}${limitMs}${TIMEOUT_SUFFIX}`,
  spawnFailure: (detail: string) =>
    `${SPAWN_FAILURE_PREFIX}${detail.replace(LINE_BREAKS, " ")}${STATUS_END}`,
} as const;

/**
 * Whether `text` opens with the exact stored `!` body and a separator. This checks only the
 * prefix, including for refusals. Use `readShellCommandReport` to read a completed report.
 */
export function isShellCommandReport(text: string, body: string): boolean {
  return (
    body.startsWith("!") &&
    text.startsWith(body) &&
    text.startsWith(SHELL_COMMAND_REPORT_SEPARATOR, body.length)
  );
}

/** The part after the command line and separator, or undefined if the turn is not its report. */
export function shellCommandReportOutput(text: string, body: string): string | undefined {
  return isShellCommandReport(text, body)
    ? text.slice(body.length + SHELL_COMMAND_REPORT_SEPARATOR.length)
    : undefined;
}

const FENCE = /^(`{3,})\n/u;
const CUT_TRAILER = SHELL_COMMAND_REPORT_SEPARATOR + SHELL_COMMAND_REPORT_TEXT.cut;
const WITHHELD_TRAILER = SHELL_COMMAND_REPORT_SEPARATOR + SHELL_COMMAND_REPORT_TEXT.withheld;
const EXIT_STATUS_DETAIL = /^-?[1-9]\d*$/u;
const SIGNAL_DETAIL = /^SIG[A-Z0-9]+(?:[+-]\d+)?$/u;
const TIMEOUT_DETAIL = /^-?(?:\d+(?:\.\d+)?(?:e[+-]\d+)?|Infinity)$/u;

function matchesStatus(
  status: string,
  prefix: string,
  detail: RegExp,
  suffix = STATUS_END
): boolean {
  return (
    status.startsWith(prefix) &&
    status.endsWith(suffix) &&
    detail.test(status.slice(prefix.length, -suffix.length))
  );
}

/** A completed `!command` report, as `readShellCommandReport` reads it. */
export interface ShellCommandReport {
  /** Everything after the person's line and the separator: the fenced output and the sentences
   *  after it. */
  readonly report: string;
  /** What the command printed, the text inside the report's fence; absent for a command that
   *  printed nothing or never started. */
  readonly output?: string;
  /** The session's sentences after the output, in order, but for the exit status, which
   *  `exitCode` carries: that it printed nothing, that its output was cut, how else it ended (a
   *  signal, a stop, its time limit, a failure to start), and that the agent was not handed it. */
  readonly notes: readonly string[];
  /** The command's exit status: 0 for a report that names no ending, since the session writes
   *  none for a command that exited 0, else the status the report names; absent for an ending
   *  that is no exit. */
  readonly exitCode?: number;
}

/** The completed report `text` is for the person's stored `!` line `body`, or undefined for a
 *  refusal, any other reply, and a report that does not have the shape the session writes. */
export function readShellCommandReport(text: string, body: string): ShellCommandReport | undefined {
  const report = shellCommandReportOutput(text, body);
  if (report === undefined || shellCommandFrom(body) === undefined) return undefined;
  const notes: string[] = [];
  const fence = FENCE.exec(report)?.[1];
  let output: string | undefined;
  let end: number;
  if (fence === undefined) {
    if (!report.startsWith(SHELL_COMMAND_REPORT_TEXT.empty)) return undefined;
    end = SHELL_COMMAND_REPORT_TEXT.empty.length;
    notes.push(SHELL_COMMAND_REPORT_TEXT.empty);
  } else {
    // The writer chooses a fence longer than any backtick run in the output. Its first
    // reappearance must close the block on its own line after nonempty output.
    const close = report.indexOf(fence, fence.length + 1);
    if (close <= fence.length + 2 || report[close - 1] !== "\n") return undefined;
    output = report.slice(fence.length + 1, close - 1);
    end = close + fence.length;
  }

  let tail = report.slice(end);
  const withheld = tail.endsWith(WITHHELD_TRAILER);
  if (withheld) tail = tail.slice(0, -WITHHELD_TRAILER.length);
  const cut = tail.startsWith(CUT_TRAILER);
  if (cut) {
    tail = tail.slice(CUT_TRAILER.length);
    notes.push(SHELL_COMMAND_REPORT_TEXT.cut);
  }
  let exitCode: number | undefined;
  if (tail === "") {
    exitCode = 0;
  } else {
    if (!tail.startsWith(SHELL_COMMAND_REPORT_SEPARATOR)) return undefined;
    const status = tail.slice(SHELL_COMMAND_REPORT_SEPARATOR.length);
    const code = matchesStatus(status, EXIT_STATUS_PREFIX, EXIT_STATUS_DETAIL)
      ? Number(status.slice(EXIT_STATUS_PREFIX.length, -STATUS_END.length))
      : undefined;
    if (!cut && fence === undefined && status.startsWith(SPAWN_FAILURE_PREFIX)) {
      // A command that never started has no output to fence or cut, and its error is one line.
      if (!status.endsWith(STATUS_END) || status.search(LINE_BREAKS) !== -1) return undefined;
      notes.push(status);
    } else if (code !== undefined && Number.isSafeInteger(code)) {
      exitCode = code;
    } else if (
      code !== undefined ||
      status === SHELL_COMMAND_REPORT_TEXT.stopped ||
      matchesStatus(status, SIGNAL_PREFIX, SIGNAL_DETAIL) ||
      matchesStatus(status, TIMEOUT_PREFIX, TIMEOUT_DETAIL, TIMEOUT_SUFFIX)
    ) {
      notes.push(status);
    } else {
      return undefined;
    }
  }
  if (withheld) notes.push(SHELL_COMMAND_REPORT_TEXT.withheld);
  return {
    notes,
    report,
    ...(output === undefined ? {} : { output }),
    ...(exitCode === undefined ? {} : { exitCode }),
  };
}

/** The whole report after the original command and separator, including its Markdown fence and
 *  any trailers (`readShellCommandReport`'s `report`). */
export function completedShellOutput(text: string, body: string): string | undefined {
  return readShellCommandReport(text, body)?.report;
}
