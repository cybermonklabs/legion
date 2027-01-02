import type { ThreadMessageLike } from "@assistant-ui/react";
import type {
  AgentStreamCommand,
  AgentStreamFrame,
  AgentStreamMessage,
  AgentStreamPlanFrame,
  AgentStreamSendState,
  AgentStreamSettings,
  AgentStreamSettingsReported,
  AgentStreamSubagentsFrame,
  AgentStreamToolResult,
  AgentStreamTurnFrame,
} from "@legion/contracts";
import {
  AGENT_STREAM_SOURCE_HEADING_SUFFIX,
  AGENT_STREAM_TRUNCATION_SUFFIX,
  type AgentStreamBackgroundJob,
  type AgentStreamEventKind,
  type AgentStreamImage,
  agentStreamDeliveredHeading,
  compareAgentStreamHistoryPosition,
  completedShellOutput,
  dispatchEventBody,
  isAgentStreamEventId,
  isAgentStreamHistoryTie,
  isAgentStreamPiCardId,
  readAgentStreamBackgroundJob,
  readAgentStreamDeliveredMessage,
  readAgentStreamEventKind,
  readAgentStreamFailure,
  readAgentStreamImages,
  readAgentStreamImagesOmitted,
  shellCommandFrom,
  splitAgentStreamPiCardText,
} from "@legion/contracts/agent-stream";
import {
  type AgentStreamToolCallView,
  type AgentStreamToolKind,
  type AgentStreamToolResultView,
  type AgentStreamToolStatus,
  readAgentStreamToolCallView,
  readAgentStreamToolKind,
  readAgentStreamToolResultStatus,
  readAgentStreamToolResultView,
  readAgentStreamToolStatus,
  readAgentStreamToolTime,
} from "@legion/contracts/agent-stream-tools";
import {
  comparableLines,
  PICTURE_PLACEHOLDER,
  pictureSyntax,
  trimmedLines,
} from "@legion/contracts/dispatch-text-rules";
import { isViewer } from "../refs/actor";
import { dispatchMetadata, type KeyedMessage } from "./dispatch-marks";
import { readRenderableFrame } from "./renderable-frame";
import { sendStateText } from "./send-status";
import {
  type CallSubagents,
  rememberedAfter,
  rememberList,
  rememberResults,
  resultSubagents,
  type SubagentMemory,
  withoutSubagents,
} from "./subagent-memory";

export type AgentStreamContextFrame = Extract<AgentStreamFrame, { kind: "context" }>;

type TranscriptFrame = Extract<AgentStreamFrame, { kind: "message" | "tool-result" }>;

export function transcriptKey(frame: TranscriptFrame): string {
  return frame.kind === "message" ? `m:${frame.message.id}` : `t:${frame.result.toolCallId}`;
}

export interface AgentConversation {
  readonly messages: readonly AgentStreamMessage[];
  readonly historyMessages?: ReadonlySet<string>;
  readonly cutOff?: ReadonlySet<AgentStreamMessage>;
  readonly results: Readonly<Record<string, AgentStreamToolResult>>;
  readonly commands: readonly AgentStreamCommand[] | undefined;
  readonly settings?: AgentStreamSettings;
  readonly context?: AgentStreamContextFrame;
  readonly turn?: AgentStreamTurnFrame;
  readonly plan?: AgentStreamPlanFrame;
  readonly subagents?: AgentStreamSubagentsFrame;
  readonly rememberedSubagents?: SubagentMemory | undefined;
  readonly applied: Readonly<Record<string, number>>;
}

export const EMPTY_CONVERSATION: AgentConversation = {
  applied: {},
  commands: undefined,
  messages: [],
  results: {},
};

function clearConversation(state: AgentConversation, fence: number): AgentConversation {
  if (fence <= (state.applied.conversation ?? 0)) return state;
  const cleared = resetStreamedTurns(state, fence);
  return { ...cleared, applied: { ...cleared.applied, conversation: fence } };
}

export function resetStreamedTurns(state: AgentConversation, boundary: number): AgentConversation {
  const { historyMessages: _earlier, ...header } = state;
  const applied = Object.fromEntries(
    Object.entries(state.applied).filter(
      ([key, seq]) => seq > boundary || (!key.startsWith("m:") && !key.startsWith("t:"))
    )
  );
  return {
    ...header,
    applied,
    rememberedSubagents: rememberedAfter(
      state.rememberedSubagents,
      state.subagents,
      boundary,
      (toolCallId) => Object.hasOwn(applied, `t:${toolCallId}`)
    ),
    messages: state.messages.filter(({ id }) => Object.hasOwn(applied, `m:${id}`)),
    results: Object.fromEntries(
      Object.entries(state.results).filter(([id]) => Object.hasOwn(applied, `t:${id}`))
    ),
  };
}

function readableHistoryTie({
  historyTie,
}: Pick<AgentStreamMessage, "historyTie">): string | undefined {
  return isAgentStreamHistoryTie(historyTie) ? historyTie : undefined;
}

type StreamOrderKey = Pick<AgentStreamMessage, "at" | "historyTie" | "id">;

export function compareMessages(left: StreamOrderKey, right: StreamOrderKey): number {
  const position = compareAgentStreamHistoryPosition(left, right, readableHistoryTie);
  if (position !== 0) return position;
  return (
    left.id.localeCompare(right.id) || (left.id < right.id ? -1 : left.id === right.id ? 0 : 1)
  );
}

