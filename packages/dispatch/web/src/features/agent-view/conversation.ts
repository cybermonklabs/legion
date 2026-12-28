import type { ThreadMessageLike } from "@assistant-ui/react";
import type {
  AgentStreamCommand,
  AgentStreamFrame,
  AgentStreamImage,
  AgentStreamMessage,
  AgentStreamSettings,
  AgentStreamSettingsReported,
  AgentStreamStartedChild,
  AgentStreamSubagent,
  AgentStreamToolApproval,
  AgentStreamToolCallView,
  AgentStreamToolKind,
  AgentStreamToolResult,
  AgentStreamToolResultView,
  AgentStreamToolStatus,
  AgentStreamTurnFrame,
} from "@legion/contracts";
import {
  AGENT_STREAM_TRUNCATION_SUFFIX,
  type AgentStreamBackgroundJob,
  agentStreamDeliveredHeading,
  compareAgentStreamHistoryPosition,
  isAgentStreamEventId,
  isAgentStreamHistoryTie,
  isAgentStreamPiCardId,
  readAgentStreamBackgroundJob,
  readAgentStreamDeliveredMessage,
  splitAgentStreamPiCardText,
} from "@legion/contracts/agent-stream";
import { PICTURE_PLACEHOLDER } from "@legion/contracts/dispatch-text-rules";
import { dispatchMetadata, type KeyedMessage } from "./dispatch-marks";
import { sameValue } from "./kept-rows";
import { type RenderableFrame, readRenderableFrame } from "./renderable-frame";

export type AgentStreamContextFrame = Extract<AgentStreamFrame, { kind: "context" }>;

export type AgentStreamPlanFrame = Extract<AgentStreamFrame, { kind: "plan" }>;

export type AgentStreamSubagentsFrame = Extract<AgentStreamFrame, { kind: "subagents" }>;

type TranscriptFrame = Extract<AgentStreamFrame, { kind: "message" | "tool-result" }>;

export function transcriptKey(frame: TranscriptFrame): string {
  return frame.kind === "message"
    ? messageRecordKey(frame.message.id)
    : resultRecordKey(resultSlot(frame.result));
}

export function messageRecordKey(id: string): string {
  return `m:${id}`;
}

function resultSlot(result: AgentStreamToolResult): string {
  return `${result.at}:${result.toolCallId}`;
}

export function resultRecordKey(slot: string): string {
  return `t:${slot}`;
}

export function readTranscriptKey(
  key: string
): { readonly kind: "message" | "tool-result"; readonly id: string } | undefined {
  if (key.startsWith("m:")) return { id: key.slice(2), kind: "message" };
  if (key.startsWith("t:")) return { id: key.slice(2), kind: "tool-result" };
  return undefined;
}

