import type { ThreadMessageLike } from "@assistant-ui/react";
import type {
  AgentStreamCommand,
  AgentStreamFrame,
  AgentStreamMessage,
  AgentStreamPlanFrame,
  AgentStreamSettings,
  AgentStreamSettingsReported,
  AgentStreamSubagentsFrame,
  AgentStreamToolResult,
  AgentStreamTurnFrame,
} from "@legion/contracts";
import {
  AGENT_STREAM_TRUNCATION_SUFFIX,
  type AgentStreamBackgroundJob,
  agentStreamDeliveredHeading,
  compareAgentStreamHistoryPosition,
  completedShellOutput,
  dispatchEventBody,
  isAgentStreamEventId,
  isAgentStreamHistoryTie,
  isAgentStreamPiCardId,
  readAgentStreamBackgroundJob,
  readAgentStreamDeliveredMessage,
  splitAgentStreamPiCardText,
} from "@legion/contracts/agent-stream";
import {
  type AgentStreamToolCallView,
  type AgentStreamToolEnd,
  type AgentStreamToolKind,
  type AgentStreamToolResultView,
  type AgentStreamToolStatus,
  readAgentStreamToolCallView,
  readAgentStreamToolEnd,
  readAgentStreamToolKind,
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
import { dispatchMetadata, type KeyedMessage } from "./dispatch-marks";
import { readRenderableFrame } from "./renderable-frame";

export type AgentStreamContextFrame = Extract<AgentStreamFrame, { kind: "context" }>;

type TranscriptFrame = Extract<AgentStreamFrame, { kind: "message" | "tool-result" }>;

export function transcriptKey(frame: TranscriptFrame): string {
  return frame.kind === "message" ? `m:${frame.message.id}` : `t:${frame.result.toolCallId}`;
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
    const key = `t:${frame.result.toolCallId}`;
    if ((state.applied[key] ?? 0) >= frame.seq) return state;
    return {
      ...state,
      applied: { ...state.applied, [key]: frame.seq },
      results: { ...state.results, [frame.result.toolCallId]: frame.result },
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
    return { ...state, subagents: frame };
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
    if (!key.startsWith("m:") || replayed.has(key.slice(2)) || !accept(key)) continue;
    byID ??= new Map(state.messages.map((known) => [known.id, known]));
    if (byID.delete(key.slice(2))) messagesChanged = true;
  }
  const incomingResults = Object.entries(replay.results).filter(([id]) => accept(`t:${id}`));
  const context = accept("context") ? replay.context : state.context;
  const commands = accept("commands") ? replay.commands : state.commands;
  const settings = accept("settings") ? replay.settings : state.settings;
  const turn =
    replay.turn !== undefined && (state.turn === undefined || replay.turn.seq > state.turn.seq)
      ? replay.turn
      : state.turn;
  if (applied === undefined && !messagesChanged) {
    return turn === undefined || turn === state.turn ? state : { ...state, turn };
  }
  const { context: _context, ...previous } = state;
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
  let completions: Map<string, AgentStreamMessage["parts"]> | undefined;
  let older = EMPTY_CONVERSATION;
  for (const value of frames) {
    const frame = readRenderableFrame(value);
    if (frame === undefined) continue;
    if (frame.kind === "message") {
      const previous = known.get(frame.message.id);
      if (previous === undefined) {
        older = applyRenderableFrame(older, frame);
      } else if (completesBackgroundNotice(previous, frame.message)) {
        completions ??= new Map();
        completions.set(previous.id, frame.message.parts);
      }
    } else if (frame.kind === "tool-result" && pageResultShows(state, frame.result)) {
      older = applyRenderableFrame(older, frame);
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

export interface ToolFields {
  readonly kind: AgentStreamToolKind;
  readonly status: AgentStreamToolStatus;
  readonly startedAt?: number;
  readonly endedAt?: number;
  readonly call?: AgentStreamToolCallView;
  readonly result?: AgentStreamToolResultView;
}

export type ToolThreadPart = Extract<ThreadPart, { type: "tool-call" }> & {
  readonly title?: string;
  readonly tool?: ToolFields;
  readonly ended?: AgentStreamToolEnd;
};

type ToolCallPart = Extract<AgentStreamMessage["parts"][number], { type: "tool-call" }>;

function toolFields(
  part: ToolCallPart,
  result: AgentStreamToolResult | undefined
): ToolFields | undefined {
  const kind = readAgentStreamToolKind(part.kind);
  if (kind === undefined) return undefined;
  const ended =
    result === undefined
      ? undefined
      : (readAgentStreamToolEnd(result.status) ?? (result.isError ? "failed" : "completed"));
  const call = readAgentStreamToolCallView(part.view);
  const shown = result === undefined ? undefined : readAgentStreamToolResultView(result.view);
  const startedAt = readAgentStreamToolTime(part.startedAt);
  const endedAt = result === undefined ? undefined : readAgentStreamToolTime(result.endedAt);
  return {
    kind,
    status: ended ?? readAgentStreamToolStatus(part.status) ?? "in_progress",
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

export interface AgentEventData {
  readonly source: string;
  readonly body: string;
  readonly code: boolean;
  readonly backgroundJobs?: readonly AgentStreamBackgroundJob[];
  readonly backgroundJobsTruncated?: boolean;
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
        data = { body, code: false, source };
      }
    }
  }
  return [{ data, name: AGENT_EVENT_PART, type: "data" }];
}

export function toThreadMessages(
  state: Pick<AgentConversation, "messages" | "results">
): StreamMessage[] {
  return state.messages.map((message) => ({
    content:
      eventParts(message) ??
      message.parts.flatMap<ThreadPart>((part) => {
        if (part.type === "text") return [{ text: part.text, type: "text" as const }];
        if (message.role !== "assistant") return [];
        if (part.type === "reasoning") return [{ text: part.text, type: "reasoning" as const }];
        const result = state.results[part.toolCallId];
        const tool = toolFields(part, result);
        const ended = tool === undefined ? readAgentStreamToolEnd(result?.status) : undefined;
        const call: ToolThreadPart = {
          argsText: part.argsText,
          isError: result?.isError ?? false,
          result: result?.output,
          toolCallId: part.toolCallId,
          toolName: part.toolName,
          type: "tool-call",
          ...(part.title === undefined ? {} : { title: part.title }),
          ...(tool === undefined ? {} : { tool }),
          ...(ended === undefined ? {} : { ended }),
        };
        return [call];
      }),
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
  }));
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

export interface DispatchTurn {
  readonly dispatchMessageId: string;
  readonly text: string;
  readonly via: "card" | "turn";
}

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

export function turnSaysBody(turn: DispatchTurn, body: string): boolean {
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
  const report = completedShellOutput(turn.text, body);
  if (report !== undefined) return report;
  if (turnSaysBody(turn, body)) return true;
  const carried = dispatchEventBody(body);
  return carried.cut && carried.body === turn.text ? true : undefined;
}

export function dispatchTurns(
  state: Pick<AgentConversation, "messages">
): Map<string, DispatchTurn> {
  const turns = new Map<string, DispatchTurn>();
  for (const message of state.messages) {
    if (message.role !== "user" || typeof message.dispatchMessageId !== "string") continue;
    const { dispatchMessageId } = message;
    if (message.sender === undefined) {
      turns.set(message.id, {
        dispatchMessageId,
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