export function liveFrame(
  value: unknown,
  afterSeq = 0
): Exclude<AgentStreamFrame, { kind: "conversation" }> | undefined {
  const frame = readRenderableFrame(value);
  if (frame === undefined) return undefined;
  if ((frame.kind === "message" || frame.kind === "tool-result") && frame.seq <= afterSeq) {
    return undefined;
  }
  return frame;
}

export function applyFrame(state: AgentConversation, frame: unknown): AgentConversation {
  const renderable = readRenderableFrame(frame);
  return renderable === undefined ? state : applyRenderableFrame(state, renderable);
}

function latestRowEach(frame: AgentStreamSubagentsFrame): AgentStreamSubagentsFrame {
  const last = new Map(frame.subagents.map(({ id }, index) => [id, index]));
  if (last.size === frame.subagents.length) return frame;
  return { ...frame, subagents: frame.subagents.filter(({ id }, index) => last.get(id) === index) };
}

const callsOf = new WeakMap<readonly AgentStreamMessage[], ReadonlySet<string>>();

function loadedCalls(messages: readonly AgentStreamMessage[]): ReadonlySet<string> {
  let calls = callsOf.get(messages);
  if (calls === undefined) {
    calls = new Set(
      messages.flatMap(({ parts }) =>
        parts.flatMap((part) => (part.type === "tool-call" ? [part.toolCallId] : []))
      )
    );
    callsOf.set(messages, calls);
  }
  return calls;
}

export function applyRenderableFrame(
  previous: AgentConversation,
  frame: Exclude<AgentStreamFrame, { kind: "conversation" }>
): AgentConversation {
  if (frame.kind === "conversation-cleared") return clearConversation(previous, frame.seq);
  const state =
    (frame.kind === "message" || frame.kind === "tool-result") &&
    frame.conversationSeq !== undefined
      ? clearConversation(previous, frame.conversationSeq)
      : previous;
  const cleared = state.applied.conversation ?? 0;
  if (frame.kind === "tool-result") {
    if (frame.seq <= cleared) return state;
    const { toolCallId } = frame.result;
    const key = `t:${toolCallId}`;
    const rememberedSubagents = rememberResults(state.rememberedSubagents, state.subagents, [
      [toolCallId, resultSubagents(frame.result)],
    ]);
    if ((state.applied[key] ?? 0) >= frame.seq) {
      return rememberedSubagents === state.rememberedSubagents
        ? state
        : { ...state, rememberedSubagents };
    }
    const result = withoutSubagents(frame.result);
    const onlySubagents =
      result !== frame.result &&
      JSON.stringify(result) === JSON.stringify(state.results[toolCallId]);
    return {
      ...state,
      applied: { ...state.applied, [key]: frame.seq },
      rememberedSubagents,
      results: onlySubagents ? state.results : { ...state.results, [toolCallId]: result },
    };
  }
  if (frame.kind === "commands") {
    const key = "commands";
    if ((state.applied[key] ?? 0) >= frame.seq) return state;
    return {
      ...state,
      applied: { ...state.applied, [key]: frame.seq },
      commands: frame.commands,
    };
  }
  if (frame.kind === "settings") {
    const key = "settings";
    if ((state.applied[key] ?? 0) >= frame.seq) return state;
    return {
      ...state,
      applied: { ...state.applied, [key]: frame.seq },
      settings: frame,
    };
  }
  if (frame.kind === "turn") {
    if (state.turn !== undefined && state.turn.seq >= frame.seq) return state;
    return { ...state, turn: frame };
  }
  if (frame.kind === "plan") {
    if (state.plan !== undefined && state.plan.seq >= frame.seq) return state;
    return { ...state, plan: frame };
  }
  if (frame.kind === "subagents") {
    if (state.subagents !== undefined && state.subagents.seq >= frame.seq) return state;
    const subagents = latestRowEach(frame);
    const loaded = loadedCalls(state.messages);
    const rememberedSubagents = rememberList(
      state.rememberedSubagents,
      state.subagents,
      subagents,
      (toolCallId) => loaded.has(toolCallId) || Object.hasOwn(state.results, toolCallId)
    );
    return { ...state, rememberedSubagents, subagents };
  }
  if (frame.kind === "context" || frame.kind === "context-cleared") {
    const key = "context";
    if ((state.applied[key] ?? 0) >= frame.seq) return state;
    const applied = { ...state.applied, [key]: frame.seq };
    if (frame.kind === "context") return { ...state, applied, context: frame };
    const { context: _cleared, ...rest } = state;
    return { ...rest, applied };
  }
  if (frame.seq <= cleared) return state;
  const key = `m:${frame.message.id}`;
  const index = state.messages.findIndex((message) => message.id === frame.message.id);
  const before = index === -1 ? undefined : state.messages[index];
  if ((state.applied[key] ?? 0) >= frame.seq) {
    if (before === undefined) return state;
    const told = withFailure(before, frame.message);
    if (told === before) return state;
    return {
      ...state,
      ...(state.cutOff?.has(before) ? { cutOff: new Set(state.cutOff).add(told) } : {}),
      messages: state.messages.map((message) => (message === before ? told : message)),
    };
  }
  if (before !== undefined && !before.streaming && frame.message.streaming) {
    return withoutSuperseded({ ...state, applied: { ...state.applied, [key]: frame.seq } }, frame);
  }
  const messages = [...state.messages];
  const shown = withFailure(frame.message, before);
  if (index === -1) messages.push(shown);
  else messages[index] = shown;
  messages.sort(compareMessages);
  return withoutSuperseded(
    { ...state, applied: { ...state.applied, [key]: frame.seq }, messages },
    frame
  );
}

