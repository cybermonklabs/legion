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

export const AGENT_STREAM_WATCH_TTL_MS = 30_000;

export const AGENT_STREAM_WATCH_INTERVAL_MS = 10_000;

export const AGENT_STREAM_REPLAY_TIMEOUT_MS = 2_000;

export const AGENT_STREAM_REPLAY_WAIT_MS = (AGENT_STREAM_REPLAY_TIMEOUT_MS * 3) / 4;
export const AGENT_STREAM_INTERRUPT_ANSWER_MS = 5_000;

export const AGENT_STREAM_INTERRUPT_LATE_ANSWER_MS = 60_000;

export const AGENT_STREAM_LIMITS = {
  partChars: 16_000,
  toolChars: 8_000,
  modelChars: 200,
  historyMessages: 200,
  historyBytes: 512 * 1024,
  snapshotIntervalMs: 100,
  commands: 500,
  commandNameChars: 100,
  commandDescriptionChars: 200,
  turnIdChars: 200,
  stopReasonChars: 200,
  withdrawnMessages: 100,
} as const;

export const AGENT_STREAM_TRUNCATION_SUFFIX = "\n… truncated";

export const AGENT_STREAM_TRANSCRIPT_SEQ = 1;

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

export function isAgentStreamPiCardId(id: string): boolean {
  return PI_CARD_ID.test(id);
}

export const AGENT_STREAM_SOURCE_HEADING_SUFFIX = ":";

const PI_CARD_SOURCE = "Envoy message";
const PI_CARD_FROM = `${PI_CARD_SOURCE} from `;
const PI_CARD_HEADING_END = `${AGENT_STREAM_SOURCE_HEADING_SUFFIX}\n\n`;
const PI_CARD_BARE_HEADING = `${PI_CARD_SOURCE}${AGENT_STREAM_SOURCE_HEADING_SUFFIX}`;
const PI_CARD_BARE_PREFIX = `${PI_CARD_SOURCE}${PI_CARD_HEADING_END}`;

export function agentStreamCardOrigin(sender: string | undefined): string {
  return sender === undefined ? PI_CARD_SOURCE : `${PI_CARD_FROM}${sender}`;
}

export function formatAgentStreamPiCardText(from: string | undefined, body: string): string {
  return `${agentStreamCardOrigin(from)}${PI_CARD_HEADING_END}${body}`;
}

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

export interface AgentStreamDeliveredMessage {
  readonly sender: string;
  readonly body: string;
  readonly notes: readonly string[];
}

export function agentStreamDeliveredHeading(sender: string): string {
  return `${agentStreamCardOrigin(sender)}${AGENT_STREAM_SOURCE_HEADING_SUFFIX}`;
}

export function formatAgentStreamDeliveredMessage(message: AgentStreamDeliveredMessage): string[] {
  return [agentStreamDeliveredHeading(message.sender), message.body, ...message.notes];
}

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
  readonly id: string;
  readonly role: "user" | "assistant";
  readonly at: number;
  readonly historyTie?: string;
  readonly parts: readonly AgentStreamPart[];
  readonly streaming: boolean;
  readonly dispatchMessageId?: string;
  readonly sender?: string;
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
  /** On a runtime event about subagents (an end notice), the ids of the children it is about
   *  (`AgentStreamSubagent.id`), so a viewer ties it to their rows by id, never by its words. */
  readonly subagentIds?: readonly string[];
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

export interface AgentStreamCommand {
  readonly name: string;
  readonly description?: string;
  readonly source: "builtin" | "extension" | "prompt" | "skill";
  readonly terminalOnly?: true;
}

export function isTypableCommandName(name: string): boolean {
  return /^[^\s\p{Cc}]+$/u.test(name);
}

export interface AgentStreamSettingsReported {
  readonly v: typeof AGENT_STREAM_PROTOCOL;
  readonly kind: "settings";
  readonly seq: number;
  readonly reported: true;
  readonly model?: string;
  readonly models: readonly string[];
  readonly thinking: {
    readonly level: string | null;
    readonly levels: readonly string[];
  } | null;
}

export interface AgentStreamSettingsUnreported {
  readonly v: typeof AGENT_STREAM_PROTOCOL;
  readonly kind: "settings";
  readonly seq: number;
  readonly reported: false;
}

export type AgentStreamSettings = AgentStreamSettingsReported | AgentStreamSettingsUnreported;

export interface AgentStreamConversationFrame {
  readonly v: typeof AGENT_STREAM_PROTOCOL;
  readonly kind: "conversation";
  readonly seq: number;
  readonly id: string;
  readonly changed?: true;
}

