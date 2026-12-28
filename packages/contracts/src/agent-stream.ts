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
import { readShellCommandReport } from "./shell-command-report";

export {
  isShellCommandReport,
  MOVED_SESSION_REASON,
  SHELL_COMMAND_REPORT_SEPARATOR,
  SHELL_COMMAND_REPORT_TEXT,
  SHELL_OUTPUT_MAX,
  shellCommandFrom,
  shellCommandReportOutput,
} from "./shell-command-report";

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

export type AgentStreamApprovalAck = "submitted" | "refused" | "unavailable";

type ApprovalPerson = { readonly kind: "person"; readonly name: string };

export interface AgentStreamApprovalDecision {
  readonly requestId: string;
  readonly turnId: string;
  readonly decision: "approve" | "deny";
  readonly reason?: string;
  readonly actor: ApprovalPerson;
}

export type AgentStreamToolApproval = {
  readonly id: string;
  readonly turnId: string;
  readonly toolCallId: string;
  readonly toolName: string;
  readonly input: unknown;
  readonly acceptsReason?: true;
} & (
  | { readonly state: "pending" | "cancelled" | "unknown"; readonly decider?: never; readonly reason?: never }
  | {
      readonly state: "approved" | "denied";
      readonly decider?: ApprovalPerson | { readonly kind: "terminal" };
      readonly reason?: string;
    }
);

export type AgentStreamPart =
  | { readonly type: "text"; readonly text: string }
  | { readonly type: "reasoning"; readonly text: string }
  | {
      readonly type: "tool-call";
      readonly toolCallId: string;
      readonly toolName: string;
      readonly argsText: string;
      readonly kind?: AgentStreamToolKind;
      readonly title?: string;
      readonly status?: AgentStreamToolStatus;
      readonly startedAt?: number;
      readonly view?: AgentStreamToolCallView;
      readonly approvals?: readonly AgentStreamToolApproval[];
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

export interface AgentStreamBackgroundJob {
  readonly jobId?: string;
  readonly toolName?: string;
  readonly status?: "completed" | "failed" | "cancelled";
  readonly durationMs?: number;
}

export function readAgentStreamBackgroundJob(value: unknown): AgentStreamBackgroundJob | undefined {
  if (typeof value !== "object" || value === null) return undefined;
  const { durationMs, jobId, status, toolName } = value as Record<string, unknown>;
  const job = {
    ...(typeof jobId === "string" && jobId.trim() !== "" && { jobId }),
    ...(typeof toolName === "string" && toolName.trim() !== "" && { toolName }),
    ...((status === "completed" || status === "failed" || status === "cancelled") &&
      ({ status } as const)),
    ...(typeof durationMs === "number" &&
      Number.isFinite(durationMs) &&
      durationMs >= 0 && { durationMs }),
  };
  return Object.keys(job).length === 0 ? undefined : job;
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
  readonly backgroundJobs?: readonly AgentStreamBackgroundJob[];
  readonly backgroundJobsTruncated?: true;
  readonly model?: string;
  readonly images?: readonly AgentStreamImage[];
  readonly imagesOmitted?: number;
  readonly eventKind?: AgentStreamEventKind;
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
  readonly status?: AgentStreamToolStatus;
  readonly endedAt?: number;
  readonly view?: AgentStreamToolResultView;
  readonly approvals?: readonly AgentStreamToolApproval[];
  readonly images?: readonly AgentStreamImage[];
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
  | {
      readonly v: typeof AGENT_STREAM_PROTOCOL;
      readonly kind: "plan";
      readonly seq: number;
      readonly plan: AgentStreamPlan;
      readonly toolCallId?: string;
    }
  | {
      readonly v: typeof AGENT_STREAM_PROTOCOL;
      readonly kind: "subagents";
      readonly seq: number;
      readonly subagents: readonly AgentStreamSubagent[];
      readonly omitted?: number;
      readonly runningOmitted?: number;
    }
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
  readonly frames?: readonly AgentStreamStateFrameName[];
  readonly approvals?: true;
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

function isApprovalPerson(actor: unknown): actor is ApprovalPerson {
  return isWireObject(actor) && actor["kind"] === "person" &&
    typeof actor["name"] === "string" && actor["name"].trim() !== "";
}

export function parseAgentStreamApprovalDecision(
  value: unknown,
  sessionId: string
): AgentStreamApprovalDecision | null {
  if (!isWireObject(value) || value["v"] !== AGENT_STREAM_PROTOCOL ||
      value["type"] !== "tool-approval" || value["sessionId"] !== sessionId) return null;
  const { actor, decision, requestId, turnId, reason } = value;
  if (!isApprovalPerson(actor) || (decision !== "approve" && decision !== "deny") ||
      typeof requestId !== "string" || !isBoundedStopText(requestId, AGENT_STREAM_LIMITS.turnIdChars) ||
      typeof turnId !== "string" || !isBoundedStopText(turnId, AGENT_STREAM_LIMITS.turnIdChars) ||
      (reason !== undefined && (decision !== "deny" || typeof reason !== "string"))) return null;
  return { actor, decision, requestId, turnId, ...(reason === undefined ? {} : { reason }) };
}

export function readAgentStreamApprovals(value: unknown): readonly AgentStreamToolApproval[] | undefined {
  if (!Array.isArray(value) || value.length === 0) return undefined;
  const ids = new Set<string>();
  for (const item of value) {
    if (!isWireObject(item)) return undefined;
    const { id, turnId, toolCallId, toolName, state, input, decider, acceptsReason, reason } = item;
    if (typeof id !== "string" || id === "" || ids.has(id) ||
        typeof turnId !== "string" || turnId === "" ||
        typeof toolCallId !== "string" || toolCallId === "" ||
        typeof toolName !== "string" || toolName === "" || input === undefined ||
        (acceptsReason !== undefined && acceptsReason !== true)) return undefined;
    ids.add(id);
    if (state === "approved" || state === "denied") {
      if (decider !== undefined && !isApprovalPerson(decider) &&
          !(isWireObject(decider) && decider["kind"] === "terminal")) return undefined;
      if (reason !== undefined && (typeof reason !== "string" || state !== "denied")) return undefined;
    } else if ((state !== "pending" && state !== "cancelled" && state !== "unknown") ||
               decider !== undefined || reason !== undefined) return undefined;
  }
  return value;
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
  readonly dispatchCards?: true;
}

export interface AgentStreamHistoryPage {
  readonly v: typeof AGENT_STREAM_PROTOCOL;
  readonly kind: "history";
  readonly session_id: string;
  readonly frames: readonly AgentStreamFrame[];
  readonly earlier?: string;
}

export interface AgentStreamHistoryPageRead {
  readonly frames: readonly unknown[];
  readonly earlier?: string;
}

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

export const MOVED_ACCEPTED_SEND_REPLY =
  "The session closed before the agent saw this message. The message can reach the agent if this session resumes.";

export function completedShellOutput(text: string, body: string): string | undefined {
  return readShellCommandReport(text, body)?.report;
}