function withFailure(
  reply: AgentStreamMessage,
  again: AgentStreamMessage | undefined
): AgentStreamMessage {
  const failure = again?.failure;
  return failure === undefined || reply.failure !== undefined ? reply : { ...reply, failure };
}

function supersededIds(frame: Extract<AgentStreamFrame, { kind: "message" }>): readonly string[] {
  const { supersedes } = frame as { readonly supersedes?: unknown };
  if (!Array.isArray(supersedes) || !supersedes.every((id) => typeof id === "string")) return [];
  return supersedes.filter((id) => id !== frame.message.id);
}

function withoutSuperseded(
  state: AgentConversation,
  frame: Extract<AgentStreamFrame, { kind: "message" }>
): AgentConversation {
  const ids = supersededIds(frame).filter((id) => (state.applied[`m:${id}`] ?? 0) < frame.seq);
  if (ids.length === 0) return state;
  const applied = { ...state.applied };
  for (const id of ids) applied[`m:${id}`] = frame.seq;
  return { ...state, applied, messages: state.messages.filter(({ id }) => !ids.includes(id)) };
}

export function applyFrames(
  state: AgentConversation,
  frames: readonly unknown[]
): AgentConversation {
  let conversation = state;
  for (const value of frames) {
    const frame = readRenderableFrame(value);
    if (frame === undefined) continue;
    conversation = applyRenderableFrame(conversation, frame);
  }
  return conversation;
}

function isTypedBackgroundNotice(message: AgentStreamMessage): boolean {
  return (
    message.id.startsWith("e:omp:") &&
    message.role === "user" &&
    !message.streaming &&
    message.sender === undefined &&
    message.dispatchMessageId === undefined &&
    Array.isArray(message.backgroundJobs)
  );
}

export function isTruncatedBackgroundNotice(message: AgentStreamMessage): boolean {
  if (!isTypedBackgroundNotice(message) || message.parts.length < 2) return false;
  const last = message.parts.at(-1);
  return last?.type === "text" && last.text.endsWith(AGENT_STREAM_TRUNCATION_SUFFIX);
}

function completesBackgroundNotice(
  previous: AgentStreamMessage,
  incoming: AgentStreamMessage
): boolean {
  if (
    previous.id !== incoming.id ||
    !isTruncatedBackgroundNotice(previous) ||
    !isTypedBackgroundNotice(incoming) ||
    isTruncatedBackgroundNotice(incoming) ||
    incoming.parts.length < previous.parts.length
  ) {
    return false;
  }
  const last = previous.parts.length - 1;
  return previous.parts.every((part, index) => {
    const whole = incoming.parts[index];
    if (part.type !== "text" || whole?.type !== "text") return false;
    return index === last
      ? whole.text.startsWith(part.text.slice(0, -AGENT_STREAM_TRUNCATION_SUFFIX.length))
      : whole.text === part.text;
  });
}

interface Pictured {
  readonly images?: readonly AgentStreamImage[];
  readonly imagesOmitted?: number;
}

function withNewImages<T extends Pictured>(
  known: T,
  again: Pictured
): Omit<T, keyof Pictured> & Pictured {
  if (again.images === undefined && again.imagesOmitted === undefined) return known;
  if (
    JSON.stringify([known.images, known.imagesOmitted]) ===
    JSON.stringify([again.images, again.imagesOmitted])
  ) {
    return known;
  }
  const { images: _images, imagesOmitted: _imagesOmitted, ...rest } = known;
  return {
    ...rest,
    ...(again.images === undefined ? {} : { images: again.images }),
    ...(again.imagesOmitted === undefined ? {} : { imagesOmitted: again.imagesOmitted }),
  };
}

