import type {
  AgentStreamToolCallView,
  AgentStreamToolEnd,
  AgentStreamToolKind,
  AgentStreamToolResultView,
  AgentStreamToolStatus,
} from "./agent-stream-tools";
import { DISPATCH_EVENT_BODY_MAX } from "./dispatch-tools-constants";
import type { TranscriptSources } from "./transcript-sources";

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

export const AGENT_STREAM_INTERRUPT_ANSWER_MS = 5_000;

export const AGENT_STREAM_INTERRUPT_LATE_ANSWER_MS = 60_000;

export const AGENT_STREAM_LIMITS = {
  partChars: 16_000,
  toolChars: 8_000,
  toolTitleChars: 200,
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
  images: 16,
  imageTypeChars: 100,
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
      readonly kind?: AgentStreamToolKind;
      readonly status?: AgentStreamToolStatus;
      readonly startedAt?: number;
      readonly view?: AgentStreamToolCallView;
      readonly toolCallId: string;
      readonly toolName: string;
      readonly argsText: string;
      readonly title?: string;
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

export type AgentStreamSendState = { readonly at: number } & (
  | { readonly name: "waiting" | "dropped" }
  | { readonly name: "refused"; readonly reason: string }
);

export interface AgentStreamAuthor {
  readonly kind: "user" | "session" | "system";
  readonly id: string;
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
  readonly author?: AgentStreamAuthor;
  readonly state?: AgentStreamSendState;
  readonly takeBackCursor?: string;
  readonly backgroundJobs?: readonly AgentStreamBackgroundJob[];
  readonly backgroundJobsTruncated?: true;
  readonly model?: string;
  readonly images?: readonly AgentStreamImage[];
  readonly imagesOmitted?: number;
  readonly eventKind?: AgentStreamEventKind;
  readonly failure?: AgentStreamFailure;
}

export interface AgentStreamFailure {
  readonly title: string;
  readonly words?: string;
}

function isFailureText(value: unknown): value is string {
  return (
    typeof value === "string" &&
    value.trim() !== "" &&
    value.length <= AGENT_STREAM_LIMITS.partChars + AGENT_STREAM_TRUNCATION_SUFFIX.length
  );
}

export function readAgentStreamFailure(value: unknown): AgentStreamFailure | undefined {
  if (typeof value !== "object" || value === null) return undefined;
  const { title, words } = value as Record<string, unknown>;
  if (!isFailureText(title)) return undefined;
  return isFailureText(words) ? { title, words } : { title };
}

export const AGENT_STREAM_EVENT_KINDS = ["notice", "compaction"] as const;
export type AgentStreamEventKind = (typeof AGENT_STREAM_EVENT_KINDS)[number];

export function readAgentStreamEventKind(value: unknown): AgentStreamEventKind | undefined {
  return AGENT_STREAM_EVENT_KINDS.find((kind) => kind === value);
}

export interface AgentStreamImage {
  readonly mimeType: string;
  readonly bytes: number;
  readonly cursor: string;
}

export interface AgentStreamToolResult {
  readonly toolCallId: string;
  readonly status?: AgentStreamToolEnd;
  readonly endedAt?: number;
  readonly view?: AgentStreamToolResultView;
  readonly toolName: string;
  readonly at: number;
  readonly output: string;
  readonly isError: boolean;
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
  readonly settable?: true;
  readonly model?: string;
  readonly models: readonly string[];
  readonly thinking: {
    readonly level: string | null;
    readonly levels: readonly string[];
  } | null;
  readonly transcriptSources?: TranscriptSources;
}

export interface AgentStreamSettingsUnreported {
  readonly v: typeof AGENT_STREAM_PROTOCOL;
  readonly kind: "settings";
  readonly seq: number;
  readonly reported: false;
  readonly transcriptSources?: TranscriptSources;
}

export type AgentStreamSettings = AgentStreamSettingsReported | AgentStreamSettingsUnreported;

export interface AgentStreamConversationFrame {
  readonly v: typeof AGENT_STREAM_PROTOCOL;
  readonly kind: "conversation";
  readonly seq: number;
  readonly id: string;
  readonly changed?: true;
  readonly transcriptSources?: TranscriptSources;
}

export interface AgentStreamReplayNeededFrame {
  readonly v: typeof AGENT_STREAM_PROTOCOL;
  readonly kind: "replay-needed";
  readonly seq: number;
  readonly transcriptSources?: TranscriptSources;
}

export type AgentStreamTurnFrame = {
  readonly v: typeof AGENT_STREAM_PROTOCOL;
  readonly kind: "turn";
  readonly seq: number;
  readonly silent?: true;
  readonly transcriptSources?: TranscriptSources;
} & (
  | { readonly running: true; readonly turnId: string; readonly idle?: never }
  | { readonly running: false; readonly turnId?: never; readonly idle?: true }
) &
  (
    | { readonly stoppable: true; readonly reason?: never }
    | { readonly stoppable: false; readonly reason: string }
  );

export const AGENT_STREAM_WORK_LIMITS = {
  planEntries: 100,
  subagents: 64,
  textChars: 500,
} as const;

export const AGENT_STREAM_PLAN_STATUSES = [
  "pending",
  "in_progress",
  "blocked",
  "completed",
  "abandoned",
] as const;
export type AgentStreamPlanStatus = (typeof AGENT_STREAM_PLAN_STATUSES)[number];

export interface AgentStreamPlanEntry {
  readonly content: string;
  readonly status: AgentStreamPlanStatus;
  readonly phase?: string;
  readonly blocker?: string;
}

export interface AgentStreamPlanFrame {
  readonly v: typeof AGENT_STREAM_PROTOCOL;
  readonly kind: "plan";
  readonly seq: number;
  readonly entries: readonly AgentStreamPlanEntry[];
  readonly omitted?: number;
  readonly kept?: true;
  readonly transcriptSources?: TranscriptSources;
}

export const AGENT_STREAM_SUBAGENT_STATES = [
  "pending",
  "running",
  "completed",
  "failed",
  "incomplete",
] as const;
export type AgentStreamSubagentState = (typeof AGENT_STREAM_SUBAGENT_STATES)[number];

export interface AgentStreamSubagent {
  readonly id: string;
  readonly title: string;
  readonly state: AgentStreamSubagentState;
  readonly agent?: string;
  readonly activity?: string;
  readonly startedAt?: number;
  readonly endedAt?: number;
  readonly toolCount?: number;
  readonly transcriptCursor?: string;
  readonly toolCallId?: string;
}

export interface AgentStreamSubagentsFrame {
  readonly v: typeof AGENT_STREAM_PROTOCOL;
  readonly kind: "subagents";
  readonly seq: number;
  readonly subagents: readonly AgentStreamSubagent[];
  readonly omitted?: number;
  readonly kept?: true;
  readonly transcriptSources?: TranscriptSources;
}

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
  | AgentStreamPlanFrame
  | AgentStreamSubagentsFrame
  | AgentStreamSettings
  | {
      readonly v: typeof AGENT_STREAM_PROTOCOL;
      readonly kind: "commands";
      readonly seq: number;
      readonly commands: readonly AgentStreamCommand[];
      readonly transcriptSources?: TranscriptSources;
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
      readonly transcriptSources?: TranscriptSources;
    }
  | {
      readonly v: typeof AGENT_STREAM_PROTOCOL;
      readonly kind: "context-cleared";
      readonly seq: number;
      readonly interval?: number;
      readonly at?: number;
      readonly readAt?: number;
      readonly transcriptSources?: TranscriptSources;
    };

export interface AgentStreamControlMessage {
  readonly v: typeof AGENT_STREAM_PROTOCOL;
  readonly type: "replay" | "watch";
}

export const AGENT_STREAM_HISTORY_PROBE = "probe" as const;
export const AGENT_STREAM_HISTORY_CURSOR_BYTES = 256;

export interface AgentStreamHistoryRequest {
  readonly v: typeof AGENT_STREAM_PROTOCOL;
  readonly type: "history";
  readonly before: string;
}

const historyCursorEncoder = new TextEncoder();

export function isAgentStreamHistoryCursor(value: unknown): value is string {
  return (
    typeof value === "string" &&
    value.length > 0 &&
    value.length <= AGENT_STREAM_HISTORY_CURSOR_BYTES &&
    historyCursorEncoder.encode(value).length <= AGENT_STREAM_HISTORY_CURSOR_BYTES
  );
}

export function parseAgentStreamHistoryRequest(value: unknown): AgentStreamHistoryRequest | null {
  if (!isWireObject(value)) return null;
  const { v, type, before } = value;
  if (v !== AGENT_STREAM_PROTOCOL || type !== "history" || !isAgentStreamHistoryCursor(before)) {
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
    (!("idle" in value) || (!value["running"] && value["idle"] === true)) &&
    (!("silent" in value) || value["silent"] === true) &&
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
  readonly reason?: "too_many_views";
}

export interface AgentStreamReplay {
  readonly v: typeof AGENT_STREAM_PROTOCOL;
  readonly session_id: string;
  readonly frames: readonly AgentStreamFrame[];
  readonly conversation?: AgentStreamConversationFrame;
  readonly earlier?: string | null;
  readonly unwatchedThrough?: number;
  readonly seq?: number;
  readonly transcriptSources?: TranscriptSources;
}

export interface AgentStreamHistoryPage {
  readonly v: typeof AGENT_STREAM_PROTOCOL;
  readonly kind: "history";
  readonly session_id: string;
  readonly frames: readonly AgentStreamFrame[];
  readonly earlier?: string;
  readonly image?: AgentStreamImagePieceData;
  readonly transcriptSources?: TranscriptSources;
}

export interface AgentStreamImagePieceData {
  readonly data: string;
  readonly next?: string;
}

export type AgentStreamImagePiece = Omit<AgentStreamHistoryPage, "frames" | "image"> & {
  readonly frames: readonly [];
  readonly image: AgentStreamImagePieceData;
};

const BASE64 = /^[A-Za-z0-9+/]*={0,2}$/u;

function isHistoryCursor(value: unknown): value is string {
  return (
    typeof value === "string" &&
    value.length > 0 &&
    historyCursorEncoder.encode(value).length <= AGENT_STREAM_HISTORY_CURSOR_BYTES
  );
}

function isImage(value: unknown): value is AgentStreamImage {
  if (!isWireObject(value)) return false;
  const { mimeType, bytes, cursor } = value;
  return (
    typeof mimeType === "string" &&
    mimeType.length > 0 &&
    mimeType.length <= AGENT_STREAM_LIMITS.imageTypeChars &&
    typeof bytes === "number" &&
    Number.isSafeInteger(bytes) &&
    bytes >= 0 &&
    isHistoryCursor(cursor)
  );
}

export function readAgentStreamImages(value: unknown): readonly AgentStreamImage[] | undefined {
  return Array.isArray(value) && value.length <= AGENT_STREAM_LIMITS.images && value.every(isImage)
    ? value
    : undefined;
}

export function readAgentStreamImagesOmitted(value: unknown): number | undefined {
  return typeof value === "number" && Number.isSafeInteger(value) && value > 0 ? value : undefined;
}

export function readAgentStreamImagePiece(
  value: unknown,
  sessionID: string
): AgentStreamImagePiece | undefined {
  if (
    !isWireObject(value) ||
    value["v"] !== AGENT_STREAM_PROTOCOL ||
    value["kind"] !== "history" ||
    value["session_id"] !== sessionID ||
    !Array.isArray(value["frames"]) ||
    value["frames"].length > 0 ||
    !isWireObject(value["image"])
  ) {
    return undefined;
  }
  const { data, next } = value["image"];
  return typeof data === "string" &&
    data.length % 4 === 0 &&
    BASE64.test(data) &&
    (next === undefined || isHistoryCursor(next))
    ? (value as unknown as AgentStreamImagePiece)
    : undefined;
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

function isWorkText(value: unknown): value is string {
  return (
    typeof value === "string" &&
    value.length <= AGENT_STREAM_WORK_LIMITS.textChars + AGENT_STREAM_TRUNCATION_SUFFIX.length
  );
}

function isWorkCount(value: unknown): boolean {
  return Number.isSafeInteger(value) && (value as number) >= 0;
}

function isWorkFrame(value: unknown, kind: "plan" | "subagents"): value is Record<string, unknown> {
  return (
    isWireObject(value) &&
    value["v"] === AGENT_STREAM_PROTOCOL &&
    value["kind"] === kind &&
    Number.isSafeInteger(value["seq"]) &&
    (value["omitted"] === undefined || isWorkCount(value["omitted"])) &&
    (value["kept"] === undefined || value["kept"] === true)
  );
}

function isPlanEntry(value: unknown): value is AgentStreamPlanEntry {
  if (!isWireObject(value)) return false;
  const { content, status, phase, blocker } = value;
  return (
    isWorkText(content) &&
    AGENT_STREAM_PLAN_STATUSES.some((known) => known === status) &&
    (phase === undefined || isWorkText(phase)) &&
    (blocker === undefined || isWorkText(blocker))
  );
}

export function isAgentStreamPlanFrame(value: unknown): value is AgentStreamPlanFrame {
  if (!isWorkFrame(value, "plan")) return false;
  const entries = value["entries"];
  return (
    Array.isArray(entries) &&
    entries.length <= AGENT_STREAM_WORK_LIMITS.planEntries &&
    entries.every(isPlanEntry)
  );
}

function isSubagent(value: unknown): value is AgentStreamSubagent {
  if (!isWireObject(value)) return false;
  const {
    id,
    title,
    state,
    agent,
    activity,
    startedAt,
    endedAt,
    toolCount,
    transcriptCursor,
    toolCallId,
  } = value;
  return (
    isWorkText(id) &&
    isWorkText(title) &&
    AGENT_STREAM_SUBAGENT_STATES.some((known) => known === state) &&
    (agent === undefined || isWorkText(agent)) &&
    (activity === undefined || isWorkText(activity)) &&
    (startedAt === undefined || Number.isFinite(startedAt)) &&
    (endedAt === undefined || Number.isFinite(endedAt)) &&
    (toolCount === undefined || isWorkCount(toolCount)) &&
    (transcriptCursor === undefined || isAgentStreamHistoryCursor(transcriptCursor)) &&
    (toolCallId === undefined || (toolCallId !== "" && isWorkText(toolCallId)))
  );
}

export function isAgentStreamSubagentsFrame(value: unknown): value is AgentStreamSubagentsFrame {
  if (!isWorkFrame(value, "subagents")) return false;
  const subagents = value["subagents"];
  return (
    Array.isArray(subagents) &&
    subagents.length <= AGENT_STREAM_WORK_LIMITS.subagents &&
    subagents.every(isSubagent)
  );
}

export function agentStreamSubagentEnded({ state }: Pick<AgentStreamSubagent, "state">): boolean {
  return state !== "pending" && state !== "running";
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

export function shellCommandFrom(body: string): string | undefined {
  if (!body.startsWith("!")) return undefined;
  const command = body.slice(1).trim();
  return command === "" ? undefined : command;
}

export const SHELL_COMMAND_REPORT_SEPARATOR = "\n\n";

export const SHELL_OUTPUT_MAX = 8_000;

export const MOVED_SESSION_REASON = "this session is no longer the one open here.";

export const MOVED_ACCEPTED_SEND_REPLY =
  "The session closed before the agent saw this message. The message can reach the agent if this session resumes.";

const EXIT_STATUS_PREFIX = "The command ended with exit status ";
const SIGNAL_PREFIX = "The command was killed by ";
const TIMEOUT_PREFIX = "The command was stopped after ";
const TIMEOUT_SUFFIX = " ms.";
const SPAWN_FAILURE_PREFIX = "The command could not start: ";
const STATUS_END = ".";
const LINE_BREAKS = /[\r\n\u2028\u2029]+/gu;

export const SHELL_COMMAND_REPORT_TEXT = {
  empty: "The command printed nothing.",
  cut: `The output was cut at ${SHELL_OUTPUT_MAX} characters.`,
  withheld: `The agent was not handed this output: ${MOVED_SESSION_REASON}`,
  stopped: "The command was stopped.",
  unknown: "The result of the command is not known.",
  exitStatus: (code: number | null) => `${EXIT_STATUS_PREFIX}${code}${STATUS_END}`,
  signal: (signal: string) => `${SIGNAL_PREFIX}${signal}${STATUS_END}`,
  timeout: (limitMs: number) => `${TIMEOUT_PREFIX}${limitMs}${TIMEOUT_SUFFIX}`,
  spawnFailure: (detail: string) =>
    `${SPAWN_FAILURE_PREFIX}${detail.replace(LINE_BREAKS, " ")}${STATUS_END}`,
} as const;

export function isShellCommandReport(text: string, body: string): boolean {
  return (
    body.startsWith("!") &&
    text.startsWith(body) &&
    text.startsWith(SHELL_COMMAND_REPORT_SEPARATOR, body.length)
  );
}

export function shellCommandReportOutput(text: string, body: string): string | undefined {
  return isShellCommandReport(text, body)
    ? text.slice(body.length + SHELL_COMMAND_REPORT_SEPARATOR.length)
    : undefined;
}

const FENCE = /^(`{3,})\n/u;
const CUT_TRAILER = SHELL_COMMAND_REPORT_SEPARATOR + SHELL_COMMAND_REPORT_TEXT.cut;
const WITHHELD_TRAILER = SHELL_COMMAND_REPORT_SEPARATOR + SHELL_COMMAND_REPORT_TEXT.withheld;
const EXIT_STATUS_DETAIL = /^-?[1-9]\d*$/u;
const SIGNAL_DETAIL = /^(?:SIG[A-Z0-9]+(?:[+-]\d+)?|[1-9]\d*)$/u;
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

export interface ShellCommandReport {
  readonly output?: string;
  readonly exitCode?: number;
  readonly notes: readonly string[];
}

export function readShellCommandReport(report: string): ShellCommandReport | undefined {
  if (report === SHELL_COMMAND_REPORT_TEXT.unknown) return { notes: [report] };
  const notes: string[] = [];
  const fence = FENCE.exec(report)?.[1];
  let output: string | undefined;
  let end: number;
  if (fence === undefined) {
    if (!report.startsWith(SHELL_COMMAND_REPORT_TEXT.empty)) return undefined;
    end = SHELL_COMMAND_REPORT_TEXT.empty.length;
    notes.push(SHELL_COMMAND_REPORT_TEXT.empty);
  } else {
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
    ...(output === undefined ? {} : { output }),
    ...(exitCode === undefined ? {} : { exitCode }),
  };
}

export function completedShellOutput(text: string, body: string): string | undefined {
  const output = shellCommandReportOutput(text, body);
  if (output === undefined || shellCommandFrom(body) === undefined) return undefined;
  return readShellCommandReport(output) === undefined ? undefined : output;
}