export interface AgentConversation {
  readonly messages: readonly AgentStreamMessage[];
  readonly historyMessages?: ReadonlySet<string>;
  readonly results: Readonly<Record<string, AgentStreamToolResult>>;
  readonly commands: readonly AgentStreamCommand[] | undefined;
  readonly settings?: AgentStreamSettings;
  readonly context?: AgentStreamContextFrame;
  readonly turn?: AgentStreamTurnFrame;
  readonly plan?: AgentStreamPlanFrame;
  readonly subagents?: AgentStreamSubagentsFrame;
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

function chainKey(key: string): boolean {
  return readTranscriptKey(key) !== undefined || key === "plan" || key === "subagents";
}

export function resetStreamedTurns(state: AgentConversation, boundary: number): AgentConversation {
  const { historyMessages: _earlier, plan, subagents, ...header } = state;
  const applied = Object.fromEntries(
    Object.entries(state.applied).filter(([key, seq]) => seq > boundary || !chainKey(key))
  );
  return {
    ...header,
    applied,
    messages: state.messages.filter(({ id }) => Object.hasOwn(applied, messageRecordKey(id))),
    results: Object.fromEntries(
      Object.entries(state.results).filter(([id]) => Object.hasOwn(applied, resultRecordKey(id)))
    ),
    ...(plan !== undefined && plan.seq > boundary ? { plan } : {}),
    ...(subagents !== undefined && subagents.seq > boundary ? { subagents } : {}),
  };
}

export function withoutTurns(
  state: AgentConversation,
  ids: ReadonlySet<string>
): AgentConversation {
  const { historyMessages } = state;
  return {
    ...state,
    applied: Object.fromEntries(
      Object.entries(state.applied).filter(([key]) => {
        const record = readTranscriptKey(key);
        return !(record?.kind === "message" && ids.has(record.id));
      })
    ),
    messages: state.messages.filter(({ id }) => !ids.has(id)),
    ...(historyMessages !== undefined && {
      historyMessages: new Set([...historyMessages].filter((id) => !ids.has(id))),
    }),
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

export function liveFrame(frame: unknown, afterSeq = 0): RenderableFrame | undefined {
  const read = readRenderableFrame(frame);
  if (read === undefined) return undefined;
  if ((read.kind === "message" || read.kind === "tool-result") && read.seq <= afterSeq) {
    return undefined;
  }
  return read;
}

export function applyFrame(state: AgentConversation, frame: unknown): AgentConversation {
  const read = readRenderableFrame(frame);
  return read === undefined ? state : applyRenderableFrame(state, read);
}

export function applyRenderableFrame(
  previous: AgentConversation,
  frame: RenderableFrame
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
    const slot = resultSlot(frame.result);
    const key = resultRecordKey(slot);
    if ((state.applied[key] ?? 0) >= frame.seq) return state;
    return {
      ...state,
      applied: { ...state.applied, [key]: frame.seq },
      results: { ...state.results, [slot]: frame.result },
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
  if (frame.kind === "plan" || frame.kind === "subagents") {
    if (frame.seq <= cleared || (state.applied[frame.kind] ?? 0) >= frame.seq) return state;
    const applied = { ...state.applied, [frame.kind]: frame.seq };
    return frame.kind === "plan"
      ? { ...state, applied, plan: frame }
      : { ...state, applied, subagents: frame };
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
  const key = messageRecordKey(frame.message.id);
  if ((state.applied[key] ?? 0) >= frame.seq) return state;
  const index = state.messages.findIndex((message) => message.id === frame.message.id);
  const before = index === -1 ? undefined : state.messages[index];
  if (before !== undefined && !before.streaming && frame.message.streaming) {
    return withoutSuperseded({ ...state, applied: { ...state.applied, [key]: frame.seq } }, frame);
  }
  const messages = [...state.messages];
  if (index === -1) messages.push(frame.message);
  else messages[index] = frame.message;
  messages.sort(compareMessages);
  return withoutSuperseded(
    { ...state, applied: { ...state.applied, [key]: frame.seq }, messages },
    frame
  );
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
  const ids = supersededIds(frame).filter(
    (id) => (state.applied[messageRecordKey(id)] ?? 0) < frame.seq
  );
  if (ids.length === 0) return state;
  const applied = { ...state.applied };
  for (const id of ids) applied[messageRecordKey(id)] = frame.seq;
  return { ...state, applied, messages: state.messages.filter(({ id }) => !ids.includes(id)) };
}

export function applyFrames(
  state: AgentConversation,
  frames: readonly unknown[]
): AgentConversation {
  let conversation = state;
  for (const frame of frames) {
    const read = readRenderableFrame(frame);
    if (read !== undefined) conversation = applyRenderableFrame(conversation, read);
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

export function mergeReplay(
  previousState: AgentConversation,
  frames: readonly unknown[]
): AgentConversation {
  const replay = applyFrames(EMPTY_CONVERSATION, frames);
  const state = clearConversation(previousState, replay.applied.conversation ?? 0);
  let applied: Record<string, number> | undefined;
  const accept = (key: string): boolean => {
    const seq = replay.applied[key];
    if (chainKey(key) && seq !== undefined && seq <= (state.applied.conversation ?? 0)) {
      return false;
    }
    if (seq === undefined || seq <= (state.applied[key] ?? 0)) return false;
    applied ??= { ...state.applied };
    applied[key] = seq;
    return true;
  };
  let byID: Map<string, AgentStreamMessage> | undefined;
  let messagesChanged = false;
  for (const message of replay.messages) {
    const key = messageRecordKey(message.id);
    const newer = accept(key);
    if (!newer) {
      const seq = replay.applied[key];
      if (
        seq === undefined ||
        seq !== state.applied[key] ||
        seq <= (state.applied.conversation ?? 0) ||
        !isTypedBackgroundNotice(message)
      )
        continue;
    }
    byID ??= new Map(state.messages.map((known) => [known.id, known]));
    const previous = byID.get(message.id);
    if (!newer) {
      if (previous !== undefined && completesBackgroundNotice(previous, message)) {
        byID.set(message.id, { ...previous, parts: message.parts });
        messagesChanged = true;
      }
    } else if (previous === undefined || previous.streaming || !message.streaming) {
      byID.set(message.id, message);
      messagesChanged = true;
    }
  }
  const replayed = new Set(replay.messages.map(({ id }) => id));
  for (const key of Object.keys(replay.applied)) {
    const record = readTranscriptKey(key);
    if (record?.kind !== "message" || replayed.has(record.id) || !accept(key)) continue;
    byID ??= new Map(state.messages.map((known) => [known.id, known]));
    if (byID.delete(record.id)) messagesChanged = true;
  }
  const incomingResults = Object.entries(replay.results).filter(([id]) =>
    accept(resultRecordKey(id))
  );
  const context = accept("context") ? replay.context : state.context;
  const commands = accept("commands") ? replay.commands : state.commands;
  const settings = accept("settings") ? replay.settings : state.settings;
  const plan = accept("plan") ? replay.plan : state.plan;
  const subagents = accept("subagents") ? replay.subagents : state.subagents;
  const turn =
    replay.turn !== undefined && (state.turn === undefined || replay.turn.seq > state.turn.seq)
      ? replay.turn
      : state.turn;
  if (applied === undefined && !messagesChanged) {
    return turn === undefined || turn === state.turn ? state : { ...state, turn };
  }
  const { context: _context, plan: _plan, subagents: _subagents, ...previous } = state;
  return {
    ...previous,
    applied: applied ?? state.applied,
    commands,
    messages:
      messagesChanged && byID !== undefined
        ? [...byID.values()].sort(compareMessages)
        : state.messages,
    results:
      incomingResults.length === 0
        ? previous.results
        : { ...previous.results, ...Object.fromEntries(incomingResults) },
    ...(context === undefined ? {} : { context }),
    ...(settings === undefined ? {} : { settings }),
    ...(turn === undefined ? {} : { turn }),
    ...(plan === undefined ? {} : { plan }),
    ...(subagents === undefined ? {} : { subagents }),
  };
}

export function mergeHistory(
  state: AgentConversation,
  frames: readonly unknown[]
): AgentConversation {
  const known = new Map(state.messages.map((message) => [message.id, message]));
  let completions: Map<string, AgentStreamMessage["parts"]> | undefined;
  let older = EMPTY_CONVERSATION;
  for (const frame of frames) {
    const read = readRenderableFrame(frame);
    if (read?.kind === "message") {
      const previous = known.get(read.message.id);
      if (previous === undefined) {
        older = applyRenderableFrame(older, read);
      } else if (completesBackgroundNotice(previous, read.message)) {
        completions ??= new Map();
        completions.set(previous.id, read.message.parts);
      }
    } else if (
      read?.kind === "tool-result" &&
      !Object.hasOwn(state.results, resultSlot(read.result))
    ) {
      older = applyRenderableFrame(older, read);
    }
  }
  if (older === EMPTY_CONVERSATION && completions === undefined) return state;
  const kept =
    completions === undefined
      ? state.messages
      : state.messages.map((message) => {
          const parts = completions?.get(message.id);
          return parts === undefined ? message : { ...message, parts };
        });
  let historyMessages = state.historyMessages;
  if (older.messages.length !== 0) {
    const ids = new Set(historyMessages);
    for (const message of older.messages) ids.add(message.id);
    historyMessages = ids;
  }
  return {
    ...state,
    ...(historyMessages === undefined ? {} : { historyMessages }),
    messages:
      older.messages.length === 0 ? kept : [...older.messages, ...kept].sort(compareMessages),
    results:
      Object.keys(older.results).length === 0
        ? state.results
        : { ...state.results, ...older.results },
  };
}

type ThreadPart = Exclude<ThreadMessageLike["content"], string>[number];

export interface StreamPosition {
  readonly at: number;
  readonly historyTie?: string;
  readonly id: string;
}

export type StreamMessage = KeyedMessage & { readonly stream: StreamPosition };

export const AGENT_EVENT_PART = "agent-event";

export type AgentEventKind = "delivered" | "notice" | "compaction";

export interface AgentEventData {
  readonly kind: AgentEventKind;
  readonly source: string;
  readonly body: string;
  readonly code: boolean;
  readonly backgroundJobs?: readonly AgentStreamBackgroundJob[];
  readonly backgroundJobsTruncated?: boolean;
  readonly subagentIds?: readonly string[];
}

export const AGENT_IMAGES_PART = "agent-images";

export interface AgentImagesData {
  readonly images: readonly AgentStreamImage[];
  readonly omitted?: number;
}

export interface AgentToolArtifact {
  readonly kind?: AgentStreamToolKind;
  readonly title?: string;
  readonly status: AgentStreamToolStatus;
  readonly startedAt?: number;
  readonly endedAt?: number;
  readonly view?: AgentStreamToolCallView;
  readonly resultView?: AgentStreamToolResultView;
  readonly approvals?: readonly AgentStreamToolApproval[];
  readonly output?: string;
  readonly isError: boolean;
  readonly images?: readonly AgentStreamImage[];
  readonly imagesOmitted?: number;
  readonly children?: readonly CallChild[];
  readonly childrenOmitted?: number;
  readonly question?: { readonly byName: boolean; readonly waiting: boolean };
}

const NO_ARGS: Readonly<Record<string, never>> = Object.freeze({});

type ToolCallPart = Extract<AgentStreamMessage["parts"][number], { type: "tool-call" }>;

function callStatus(
  part: ToolCallPart,
  result: AgentStreamToolResult | undefined,
  turnEnded: boolean
): AgentStreamToolStatus {
  if (result !== undefined) return result.status ?? (result.isError ? "failed" : "completed");
  if (part.status !== undefined) return part.status;
  return turnEnded ? "incomplete" : "pending";
}

function shownOutput(result: AgentStreamToolResult): string {
  let listed = result.images?.length ?? 0;
  if (listed === 0) return result.output;
  const lines: string[] = [];
  for (const line of result.output.split("\n")) {
    if (listed > 0 && line === PICTURE_PLACEHOLDER) listed -= 1;
    else lines.push(line);
  }
  return lines.join("\n");
}

function toolArtifact(
  part: ToolCallPart,
  result: AgentStreamToolResult | undefined,
  turnEnded: boolean,
  streaming: boolean,
  children: CallChildren | undefined
): AgentToolArtifact {
  const status = callStatus(part, result, turnEnded);
  const byName = part.kind === undefined && part.toolName === "ask";
  const approvals = part.approvals
    ?.filter((request) => request.toolCallId === part.toolCallId)
    .map((request) => result?.approvals?.find((item) =>
      item.id === request.id && item.turnId === request.turnId && item.toolCallId === request.toolCallId
    ) ?? request);
  return {
    isError: result?.isError ?? false,
    status,
    ...(approvals?.length && { approvals }),
    ...(part.kind === undefined ? {} : { kind: part.kind }),
    ...(part.title === undefined ? {} : { title: part.title }),
    ...(part.startedAt === undefined ? {} : { startedAt: part.startedAt }),
    ...(part.view === undefined ? {} : { view: part.view }),
    ...(result === undefined ? {} : { output: shownOutput(result) }),
    ...(result?.endedAt === undefined ? {} : { endedAt: result.endedAt }),
    ...(result?.view === undefined ? {} : { resultView: result.view }),
    ...(result?.images === undefined ? {} : { images: result.images }),
    ...(result?.imagesOmitted === undefined ? {} : { imagesOmitted: result.imagesOmitted }),
    ...(children === undefined || children.children.length === 0
      ? {}
      : { children: children.children }),
    ...(children === undefined || children.omitted === 0
      ? {}
      : { childrenOmitted: children.omitted }),
    ...(part.kind === "question" || byName
      ? {
          question: {
            byName,
            waiting: !streaming && (status === "pending" || status === "in_progress"),
          },
        }
      : {}),
  };
}

export type CallChild = AgentStreamStartedChild;

interface CallChildren {
  readonly children: readonly CallChild[];
  readonly omitted: number;
}

function liveChild(
  live: AgentStreamSubagent,
  sent: AgentStreamStartedChild | undefined
): CallChild {
  const agent = live.agent ?? sent?.agent;
  const transcript = live.transcript ?? sent?.transcript;
  return {
    id: live.id,
    state: live.state,
    title: live.title,
    ...(agent === undefined ? {} : { agent }),
    ...(transcript === undefined ? {} : { transcript }),
  };
}

function callChildren(
  toolCallId: string,
  result: AgentStreamToolResult | undefined,
  slot: readonly AgentStreamSubagent[] | undefined
): CallChildren | undefined {
  const view = result?.view?.kind === "subagent" ? result.view : undefined;
  if (slot === undefined && view?.started === undefined) return undefined;
  const live = new Map(slot?.map((child) => [child.id, child]));
  const sent = new Map(view?.started?.map((child) => [child.id, child]));
  const children: CallChild[] = [];
  let omitted = view?.omitted ?? 0;
  for (const id of view?.children ?? []) {
    const held = live.get(id);
    const started = sent.get(id);
    if (held !== undefined) children.push(liveChild(held, started));
    else if (started !== undefined) children.push(started);
    else omitted += 1;
  }
  const listed = new Set(view?.children);
  for (const child of slot ?? []) {
    if (child.toolCallId === toolCallId && !listed.has(child.id)) {
      children.push(liveChild(child, undefined));
    }
  }
  return children.length === 0 && omitted === 0 ? undefined : { children, omitted };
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

export function messageTexts(message: AgentStreamMessage): string[] {
  return message.parts.flatMap((part) => (part.type === "text" ? [part.text] : []));
}

function eventParts(message: AgentStreamMessage): ThreadPart[] | undefined {
  if (message.role !== "user") return undefined;
  const card = isAgentStreamPiCardId(message.id);
  if (
    message.sender === undefined &&
    (typeof message.dispatchMessageId === "string" || (!card && !isAgentStreamEventId(message.id)))
  ) {
    return undefined;
  }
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
      kind: "delivered",
      source: agentStreamDeliveredHeading(message.sender),
    };
  } else {
    const [first = "", ...rest] = messageTexts(message);
    if (card) {
      const { body, heading } = splitAgentStreamPiCardText(first);
      const fenced = fencedCardWords(body);
      const words = body === "" ? rest : [fenced ?? body, ...rest];
      data = {
        body: words.join("\n"),
        code: fenced !== undefined,
        kind: "delivered",
        source: heading,
      };
    } else {
      const kind = message.eventKind === "compaction" ? "compaction" : "notice";
      data = {
        body: rest.join("\n"),
        code: false,
        kind,
        source: first || "Conversation event:",
        ...(message.subagentIds === undefined ? {} : { subagentIds: message.subagentIds }),
      };
      const jobs = Array.isArray(message.backgroundJobs) ? message.backgroundJobs : undefined;
      if (
        kind === "notice" &&
        message.id.startsWith("e:omp:") &&
        (jobs !== undefined || first === "Oh My Pi background result:")
      ) {
        data = {
          ...data,
          backgroundJobs: jobs?.flatMap((job) => readAgentStreamBackgroundJob(job) ?? []) ?? [],
          backgroundJobsTruncated: message.backgroundJobsTruncated === true,
        };
      }
    }
  }
  return [{ data, name: AGENT_EVENT_PART, type: "data" }];
}

function laterTurns(messages: readonly AgentStreamMessage[]): boolean[] {
  const later = new Array<boolean>(messages.length);
  let seen = false;
  for (let index = messages.length - 1; index >= 0; index -= 1) {
    later[index] = seen;
    const message = messages[index];
    if (message?.role === "user" && !isAgentStreamEventId(message.id)) seen = true;
  }
  return later;
}

function imagesPart(message: AgentStreamMessage): ThreadPart | undefined {
  const images = message.images ?? [];
  const omitted = message.imagesOmitted ?? 0;
  if (images.length === 0 && omitted === 0) return undefined;
  return {
    data: { images, ...(omitted === 0 ? {} : { omitted }) } satisfies AgentImagesData,
    name: AGENT_IMAGES_PART,
    type: "data" as const,
  };
}

interface ConversionInputs {
  readonly children: readonly (CallChildren | undefined)[];
  readonly ended: boolean;
  readonly results: readonly (AgentStreamToolResult | undefined)[];
}

interface Converted extends ConversionInputs {
  readonly message: StreamMessage | undefined;
  readonly slot: readonly AgentStreamSubagent[] | undefined;
}

const CONVERTED = new WeakMap<AgentStreamMessage, Converted>();

function convertMessage(
  message: AgentStreamMessage,
  { children, ended, results }: ConversionInputs
): StreamMessage | undefined {
  const images = imagesPart(message);
  if (
    message.role === "assistant" &&
    !message.streaming &&
    message.parts.length === 0 &&
    images === undefined &&
    message.model === undefined
  ) {
    return undefined;
  }
  let call = 0;
  return {
    content: [
      ...(eventParts(message) ??
        message.parts.flatMap<ThreadPart>((part) => {
          if (part.type === "text") {
            return images !== undefined && part.text === PICTURE_PLACEHOLDER
              ? []
              : [{ text: part.text, type: "text" as const }];
          }
          if (message.role !== "assistant") return [];
          if (part.type === "reasoning") return [{ text: part.text, type: "reasoning" as const }];
          const at = call++;
          return [
            {
              args: NO_ARGS,
              argsText: part.argsText,
              artifact: toolArtifact(
                part,
                results[at],
                ended,
                message.streaming === true,
                children[at]
              ),
              toolCallId: part.toolCallId,
              toolName: part.toolName,
              type: "tool-call" as const,
            },
          ];
        })),
      ...(images === undefined ? [] : [images]),
    ],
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
  };
}

// Walk in transcript order, not network arrival order. A result belongs to the
// last preceding call with that ID, never to a later call awaiting its result.
function resultsByCall(messages: readonly AgentStreamMessage[], results: AgentConversation["results"]) {
  const ordered = Object.values(results).sort((a, b) => a.at - b.at);
  const owners = new Map<string, ToolCallPart>();
  const matches = new Map<ToolCallPart, AgentStreamToolResult>();
  let position = 0;
  for (const result of ordered) {
    while (position < messages.length) {
      const message = messages[position];
      if (!message || message.at > result.at) break;
      position++;
      if (message.role !== "assistant") continue;
      for (const part of message.parts) {
        if (part.type === "tool-call") owners.set(part.toolCallId, part);
      }
    }
    const owner = owners.get(result.toolCallId);
    if (owner !== undefined) matches.set(owner, result);
  }
  return matches;
}

export function toThreadMessages(
  state: Pick<AgentConversation, "messages" | "results" | "turn"> & {
    readonly subagents?: Pick<AgentStreamSubagentsFrame, "subagents">;
  }
): StreamMessage[] {
  const noTurnRuns = state.turn?.running === false;
  const later = laterTurns(state.messages);
  const slot = state.subagents?.subagents;
  const matched = resultsByCall(state.messages, state.results);
  return state.messages.flatMap<StreamMessage>((message, index) => {
    const calls = message.parts.filter((part): part is ToolCallPart => part.type === "tool-call");
    const results = calls.map((call) => {
      const result = matched.get(call);
      if (result?.approvals && !call.approvals?.some((request) =>
        result.approvals?.some((item) =>
          request.toolCallId === call.toolCallId && item.toolCallId === request.toolCallId &&
          item.turnId === request.turnId && item.id === request.id
        )
      )) return undefined;
      return result;
    });
    const ended = calls.length > 0 && (noTurnRuns || later[index] === true);
    const kept = CONVERTED.get(message);
    const keeps =
      kept !== undefined &&
      kept.ended === ended &&
      kept.results.length === results.length &&
      kept.results.every((result, at) => result === results[at]);
    if (keeps && (calls.length === 0 || kept.slot === slot)) return kept.message ?? [];
    const children = calls.map((call, at) => callChildren(call.toolCallId, results[at], slot));
    if (keeps && sameValue(kept.children, children)) {
      CONVERTED.set(message, { ...kept, slot });
      return kept.message ?? [];
    }
    const converted = convertMessage(message, { children, ended, results });
    CONVERTED.set(message, { children, ended, message: converted, results, slot });
    return converted ?? [];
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