export function mergeReplay(
  previousState: AgentConversation,
  frames: readonly unknown[]
): AgentConversation {
  const replay = applyFrames(EMPTY_CONVERSATION, frames);
  const state = clearConversation(previousState, replay.applied.conversation ?? 0);
  let applied: Record<string, number> | undefined;
  const accept = (key: string): boolean => {
    const seq = replay.applied[key];
    if (
      (key.startsWith("m:") || key.startsWith("t:")) &&
      seq !== undefined &&
      seq <= (state.applied.conversation ?? 0)
    )
      return false;
    if (seq === undefined || seq <= (state.applied[key] ?? 0)) return false;
    applied ??= { ...state.applied };
    applied[key] = seq;
    return true;
  };
  let byID: Map<string, AgentStreamMessage> | undefined;
  let messagesChanged = false;
  for (const message of replay.messages) {
    const key = `m:${message.id}`;
    const newer = accept(key);
    byID ??= new Map(state.messages.map((known) => [known.id, known]));
    const previous = byID.get(message.id);
    if (newer) {
      if (previous === undefined || previous.streaming || !message.streaming) {
        byID.set(message.id, withFailure(message, previous));
        messagesChanged = true;
      }
      continue;
    }
    if (previous === undefined) continue;
    const told = withFailure(previous, message);
    const seq = replay.applied[key];
    const repeats = seq !== undefined && seq === state.applied[key];
    const completes =
      repeats &&
      seq > (state.applied.conversation ?? 0) &&
      isTypedBackgroundNotice(message) &&
      completesBackgroundNotice(previous, message);
    const completed = completes ? { ...told, parts: message.parts } : told;
    const next = repeats ? withNewImages(completed, message) : completed;
    if (next !== previous) {
      byID.set(message.id, next);
      messagesChanged = true;
    }
  }
  const replayed = new Set(replay.messages.map(({ id }) => id));
  for (const key of Object.keys(replay.applied)) {
    if (!key.startsWith("m:") || replayed.has(key.slice(2)) || !accept(key)) continue;
    byID ??= new Map(state.messages.map((known) => [known.id, known]));
    if (byID.delete(key.slice(2))) messagesChanged = true;
  }
  const incomingResults = Object.entries(replay.results).flatMap<[string, AgentStreamToolResult]>(
    ([id, result]) => {
      const key = `t:${id}`;
      if (accept(key)) return [[id, result]];
      const known = state.results[id];
      const seq = replay.applied[key];
      if (known === undefined || seq === undefined || seq !== state.applied[key]) return [];
      const pictured = withNewImages(known, result);
      return pictured === known ? [] : [[id, pictured]];
    }
  );
  const fence = state.applied.conversation ?? 0;
  const rememberedSubagents = rememberResults(
    state.rememberedSubagents,
    state.subagents,
    Object.keys(replay.results)
      .filter((id) => (replay.applied[`t:${id}`] ?? 0) > fence)
      .map((id) => [id, replay.rememberedSubagents?.get(id)] as const)
  );
  const context = accept("context") ? replay.context : state.context;
  const commands = accept("commands") ? replay.commands : state.commands;
  const settings = accept("settings") ? replay.settings : state.settings;
  const turn =
    replay.turn !== undefined && (state.turn === undefined || replay.turn.seq > state.turn.seq)
      ? replay.turn
      : state.turn;
  const messages =
    messagesChanged && byID !== undefined
      ? [...byID.values()].sort(compareMessages)
      : state.messages;
  const goingOn = new Set(replay.messages.filter(({ streaming }) => streaming).map(({ id }) => id));
  const cutOff = messages.filter(({ id, streaming }) => streaming && !goingOn.has(id));
  if (
    applied === undefined &&
    !messagesChanged &&
    incomingResults.length === 0 &&
    rememberedSubagents === state.rememberedSubagents &&
    cutOff.every((message) => state.cutOff?.has(message))
  ) {
    return turn === undefined || turn === state.turn ? state : { ...state, turn };
  }
  const { context: _context, cutOff: _cutOff, ...previous } = state;
  return {
    ...previous,
    applied: applied ?? state.applied,
    commands,
    rememberedSubagents,
    messages,
    ...(cutOff.length === 0 ? {} : { cutOff: new Set(cutOff) }),
    results:
      incomingResults.length === 0
        ? previous.results
        : { ...previous.results, ...Object.fromEntries(incomingResults) },
    ...(context === undefined ? {} : { context }),
    ...(settings === undefined ? {} : { settings }),
    ...(turn === undefined ? {} : { turn }),
  };
}

function pageResultShows(state: AgentConversation, result: AgentStreamToolResult): boolean {
  if (!Object.hasOwn(state.results, result.toolCallId)) return true;
  return result.isError && state.results[result.toolCallId]?.isError !== true;
}

export function mergeHistory(
  state: AgentConversation,
  frames: readonly unknown[]
): AgentConversation {
  const known = new Map(state.messages.map((message) => [message.id, message]));
  let updated: Map<string, AgentStreamMessage> | undefined;
  let { applied } = state;
  let pictured: Record<string, AgentStreamToolResult> | undefined;
  const named: (readonly [string, CallSubagents | undefined])[] = [];
  let older = EMPTY_CONVERSATION;
  for (const value of frames) {
    const frame = readRenderableFrame(value);
    if (frame === undefined) continue;
    if (frame.kind === "message") {
      const previous = known.get(frame.message.id);
      if (previous === undefined) {
        older = applyRenderableFrame(older, frame);
        continue;
      }
      const key = `m:${previous.id}`;
      let completed = previous;
      if (
        (state.cutOff?.has(previous) ||
          previous.state !== undefined ||
          frame.message.state !== undefined) &&
        frame.seq > (applied[key] ?? 0)
      ) {
        applied = { ...applied, [key]: frame.seq };
        completed = withFailure(frame.message, previous);
      }
      if (completesBackgroundNotice(completed, frame.message)) {
        completed = { ...completed, parts: frame.message.parts };
      }
      const next = withNewImages(withFailure(completed, frame.message), frame.message);
      if (next !== previous) {
        updated ??= new Map();
        updated.set(previous.id, next);
      }
    } else if (frame.kind === "tool-result") {
      named.push([frame.result.toolCallId, resultSubagents(frame.result)]);
      const result = state.results[frame.result.toolCallId];
      if (result === undefined || pageResultShows(state, frame.result)) {
        older = applyRenderableFrame(older, frame);
        continue;
      }
      const next = withNewImages(result, frame.result);
      if (next !== result) {
        pictured ??= {};
        pictured[frame.result.toolCallId] = next;
      }
    }
  }
  const rememberedSubagents = rememberResults(state.rememberedSubagents, state.subagents, named);
  if (
    older === EMPTY_CONVERSATION &&
    updated === undefined &&
    pictured === undefined &&
    rememberedSubagents === state.rememberedSubagents
  ) {
    return state;
  }
  const kept =
    updated === undefined
      ? state.messages
      : state.messages.map((message) => updated?.get(message.id) ?? message);
  let historyMessages = state.historyMessages;
  if (older.messages.length !== 0) {
    const ids = new Set(historyMessages);
    for (const message of older.messages) ids.add(message.id);
    historyMessages = ids;
  }
  return {
    ...state,
    applied,
    ...(historyMessages === undefined ? {} : { historyMessages }),
    rememberedSubagents,
    messages:
      older.messages.length === 0 ? kept : [...older.messages, ...kept].sort(compareMessages),
    results:
      Object.keys(older.results).length === 0 && pictured === undefined
        ? state.results
        : { ...state.results, ...older.results, ...pictured },
  };
}