export interface AgentStreamReplayNeededFrame {
  readonly v: typeof AGENT_STREAM_PROTOCOL;
  readonly kind: "replay-needed";
  readonly seq: number;
}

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

export type AgentStreamFrame =
  | {
      readonly v: typeof AGENT_STREAM_PROTOCOL;
      readonly kind: "message";
      readonly seq: number;
      readonly conversationSeq?: number;
      readonly message: AgentStreamMessage;
      readonly supersedes?: readonly string[];
      readonly publishedAt?: number;
      readonly relayedAt?: number;
    }
  | {
      readonly v: typeof AGENT_STREAM_PROTOCOL;
      readonly kind: "tool-result";
      readonly seq: number;
      readonly conversationSeq?: number;
      readonly result: AgentStreamToolResult;
      readonly publishedAt?: number;
      readonly relayedAt?: number;
    }
  | {
      readonly v: typeof AGENT_STREAM_PROTOCOL;
      readonly kind: "conversation-cleared";
      readonly seq: number;
    }
  | AgentStreamConversationFrame
  | AgentStreamTurnFrame
  | AgentStreamSettings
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
   * empty list is the runtime's own clearing of it, or the publisher's removal of a done list
   * (`agentStreamPlanDone`) when the session's next turn starts, so the frame holds only what a
   * viewer pins. An older viewer gets it only live, and drops a frame of a kind it does not know.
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
   * the call that started it is older than the replay. When the session's next turn starts, the
   * publisher removes each child whose end an earlier turn took (`agentStreamSubagentPinned`), so
   * the frame holds only what a viewer pins. A list past its cap leaves out finished children,
   * oldest first, before any child that still runs (`capAgentStreamSubagents`), keeps its order,
   * and counts what it left out in `omitted`.
   */
  | {
      readonly v: typeof AGENT_STREAM_PROTOCOL;
      readonly kind: "subagents";
      readonly seq: number;
      readonly subagents: readonly AgentStreamSubagent[];
      /** The children the session started that `subagents` leaves out. */
      readonly omitted?: number;
      /** Of `omitted`, those with no recorded end, which a viewer counts as running beside the
       *  ones `subagents` lists. A publisher that counts them sends it with every `omitted`, 0
       *  included; an older viewer ignores it. */
      readonly runningOmitted?: number;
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
      readonly tokens: number;
      readonly contextWindow: number;
      readonly interval?: number;
      readonly at?: number;
      readonly readAt?: number;
    }
  | {
      readonly v: typeof AGENT_STREAM_PROTOCOL;
      readonly kind: "context-cleared";
      readonly seq: number;
      readonly interval?: number;
      readonly at?: number;
      readonly readAt?: number;
    };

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

export type AgentStreamInterrupt = {
  readonly v: typeof AGENT_STREAM_PROTOCOL;
  readonly type: "interrupt";
  readonly turnId: string;
};

export type AgentStreamInterruptAnswer = { readonly v: typeof AGENT_STREAM_PROTOCOL } & (
  | { readonly outcome: "stopped"; readonly withdrawn: string[]; readonly reason?: never }
  | { readonly outcome: "nothing_to_stop"; readonly withdrawn?: never; readonly reason?: never }
  | { readonly outcome: "cannot_stop"; readonly withdrawn?: never; readonly reason: string }
);

function isWireObject(value: unknown): value is Record<string, unknown> {
  return typeof value === "object" && value !== null && !Array.isArray(value);
}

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

export interface AgentStreamResponder {
  readonly v: typeof AGENT_STREAM_PROTOCOL;
  readonly responding: boolean;
}

export interface AgentStreamReplay {
  readonly v: typeof AGENT_STREAM_PROTOCOL;
  readonly session_id: string;
  readonly frames: readonly AgentStreamFrame[];
  readonly conversation?: AgentStreamConversationFrame;
  readonly earlier?: string | null;
  readonly unwatchedThrough?: number;
  /** This session streams the card that delivers a person's Dispatch message as a `message` frame
   *  naming that message (`dispatchMessageId`). A replay that lacks it says nothing of the
   *  session's cards: such a session can take a message as a card that no frame shows. A viewer
   *  that does not know the field reads the replay as before. */
  readonly dispatchCards?: true;
}

export interface AgentStreamHistoryPage {
  readonly v: typeof AGENT_STREAM_PROTOCOL;
  readonly kind: "history";
  readonly session_id: string;
  readonly frames: readonly AgentStreamFrame[];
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

/** The reason used when the host has moved to another session, in reports and refusals. */
export const MOVED_SESSION_REASON = "this session is no longer the one open here.";

export const MOVED_ACCEPTED_SEND_REPLY =
  "The session closed before the agent saw this message. The message can reach the agent if this session resumes.";