type ThreadPart = Exclude<ThreadMessageLike["content"], string>[number];

export interface ToolFields {
  readonly kind?: AgentStreamToolKind;
  readonly kindSent: boolean;
  readonly status: AgentStreamToolStatus;
  readonly startedAt?: number;
  readonly endedAt?: number;
  readonly call?: AgentStreamToolCallView;
  readonly result?: AgentStreamToolResultView;
}

export type ToolThreadPart = Extract<ThreadPart, { type: "tool-call" }> & {
  readonly title?: string;
  readonly images?: AgentImagesData;
  readonly tool?: ToolFields;
};

type ToolCallPart = Extract<AgentStreamMessage["parts"][number], { type: "tool-call" }>;

function toolFields(
  part: ToolCallPart,
  result: AgentStreamToolResult | undefined,
  turnEnded: boolean
): ToolFields {
  const kind = readAgentStreamToolKind(part.kind);
  const ended =
    result === undefined
      ? undefined
      : (readAgentStreamToolResultStatus(result.status) ??
        (result.isError ? "failed" : "completed"));
  const call = readAgentStreamToolCallView(part.view);
  const shown = result === undefined ? undefined : readAgentStreamToolResultView(result.view);
  const startedAt = readAgentStreamToolTime(part.startedAt);
  const endedAt =
    result === undefined || ended === "in_progress"
      ? undefined
      : readAgentStreamToolTime(result.endedAt);
  const open = readAgentStreamToolStatus(part.status) ?? "in_progress";
  return {
    ...(kind === undefined ? {} : { kind }),
    kindSent: part.kind !== undefined,
    status:
      ended ?? (turnEnded && (open === "pending" || open === "in_progress") ? "incomplete" : open),
    ...(startedAt === undefined ? {} : { startedAt }),
    ...(endedAt === undefined ? {} : { endedAt }),
    ...(call?.kind === kind ? { call } : {}),
    ...(shown?.kind === kind ? { result: shown } : {}),
  };
}

export interface StreamPosition {
  readonly at: number;
  readonly historyTie?: string;
  readonly id: string;
}

export type StreamMessage = KeyedMessage & { readonly stream: StreamPosition };

export const AGENT_EVENT_PART = "agent-event";

export const AGENT_IMAGES_PART = "agent-images";

export const AGENT_FAILURE_PART = "agent-failure";

export interface AgentImagesData {
  readonly images: readonly AgentStreamImage[];
  readonly omitted?: number;
  readonly row: string;
}

function shownImages(
  images: unknown,
  imagesOmitted: unknown,
  row: string
): AgentImagesData | undefined {
  const listed = images === undefined ? [] : readAgentStreamImages(images);
  const omitted = readAgentStreamImagesOmitted(imagesOmitted);
  if (listed === undefined || (listed.length === 0 && omitted === undefined)) return undefined;
  return { images: listed, ...(omitted !== undefined && { omitted }), row };
}

function drawnImages(message: AgentStreamMessage): AgentImagesData | undefined {
  const listed = shownImages(message.images, message.imagesOmitted, message.id);
  const placeholders = placeholdersOf(listed);
  const throughDispatch = typeof message.dispatchMessageId === "string";
  return throughDispatch && placeholders > 0 && placeholders === deliveredPictures(message)
    ? undefined
    : listed;
}

function placeholdersOf(data: AgentImagesData | undefined): number {
  return data === undefined ? 0 : data.images.length + (data.omitted ?? 0);
}

function lastPlaceholders(texts: readonly (string | undefined)[], count: number): Set<number> {
  const hidden = new Set<number>();
  for (let index = texts.length - 1; index >= 0 && hidden.size < count; index -= 1) {
    if (texts[index] === PICTURE_PLACEHOLDER) hidden.add(index);
  }
  return hidden;
}

function withoutPlaceholderLines(output: string, count: number): string {
  const lines = output.split("\n");
  const hidden = lastPlaceholders(lines, count);
  return hidden.size === 0 ? output : lines.filter((_, index) => !hidden.has(index)).join("\n");
}

const CODE_TEXT = /```[\s\S]*?```|`[^`\n]*`/g;

function escapedAt(text: string, index: number): boolean {
  let slashes = 0;
  for (let before = index - 1; before >= 0 && text[before] === "\\"; before -= 1) slashes += 1;
  return slashes % 2 === 1;
}

function deliveredPictures(message: AgentStreamMessage): number {
  const addresses = new Set<string>();
  for (const part of message.parts) {
    if (part.type !== "text") continue;
    const prose = part.text.replace(CODE_TEXT, "");
    for (const match of prose.matchAll(pictureSyntax())) {
      if (escapedAt(prose, match.index)) continue;
      addresses.add(match[1] as string);
    }
  }
  return addresses.size;
}

export interface AgentEventData {
  readonly source: string;
  readonly body: string;
  readonly code: boolean;
  readonly backgroundJobs?: readonly AgentStreamBackgroundJob[];
  readonly backgroundJobsTruncated?: boolean;
  readonly kind?: AgentStreamEventKind;
}

function fencedCardWords(text: string): string | undefined {
  if (!text.startsWith("```")) return undefined;
  const end = text.indexOf("\n");
  if (end === -1) return undefined;
  const fence = text.slice(0, end);
  const close = `\n${fence}`;
  if (!/^`{3,}$/.test(fence) || text.length < end + 1 + close.length || !text.endsWith(close)) {
    return undefined;
  }
  return text.slice(end + 1, -close.length);
}

function messageTexts(message: AgentStreamMessage): string[] {
  return message.parts.flatMap((part) => (part.type === "text" ? [part.text] : []));
}

function personMessage(message: AgentStreamMessage): boolean {
  return (
    message.role === "user" &&
    message.sender === undefined &&
    (typeof message.dispatchMessageId === "string" ||
      (!isAgentStreamPiCardId(message.id) && !isAgentStreamEventId(message.id)))
  );
}

function eventParts(message: AgentStreamMessage): ThreadPart[] | undefined {
  if (message.role !== "user" || personMessage(message)) return undefined;
  const card = isAgentStreamPiCardId(message.id);
  let data: AgentEventData;
  if (message.sender !== undefined) {
    const delivered = readAgentStreamDeliveredMessage(message);
    const words =
      delivered === undefined
        ? messageTexts(message)
        : delivered.body === ""
          ? delivered.notes
          : [delivered.body, ...delivered.notes];
    data = {
      body: words.join("\n"),
      code: false,
      source: agentStreamDeliveredHeading(message.sender),
    };
  } else {
    const [first = "", ...rest] = messageTexts(message);
    if (card) {
      const { body, heading } = splitAgentStreamPiCardText(first);
      const fenced = fencedCardWords(body);
      const words = body === "" ? rest : [fenced ?? body, ...rest];
      data = { body: words.join("\n"), code: fenced !== undefined, source: heading };
    } else {
      const body = rest.join("\n");
      const source = first || "Conversation event:";
      const jobs = Array.isArray(message.backgroundJobs) ? message.backgroundJobs : undefined;
      if (
        message.id.startsWith("e:omp:") &&
        (jobs !== undefined || first === "Oh My Pi background result:")
      ) {
        const backgroundJobs =
          jobs?.flatMap((job) => readAgentStreamBackgroundJob(job) ?? []) ?? [];
        data = {
          backgroundJobs,
          backgroundJobsTruncated: message.backgroundJobsTruncated === true,
          body,
          code: false,
          source,
        };
      } else {
        const kind = readAgentStreamEventKind(message.eventKind);
        data =
          kind === undefined ? { body, code: false, source } : { body, code: false, kind, source };
      }
    }
  }
  const placeholders = placeholdersOf(
    shownImages(message.images, message.imagesOmitted, message.id)
  );
  const drawn = drawnImages(message);
  const shownData =
    placeholders === 0 ? data : { ...data, body: withoutPlaceholderLines(data.body, placeholders) };
  const event = { data: shownData, name: AGENT_EVENT_PART, type: "data" } as const;
  return drawn === undefined
    ? [event]
    : [event, { data: drawn, name: AGENT_IMAGES_PART, type: "data" }];
}

function threadParts(
  message: AgentStreamMessage,
  results: AgentConversation["results"],
  turnEnded: boolean
): ThreadPart[] {
  const listed = shownImages(message.images, message.imagesOmitted, message.id);
  const placeholders = placeholdersOf(listed);
  const images = message.role === "user" ? drawnImages(message) : listed;
  const hidden = lastPlaceholders(
    message.parts.map((part) => (part.type === "text" ? part.text : undefined)),
    placeholders
  );
  const parts = message.parts.flatMap<ThreadPart>((part, index) => {
    if (part.type === "text") {
      return hidden.has(index) ? [] : [{ text: part.text, type: "text" as const }];
    }
    if (message.role !== "assistant") return [];
    if (part.type === "reasoning") return [{ text: part.text, type: "reasoning" as const }];
    const result = results[part.toolCallId];
    const resultImages = shownImages(result?.images, result?.imagesOmitted, part.toolCallId);
    const call: ToolThreadPart = {
      argsText: part.argsText,
      isError: result?.isError ?? false,
      result:
        result === undefined
          ? undefined
          : withoutPlaceholderLines(result.output, placeholdersOf(resultImages)),
      toolCallId: part.toolCallId,
      toolName: part.toolName,
      tool: toolFields(part, result, turnEnded),
      type: "tool-call",
      ...(part.title === undefined ? {} : { title: part.title }),
      ...(resultImages === undefined ? {} : { images: resultImages }),
    };
    return [call];
  });
  const shown: ThreadPart[] =
    images === undefined
      ? parts
      : [...parts, { data: images, name: AGENT_IMAGES_PART, type: "data" }];
  const failure =
    message.role === "assistant" ? readAgentStreamFailure(message.failure) : undefined;
  if (failure === undefined) return shown;
  const data: AgentEventData = {
    body: failure.words ?? "",
    code: false,
    kind: "notice",
    source: `${failure.title}${AGENT_STREAM_SOURCE_HEADING_SUFFIX}`,
  };
  return [...shown, { data, name: AGENT_FAILURE_PART, type: "data" }];
}

function userMetadata(
  { author, state, takeBackCursor }: AgentStreamMessage,
  viewer: string | undefined
): Pick<StreamMessage, "metadata"> {
  const other = author === undefined || isViewer(author, viewer) ? undefined : { actor: author };
  if (other === undefined && state === undefined && takeBackCursor === undefined) return {};
  return {
    metadata: dispatchMetadata({
      author: other,
      sendStatus: state && sendStateText(state),
      takeBack: takeBackCursor,
    }),
  };
}

function threadMessage(
  message: AgentStreamMessage,
  results: AgentConversation["results"],
  turnEnded: boolean,
  viewer: string | undefined
): StreamMessage {
  return {
    content: eventParts(message) ?? threadParts(message, results, turnEnded),
    createdAt: new Date(message.at),
    id: message.id,
    role: message.role,
    stream: { at: message.at, historyTie: readableHistoryTie(message), id: message.id },
    ...(message.role === "assistant"
      ? {
          status: message.streaming
            ? ({ type: "running" } as const)
            : ({ reason: "stop", type: "complete" } as const),
        }
      : {}),
    ...(message.role === "assistant" && message.model !== undefined
      ? { metadata: dispatchMetadata({ model: message.model }) }
      : {}),
    ...(message.role === "user" ? userMetadata(message, viewer) : {}),
  };
}

interface BuiltRow {
  readonly results: readonly (AgentStreamToolResult | undefined)[];
  readonly turnEnded: boolean;
  readonly row: StreamMessage;
  readonly viewer: string | undefined;
}

const builtRows = new WeakMap<AgentStreamMessage, BuiltRow>();

export function toThreadMessages(
  state: Pick<AgentConversation, "messages" | "results">,
  viewer?: string
): StreamMessage[] {
  const laterTurn: boolean[] = [];
  let replied = false;
  let later = false;
  for (let index = state.messages.length - 1; index >= 0; index -= 1) {
    laterTurn[index] = later;
    const message = state.messages[index];
    if (message?.role === "assistant") replied = true;
    else if (replied && message !== undefined && personMessage(message)) later = true;
  }
  return state.messages.map((message, index) => {
    const turnEnded = laterTurn[index] === true;
    const results = message.parts.flatMap((part) =>
      part.type === "tool-call" ? [state.results[part.toolCallId]] : []
    );
    const built = builtRows.get(message);
    if (
      built?.turnEnded === turnEnded &&
      built.viewer === viewer &&
      built.results.every((result, at) => result === results[at])
    ) {
      return built.row;
    }
    const row = threadMessage(message, state.results, turnEnded, viewer);
    builtRows.set(message, { results, row, turnEnded, viewer });
    return row;
  });
}

export function currentModel(state: AgentConversation): string | undefined {
  for (let index = state.messages.length - 1; index >= 0; index -= 1) {
    const message = state.messages[index];
    if (message?.role === "assistant" && !state.historyMessages?.has(message.id)) {
      return message.model;
    }
  }
  return undefined;
}

export function sessionCommands(
  state: AgentConversation
): readonly AgentStreamCommand[] | undefined {
  return state.commands;
}

export type SessionSettingsView =
  | {
      readonly reported: false;
      readonly model: string | undefined;
      readonly notice: string | undefined;
    }
  | {
      readonly reported: true;
      readonly settings: AgentStreamSettingsReported;
      readonly modelPicker: boolean;
      readonly thinkingPicker: boolean;
      readonly notice: string | undefined;
    };

function hasChoice(
  offered: readonly string[] | undefined,
  current: string | null | undefined
): boolean {
  return offered?.some((value) => value !== current) === true;
}

export function sessionSettingsView(
  state: AgentConversation,
  responding: boolean | undefined,
  replays: number
): SessionSettingsView {
  const lastTurn = currentModel(state);
  if (responding === false) return { model: lastTurn, notice: undefined, reported: false };
  const { settings } = state;
  if (settings === undefined) {
    return {
      model: lastTurn,
      notice:
        replays === 0
          ? undefined
          : "This session does not report its model and thinking level. Restart it on a newer pi-envoy to show and switch them here.",
      reported: false,
    };
  }
  if (!settings.reported) {
    return {
      model: lastTurn,
      notice: "This session's Oh My Pi does not tell Dispatch its model and thinking level.",
      reported: false,
    };
  }
  if (settings.settable) {
    return {
      modelPicker: hasChoice(settings.models, settings.model),
      notice: undefined,
      reported: true,
      settings,
      thinkingPicker: hasChoice(settings.thinking?.levels, settings.thinking?.level),
    };
  }
  const runnable = new Set(
    (state.commands ?? [])
      .filter((command) => command.source === "builtin" && command.terminalOnly !== true)
      .map((command) => command.name)
  );
  const modelPicker = runnable.has("model");
  const thinkingPicker = runnable.has("effort");
  return {
    modelPicker,
    notice:
      modelPicker && thinkingPicker
        ? undefined
        : "This session switches its model and thinking level only at its own terminal.",
    reported: true,
    settings,
    thinkingPicker,
  };
}

interface PostTurn {
  readonly dispatchMessageId: string;
  readonly takeBack?: string | undefined;
  readonly text: string;
  readonly via: "card" | "turn";
}

/** A turn that a Dispatch post started: in the post's own words, or by the card of the event that announced it. */
export type DispatchTurn =
  | PostTurn
  | {
      readonly dispatchMessageId: string;
      readonly takeBack?: string | undefined;
      readonly via: "event";
    };

function bodyPictures(body: string): Map<string, number> {
  const written = new Map<string, number>();
  for (const [markdown] of body.matchAll(pictureSyntax())) {
    written.set(markdown, (written.get(markdown) ?? 0) + 1);
  }
  return written;
}

function rowLines(text: string, spare: Map<string, number>): string[] | undefined {
  let ownPictures = true;
  const written = text.replace(pictureSyntax(), (markdown) => {
    const left = spare.get(markdown) ?? 0;
    if (left === 0) {
      ownPictures = false;
      return markdown;
    }
    spare.set(markdown, left - 1);
    return "";
  });
  if (!ownPictures) return undefined;
  return trimmedLines(written);
}

export function turnSaysBody(turn: PostTurn, body: string): boolean {
  const lines = comparableLines(body);
  const spare = bodyPictures(body);
  let pictures = 0;
  for (const count of spare.values()) pictures += count;
  const said = rowLines(turn.text, spare);
  if (said === undefined) return false;
  let next = 0;
  for (const line of said) {
    if (line === lines[next]) {
      next += 1;
      continue;
    }
    if (next < lines.length || pictures === 0 || line !== PICTURE_PLACEHOLDER) return false;
    pictures -= 1;
  }
  return next === lines.length;
}

export function matchTurnBody(turn: DispatchTurn, body: string): true | string | undefined {
  if (turn.via === "event") return true;
  const command = shellCommandFrom(body);
  for (const said of command === undefined ? [body] : [body, `!${command}`]) {
    const report = completedShellOutput(turn.text, said);
    if (report !== undefined) return report;
    if (turnSaysBody(turn, said)) return true;
  }
  const carried = dispatchEventBody(body);
  return carried.cut && carried.body === turn.text ? true : undefined;
}

const DISPATCH_CARD_HEADING = agentStreamDeliveredHeading("dispatch");

const ANNOUNCED_POST =
  /^(?:`{3,}\n)?envoy:\n(?: .*\n)*? {2}dispatch:\n(?: {4}.*\n)*? {4}type: (?:comment|message)\.created\n(?: {4}.*\n)*? {4}payload:\n(?: {6}.*\n)*? {6}id: ([\w-]+)(?:\n|$)/u;

function announcedPost(message: AgentStreamMessage): string | undefined {
  const inOnePart = isAgentStreamPiCardId(message.id);
  if (!inOnePart && !isAgentStreamEventId(message.id)) return undefined;
  const [first = "", second = ""] = messageTexts(message);
  const { body, heading } = inOnePart
    ? splitAgentStreamPiCardText(first)
    : { body: second, heading: first };
  return heading === DISPATCH_CARD_HEADING ? ANNOUNCED_POST.exec(body)?.[1] : undefined;
}

export function dispatchTurns(
  state: Pick<AgentConversation, "messages">
): Map<string, DispatchTurn> {
  const turns = new Map<string, DispatchTurn>();
  for (const message of state.messages) {
    if (message.role !== "user" || message.state !== undefined) continue;
    const { dispatchMessageId, takeBackCursor: takeBack } = message;
    if (typeof dispatchMessageId !== "string") {
      const post = announcedPost(message);
      if (post !== undefined)
        turns.set(message.id, { dispatchMessageId: post, takeBack, via: "event" });
      continue;
    }
    if (message.sender === undefined) {
      turns.set(message.id, {
        dispatchMessageId,
        takeBack,
        text: messageTexts(message).join("\n"),
        via: "turn",
      });
      continue;
    }
    const delivered = readAgentStreamDeliveredMessage(message);
    if (delivered !== undefined) {
      turns.set(message.id, { dispatchMessageId, text: delivered.body, via: "card" });
    }
  }
  return turns;
}

export interface UnreadSend {
  readonly dispatchMessageId: string;
  readonly state: AgentStreamSendState;
}

export function unreadSends(state: Pick<AgentConversation, "messages">): Map<string, UnreadSend> {
  const unread = new Map<string, UnreadSend>();
  for (const { dispatchMessageId, id, role, state: sendState } of state.messages) {
    if (role === "user" && dispatchMessageId !== undefined && sendState !== undefined) {
      unread.set(id, { dispatchMessageId, state: sendState });
    }
  }
  return unread;
}
