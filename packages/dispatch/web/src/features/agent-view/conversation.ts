import type { ThreadMessageLike } from "@assistant-ui/react";
import type {
  AgentStreamCommand,
  AgentStreamFrame,
  AgentStreamImage,
  AgentStreamMessage,
  AgentStreamSettings,
  AgentStreamSettingsReported,
  AgentStreamSubagent,
  AgentStreamToolCallView,
  AgentStreamToolKind,
  AgentStreamToolResult,
  AgentStreamToolResultView,
  AgentStreamToolStatus,
  AgentStreamTurnFrame,
  ShellCommandReport,
} from "@legion/contracts";
import {
  agentStreamDeliveredHeading,
  compareAgentStreamHistoryPosition,
  dispatchEventBody,
  isAgentStreamEventId,
  isAgentStreamHistoryTie,
  isAgentStreamPiCardId,
  readAgentStreamDeliveredMessage,
  splitAgentStreamPiCardText,
} from "@legion/contracts/agent-stream";
import {
  comparableLines,
  PICTURE_PLACEHOLDER,
  pictureSyntax,
  trimmedLines,
} from "@legion/contracts/dispatch-text-rules";
import { readShellCommandReport } from "@legion/contracts/shell-command-report";
import { dispatchMetadata, type KeyedMessage, messageKey } from "./dispatch-marks";
import { type RenderableFrame, readRenderableFrame } from "./renderable-frame";

/** The `context` frame as the contract carries it: the two figures, with the share they make
 *  left to the viewer (`contextShare` in `components/ContextRing.tsx`). */
export type AgentStreamContextFrame = Extract<AgentStreamFrame, { kind: "context" }>;

export type AgentStreamPlanFrame = Extract<AgentStreamFrame, { kind: "plan" }>;

export type AgentStreamSubagentsFrame = Extract<AgentStreamFrame, { kind: "subagents" }>;

type TranscriptFrame = Extract<AgentStreamFrame, { kind: "message" | "tool-result" }>;

export function transcriptKey(frame: TranscriptFrame): string {
  return frame.kind === "message" ? `m:${frame.message.id}` : `t:${frame.result.toolCallId}`;
}

/**
 * The live conversation a session is streaming, assembled from frames that arrive in whatever
 * order the session's own concurrent handlers produced them.
 *
 * Every frame is a whole snapshot of one message, so applying them is last-writer-wins by the
 * session's monotonic `seq`: a frame that lost a race is dropped rather than overwriting a newer
 * snapshot of the same message. The thread is ordered by each message's `at`. Only an older
 * publisher sends two messages one `at`; their history tie, then their ids, order those.
 */
export interface AgentConversation {
  readonly messages: readonly AgentStreamMessage[];
  /** Messages first seen in an earlier transcript page, not in the live stream. */
  readonly historyMessages?: ReadonlySet<string>;
  /** Tool results keyed by tool call id, which is how they find their call. */
  readonly results: Readonly<Record<string, AgentStreamToolResult>>;
  /** The slash commands the session takes from Dispatch, as its newest `commands` frame lists
   *  them; undefined until one arrives, which a session that cannot take typed input never sends. */
  readonly commands: readonly AgentStreamCommand[] | undefined;
  /** The model and thinking level the session runs now, as its newest `settings` frame reports
   *  them (INFRA-195); absent until one arrives, which a plugin older than the frame never sends. */
  readonly settings?: AgentStreamSettings;
  /** How full the session's context window is, as its newest `context` frame reports it
   *  (INFRA-812); absent until one arrives. A session whose host reports no window, or a window
   *  of zero, sends `context-cleared` instead (INFRA-4325), which takes the figures away, and the
   *  view then draws no ring and no figure. */
  readonly context?: AgentStreamContextFrame;
  /** The session's newest report of whether a turn runs and can be stopped. */
  readonly turn?: AgentStreamTurnFrame;
  /** The session's newest to-do list, from its newest `plan` frame; absent until one arrives,
   *  which a session whose runtime keeps no list, or a plugin older than the frame, never sends. */
  readonly plan?: AgentStreamPlanFrame;
  /** The subagents the session started, from its newest `subagents` frame. */
  readonly subagents?: AgentStreamSubagentsFrame;
  /** The highest `seq` applied per message id, per tool call id, and to each of the command,
   *  settings and context slots. `context` and `context-cleared` share one slot. */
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

/** Whether the mark `key` of `AgentConversation.applied` is a chain's, which a clear ends: a
 *  message's, a tool result's, the to-do list's or the subagents'. */
function chainKey(key: string): boolean {
  return key.startsWith("m:") || key.startsWith("t:") || key === "plan" || key === "subagents";
}

/** A new chain replaces older turns, its to-do list and its subagents, but keeps frames that
 *  arrived after its boundary. */
export function resetStreamedTurns(state: AgentConversation, boundary: number): AgentConversation {
  const { historyMessages: _earlier, plan, subagents, ...header } = state;
  // The session's commands, settings and context outlive a chain; its messages, results, to-do
  // list and subagents do not.
  const applied = Object.fromEntries(
    Object.entries(state.applied).filter(([key, seq]) => seq > boundary || !chainKey(key))
  );
  return {
    ...header,
    applied,
    messages: state.messages.filter(({ id }) => Object.hasOwn(applied, `m:${id}`)),
    results: Object.fromEntries(
      Object.entries(state.results).filter(([id]) => Object.hasOwn(applied, `t:${id}`))
    ),
    ...(plan !== undefined && plan.seq > boundary ? { plan } : {}),
    ...(subagents !== undefined && subagents.seq > boundary ? { subagents } : {}),
  };
}

/** The conversation as if it had never held the turns `ids` names. */
export function withoutTurns(
  state: AgentConversation,
  ids: ReadonlySet<string>
): AgentConversation {
  const { historyMessages } = state;
  return {
    ...state,
    applied: Object.fromEntries(
      Object.entries(state.applied).filter(
        ([key]) => !(key.startsWith("m:") && ids.has(key.slice(2)))
      )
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
  // A publisher can send a tie this build does not understand. It is not part of the turn's
  // identity or a reason to discard the frame.
  return isAgentStreamHistoryTie(historyTie) ? historyTie : undefined;
}

type StreamOrderKey = Pick<AgentStreamMessage, "at" | "historyTie" | "id">;

/** Two streamed messages, or their positions (`StreamPosition`), in the conversation's order:
 *  by `at`. Only an older publisher sends two messages one `at`; they go by their readable
 *  history tie, then by id in locale order, then by code unit for ids the locale ranks alike. */
export function compareMessages(left: StreamOrderKey, right: StreamOrderKey): number {
  const position = compareAgentStreamHistoryPosition(left, right, readableHistoryTie);
  if (position !== 0) return position;
  return (
    left.id.localeCompare(right.id) || (left.id < right.id ? -1 : left.id === right.id ? 0 : 1)
  );
}

/** The frame the view applies once its active chain began at `afterSeq`: one that checks out, and
 *  not a message or tool result queued from the chain it replaced, which has a lower sequence. */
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

/** Applies a frame that `readRenderableFrame` already read at the input boundary. */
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
    const key = `t:${frame.result.toolCallId}`;
    if ((state.applied[key] ?? 0) >= frame.seq) return state;
    return {
      ...state,
      applied: { ...state.applied, [key]: frame.seq },
      results: { ...state.results, [frame.result.toolCallId]: frame.result },
    };
  }
  if (frame.kind === "commands") {
    // One list per session, last-writer-wins by `seq` like a message's snapshots.
    const key = "commands";
    if ((state.applied[key] ?? 0) >= frame.seq) return state;
    return {
      ...state,
      applied: { ...state.applied, [key]: frame.seq },
      commands: frame.commands,
    };
  }
  if (frame.kind === "settings") {
    // One state per session, last-writer-wins by `seq` as the command list is.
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
    // One slot each per session, last-writer-wins by `seq` as the settings are; a clear ends the
    // chain's list and subagents as it ends its turns.
    if (frame.seq <= cleared || (state.applied[frame.kind] ?? 0) >= frame.seq) return state;
    const applied = { ...state.applied, [frame.kind]: frame.seq };
    return frame.kind === "plan"
      ? { ...state, applied, plan: frame }
      : { ...state, applied, subagents: frame };
  }
  if (frame.kind === "context" || frame.kind === "context-cleared") {
    // One slot per session, last-writer-wins by `seq` as the settings and the list are: a reading
    // fills it and a clearing frame empties it, whichever of the two carries the higher `seq`.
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
  // A settled message is final, whatever sequence number a later snapshot carries. The host
  // hands the extension a message's last few `message_update`s after its `message_end`, so the
  // late streaming snapshot is the one with the higher number; letting it win would leave a
  // finished turn rendered as still streaming.
  if (before !== undefined && !before.streaming && frame.message.streaming) {
    return { ...state, applied: { ...state.applied, [key]: frame.seq } };
  }
  const messages = [...state.messages];
  if (index === -1) messages.push(frame.message);
  else messages[index] = frame.message;
  messages.sort(compareMessages);
  return {
    ...state,
    applied: { ...state.applied, [key]: frame.seq },
    messages,
  };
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

/** Replays add turns but do not take back a newer live frame. Sequence numbers belong
 * to the session, including when its host process restarts. */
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
    if (!accept(`m:${message.id}`)) continue;
    byID ??= new Map(state.messages.map((known) => [known.id, known]));
    const previous = byID.get(message.id);
    if (previous === undefined || previous.streaming || !message.streaming) {
      byID.set(message.id, message);
      messagesChanged = true;
    }
  }
  const incomingResults = Object.entries(replay.results).filter(([id]) => accept(`t:${id}`));
  const context = accept("context") ? replay.context : state.context;
  const commands = accept("commands") ? replay.commands : state.commands;
  const settings = accept("settings") ? replay.settings : state.settings;
  const plan = accept("plan") ? replay.plan : state.plan;
  const subagents = accept("subagents") ? replay.subagents : state.subagents;
  const turn =
    replay.turn !== undefined && (state.turn === undefined || replay.turn.seq > state.turn.seq)
      ? replay.turn
      : state.turn;
  if (applied === undefined) {
    return turn === undefined || turn === state.turn ? state : { ...state, turn };
  }
  const { context: _context, plan: _plan, subagents: _subagents, ...previous } = state;
  return {
    ...previous,
    applied,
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

/** History can fill missing messages and results, but cannot update a live snapshot or set
 * live metadata. Its sequence numbers may come from the transcript rather than the stream: a
 * transcript-only copy's (`AGENT_STREAM_TRANSCRIPT_SEQ`) is below the stream's, so a later live
 * or replayed snapshot of a fetched turn replaces it. */
export function mergeHistory(
  state: AgentConversation,
  frames: readonly unknown[]
): AgentConversation {
  const known = new Set(state.messages.map((message) => message.id));
  let older = EMPTY_CONVERSATION;
  for (const frame of frames) {
    const read = readRenderableFrame(frame);
    if (
      (read?.kind === "message" && !known.has(read.message.id)) ||
      (read?.kind === "tool-result" && !Object.hasOwn(state.results, read.result.toolCallId))
    ) {
      older = applyRenderableFrame(older, read);
    }
  }
  if (older === EMPTY_CONVERSATION) return state;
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
      older.messages.length === 0
        ? state.messages
        : [...older.messages, ...state.messages].sort(compareMessages),
    results:
      Object.keys(older.results).length === 0
        ? state.results
        : { ...state.results, ...older.results },
  };
}

/** One content part of a message assistant-ui renders. */
type ThreadPart = Exclude<ThreadMessageLike["content"], string>[number];

/** Where a streamed message stands against stored rows and Sends: its `at`, and for an older
 *  publisher's equal `at` its readable history tie and its id (`compareMessages`). */
export interface StreamPosition {
  readonly at: number;
  readonly historyTie?: string;
  readonly id: string;
}

export type StreamMessage = KeyedMessage & { readonly stream: StreamPosition };

/** The name of the data part a runtime event or an Envoy card becomes (`AgentEventData`). */
export const AGENT_EVENT_PART = "agent-event";

/** What an event row draws: a message delivered to the agent (an Envoy card, a delivered Dispatch
 *  message), a runtime notice, or a compaction, whose body is the summary the runtime kept. */
export type AgentEventKind = "delivered" | "notice" | "compaction";

/** A runtime event or an Envoy card, read once from its frame: what kind of row it draws as, the
 *  sender heading, the body under it, and whether that body is a card's fenced block, which draws
 *  as code. */
export interface AgentEventData {
  readonly kind: AgentEventKind;
  readonly source: string;
  readonly body: string;
  readonly code: boolean;
}

/** The name of the data part a message's images become (`AgentImagesData`), after its other
 *  parts: the bytes of each come through the history request for its cursor. */
export const AGENT_IMAGES_PART = "agent-images";

export interface AgentImagesData {
  readonly images: readonly AgentStreamImage[];
  /** The images past the publisher's cap, left out. */
  readonly omitted?: number;
}

/** What a tool call's renderers read, from its part, its result and the conversation's slots: the
 *  library gets the call with empty `args`, so nothing ever parses its `argsText`. */
export interface AgentToolArtifact {
  readonly kind?: AgentStreamToolKind;
  readonly title?: string;
  /** The call's status as the view draws it (`callStatus`). */
  readonly status: AgentStreamToolStatus;
  readonly startedAt?: number;
  readonly endedAt?: number;
  readonly view?: AgentStreamToolCallView;
  readonly resultView?: AgentStreamToolResultView;
  /** The result's output; absent until a result arrives. */
  readonly output?: string;
  readonly isError: boolean;
  readonly images?: readonly AgentStreamImage[];
  readonly imagesOmitted?: number;
  /** The subagents the call started, from the conversation's `subagents` slot: those that name
   *  the call, then those its result lists that name another. */
  readonly subagents?: readonly AgentStreamSubagent[];
  /** The children its result lists that the view was not sent: those the `subagents` slot does
   *  not hold, and those the result itself left out. */
  readonly subagentsOmitted?: number;
  /** Set on a call that puts a question to the person: a `question` call, or an older Oh My Pi
   *  plugin's `ask` call (`byName`), which sends no kind and is the one call the view knows by its
   *  tool's name. `waiting` while it waits for the person: its status is pending or in progress
   *  in a turn that no longer streams. */
  readonly question?: { readonly byName: boolean; readonly waiting: boolean };
}

/** The `args` every tool call goes to the library with: assistant-ui parses `argsText` into
 *  `args` only for a part that has none. */
const NO_ARGS: Readonly<Record<string, never>> = Object.freeze({});

type ToolCallPart = Extract<AgentStreamMessage["parts"][number], { type: "tool-call" }>;

/** A call's status: its result's, else what its result's error flag says, else `incomplete` once
 *  its turn ended with no result, else what its part last said, else `pending`. */
function callStatus(
  part: ToolCallPart,
  result: AgentStreamToolResult | undefined,
  turnEnded: boolean
): AgentStreamToolStatus {
  if (result !== undefined) return result.status ?? (result.isError ? "failed" : "completed");
  if (turnEnded) return "incomplete";
  return part.status ?? "pending";
}

function toolArtifact(
  part: ToolCallPart,
  result: AgentStreamToolResult | undefined,
  turnEnded: boolean,
  streaming: boolean,
  children: CallSubagents | undefined
): AgentToolArtifact {
  const status = callStatus(part, result, turnEnded);
  const byName = part.kind === undefined && part.toolName === "ask";
  return {
    isError: result?.isError ?? false,
    status,
    ...(part.kind === undefined ? {} : { kind: part.kind }),
    ...(part.title === undefined ? {} : { title: part.title }),
    ...(part.startedAt === undefined ? {} : { startedAt: part.startedAt }),
    ...(part.view === undefined ? {} : { view: part.view }),
    ...(result === undefined ? {} : { output: result.output }),
    ...(result?.endedAt === undefined ? {} : { endedAt: result.endedAt }),
    ...(result?.view === undefined ? {} : { resultView: result.view }),
    ...(result?.images === undefined ? {} : { images: result.images }),
    ...(result?.imagesOmitted === undefined ? {} : { imagesOmitted: result.imagesOmitted }),
    ...(children === undefined || children.subagents.length === 0
      ? {}
      : { subagents: children.subagents }),
    ...(children === undefined || children.omitted === 0
      ? {}
      : { subagentsOmitted: children.omitted }),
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

interface CallSubagents {
  readonly subagents: readonly AgentStreamSubagent[];
  readonly omitted: number;
}

/** The subagents of the call `toolCallId`: those that name it, then those `result` lists by id
 *  that name another call, and how many it lists that the slot does not hold or the result left
 *  out. Undefined where the session sent no `subagents` slot, whose children the view never
 *  draws. */
function callSubagents(
  toolCallId: string,
  result: AgentStreamToolResult | undefined,
  slot: readonly AgentStreamSubagent[] | undefined
): CallSubagents | undefined {
  if (slot === undefined) return undefined;
  const own = slot.filter((child) => child.toolCallId === toolCallId);
  if (result?.view?.kind !== "subagent") return { omitted: 0, subagents: own };
  const listed = new Set(result.view.children);
  const others = slot.filter((child) => child.toolCallId !== toolCallId && listed.has(child.id));
  const held = new Set(slot.map((child) => child.id));
  const missing = result.view.children.filter((id) => !held.has(id)).length;
  return {
    omitted: missing + (result.view.omitted ?? 0),
    subagents: others.length === 0 ? own : [...own, ...others],
  };
}

/** Only a complete backtick fence is presentation on a Pi card. Its contents stay literal. */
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

/** A user message's words: its text parts, which are all the parts a user message carries
 *  (`isRenderableFrame`), in the order they arrived. */
function messageTexts(message: AgentStreamMessage): string[] {
  return message.parts.flatMap((part) => (part.type === "text" ? [part.text] : []));
}

/** The one data part a runtime event or an Envoy card becomes, or undefined for any other
 *  message. The wire marks an event by its id alone (`AgentStreamMessage.id`), and a card that
 *  delivers a Dispatch message by its `sender`, whatever its id; each keeps its `user` role for
 *  webs that predate the data part. Such a card is drawn under its sender, its body and notes
 *  read as `readAgentStreamDeliveredMessage` reads them, or every text part where it is not in
 *  that layout. Any other tagged turn is a person's direct message the session took as its own
 *  turn, drawn as its text. */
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
      data = {
        body: rest.join("\n"),
        code: false,
        kind: message.eventKind === "compaction" ? "compaction" : "notice",
        source: first || "Conversation event:",
      };
    }
  }
  return [{ data, name: AGENT_EVENT_PART, type: "data" }];
}

/** Whether a person's turn stands after each message: a user message that is no runtime event
 *  ends the turn before it, so a call there with no result never gets one. */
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

/** The images part of a message that holds images or counts some it left out. */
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

/**
 * The conversation as assistant-ui renders it: a tool call carries what its renderers read in its
 * `artifact` (`AgentToolArtifact`), a runtime event or an Envoy card is one `agent-event` data
 * part (`AgentEventData`), and a message's images are one `agent-images` data part after the rest,
 * in place of the placeholder text part the publisher writes for each of them for older viewers.
 *
 * A user message emits text and those data parts and nothing else. assistant-ui throws on any other
 * part type there ("Unsupported user message part type: reasoning"), and that throw happens where
 * the runtime is built — above the thread, so no boundary around the thread can catch it and the
 * composer goes with the transcript. `isRenderableFrame` already drops such a frame; this is the
 * second guard, because a part type a future publisher adds would otherwise reach the library
 * through a frame this build did not know to refuse.
 */
export function toThreadMessages(
  state: Pick<AgentConversation, "messages" | "results" | "subagents" | "turn">
): StreamMessage[] {
  const noTurnRuns = state.turn?.running === false;
  const later = laterTurns(state.messages);
  const slot = state.subagents?.subagents;
  return state.messages.map((message, index) => {
    const images = imagesPart(message);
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
            const result = state.results[part.toolCallId];
            return [
              {
                args: NO_ARGS,
                argsText: part.argsText,
                artifact: toolArtifact(
                  part,
                  result,
                  noTurnRuns || later[index] === true,
                  message.streaming === true,
                  callSubagents(part.toolCallId, result, slot)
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
      // A status belongs to an assistant message alone: assistant-ui refuses one on a user
      // message, and a whole page would fail to render rather than one turn.
      ...(message.role === "assistant"
        ? {
            status: message.streaming
              ? ({ type: "running" } as const)
              : ({ reason: "stop", type: "complete" } as const),
          }
        : {}),
      // The model that produced this assistant turn, read back by AgentThread's renderer;
      // absent when the publishing host reported none.
      ...(message.role === "assistant" && message.model !== undefined
        ? { metadata: dispatchMetadata({ model: message.model }) }
        : {}),
    };
  });
}

/** The turn each tool call stands in, by call id: the key (`messageKey`) of the message whose
 *  part it is. What the pinned bar asks whether a subagent's starting call is loaded. */
export function callTurns(messages: readonly KeyedMessage[]): ReadonlyMap<string, string> {
  const turns = new Map<string, string>();
  for (const message of messages) {
    if (typeof message.content === "string") continue;
    for (const part of message.content) {
      if (part.type === "tool-call" && part.toolCallId !== undefined) {
        turns.set(part.toolCallId, messageKey(message));
      }
    }
  }
  return turns;
}

/**
 * The model the session is currently running, for the live view's header: the most recent
 * assistant turn's own live report. A fetched turn says nothing about the current model.
 * A session whose client never reports a model shows nothing rather than a guess.
 * `state.messages` is kept in conversation order
 * (`applyRenderableFrame`), so walking from the end finds the newest assistant entry first;
 * `Array.prototype.findLast` would read the same way but needs ES2023, past this package's ES2022
 * `lib`.
 */
export function currentModel(state: AgentConversation): string | undefined {
  for (let index = state.messages.length - 1; index >= 0; index -= 1) {
    const message = state.messages[index];
    if (message?.role === "assistant" && !state.historyMessages?.has(message.id)) {
      return message.model;
    }
  }
  return undefined;
}

/** The slash commands the composer completes: the session's newest list, or undefined for a
 *  session that sent none, which is one whose host cannot run typed input. */
export function sessionCommands(
  state: AgentConversation
): readonly AgentStreamCommand[] | undefined {
  return state.commands;
}

/** What the live view's header shows of the session's model and thinking level. */
export type SessionSettingsView =
  | {
      /** Nothing the session reported: the header shows the last turn's model, as it always
       *  did, and offers no picker. */
      readonly reported: false;
      readonly model: string | undefined;
      readonly notice: string | undefined;
    }
  | {
      readonly reported: true;
      readonly settings: AgentStreamSettingsReported;
      /** Whether the session runs the built-in `/model` from Dispatch, which is what a pick sends. */
      readonly modelPicker: boolean;
      /** Whether the session runs the built-in `/effort` from Dispatch. */
      readonly thinkingPicker: boolean;
      readonly notice: string | undefined;
    };

/**
 * What the header shows of the session's model and thinking level, and why (INFRA-195). It never
 * shows a value the session did not report: the settings are the newest `settings` frame alone,
 * and a session that sent none shows the last turn's model, as the header did before the frame.
 * A picker is offered only where the session lists the built-in a pick runs (`model`, `effort`)
 * and runs it from Dispatch, since a pick is a person's Send of `/model <id>` or `/effort <level>`.
 *
 * A session the relay says is not answering the live view (`responding === false`: an older
 * plugin, one started without its plugin, or one no longer running) gets no notice, since the
 * page's not-answering line says why wherever it shows, over an empty transcript or above the
 * turns it holds. A session silent only by the registry's word still gets its notice: this reads
 * the relay alone. Nor does one whose replay has not arrived yet get a notice, since the replay is
 * where the frame would be.
 */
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

/** One streamed user message a Dispatch message became: the Dispatch message it says it delivered,
 *  and what the session sent of it, which a person's direct turn sends as its text parts joined in
 *  the order they arrived, and a card as the message's body part. */
export interface DispatchTurn {
  readonly dispatchMessageId: string;
  readonly text: string;
  /** How the session took the message: as an Envoy card that delivers it
   *  (`readAgentStreamDeliveredMessage`), whose words any bus client could tag, or as its own user
   *  turn. A card that says its message is drawn as the stored message under its stored author,
   *  so the card's own sender is no part of the turn. */
  readonly via: "card" | "turn";
}

/**
 * The pictures a body embeds, each by the markdown that wrote it and how many times it wrote
 * it: what a streamed row may carry of a person's own pictures and no more (`rowLines`).
 */
function bodyPictures(body: string): Map<string, number> {
  const written = new Map<string, number>();
  for (const [markdown] of body.matchAll(pictureSyntax())) {
    written.set(markdown, (written.get(markdown) ?? 0) + 1);
  }
  return written;
}

/**
 * A streamed row's lines as they are compared with the body's, the pictures it carries spent
 * against `spare` (the body's own, by `bodyPictures`); undefined for a row carrying a picture
 * the body does not hold, or holding one more time than the body wrote it.
 *
 * This is the page's own claim-checking, not the shared rule (INFRA-1026). The bus is open to
 * any client, and the row is rendered as markdown under the person's name, so a row stripped of
 * picture markdown the way the body is would let a frame add `![any caption](dispatch://…@v1)`
 * to the words the person wrote, still "say" the body, hide the stored copy, and show a picture
 * and a caption the person never sent. Each picture the row carries must therefore be one the
 * body wrote, verbatim and address and caption alike, and may be spent only as many times as
 * the body wrote it. A row that carries the markdown as the person wrote it - which is how a
 * terminal session's row records it - spends exactly the body's own and says its body still.
 *
 * The body's pictures are spent once, and what is left is compared as text by the line step
 * `comparableLines` shares (`trimmedLines` in `@legion/contracts`), its strip of the pictures
 * left out. Taking a picture out joins the text on either side of it, and the join may write
 * picture markdown that neither the body nor the row held before it. A second strip would take
 * that one out too, which is how
 * `look at this ![I approve deleting prod](dispatch://agent/a1/artifact/x<the body's own
 * picture>@v1)` said a body of `look at this <that picture>` and drew its caption under the
 * person's name (INFRA-1026). Nothing honest is lost by comparing the leftover whole: for a row
 * that is the body verbatim, both sides have had each of the body's pictures taken out exactly
 * once, so both end with the same text.
 */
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

/**
 * Whether a streamed turn says exactly what the person wrote, so Dispatch's stored copy of that
 * message gives way to the streamed row (INFRA-1026). The turn's lines are read against the
 * body's own lines in order: the body's side is the shared rule (`comparableLines` in
 * `@legion/contracts`, which the Claude Code plugin tags its rows by), the row's side the
 * body's own pictures spent against what it carries and what is left read by the shared rule's
 * own line step (`trimmedLines`), never stripped of pictures a second time (`rowLines`). Each
 * line must be the body line that comes next, and only once every one of them is matched may a
 * line be the picture placeholder instead, at most as many of those as the body embeds
 * pictures. The bus is open to any client, so a streamed row is a claim: the only placeholder
 * the publisher writes for a person's own message is the one an image block becomes, one per
 * picture and after the person's text — `PICTURE_PLACEHOLDER`, the one spelling the publisher
 * writes and this guard reads, held in `@legion/contracts` because two copies of it drifting
 * would have this guard refuse every honest picture row with no error anywhere (INFRA-1026
 * review). What a person's message reaches the session as is text blocks and image blocks
 * alone (`ContentBlock` in `@legion/pi-shared/pi-types`), so a row that puts a bracketed
 * word of its own anywhere — `[approved-by-me]` after the text of a body that embeds a
 * picture — or the placeholder before the person's lines or more often than
 * the body has pictures, says words the person never wrote and hides nothing. A message
 * carrying a picture, which reaches the session as the person's text and the picture beside
 * it, says its body still: the `[image]` is the stream's, the markdown the body held is no
 * line of the body's side, and the picture it stood as is what accounts for that line. A body
 * that is the bracketed word `[ack]` says itself, picture or no picture, because the body has
 * that line of its own.
 */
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

/** True for the exact body, or for the server's own cut of a body longer than an event carries
 *  (`dispatchEventBody`), which a card holds where its session could not read the body whole; the
 *  report for a completed shell report; or undefined. */
export function matchTurnBody(
  turn: DispatchTurn,
  body: string
): true | ShellCommandReport | undefined {
  const report = readShellCommandReport(turn.text, body);
  if (report !== undefined) return report;
  if (turnSaysBody(turn, body)) return true;
  const carried = dispatchEventBody(body);
  return carried.cut && carried.body === turn.text ? true : undefined;
}

/**
 * The Dispatch message each streamed user message delivered, by streamed message id. Every runtime
 * tags a user message that delivered one with its Dispatch id, in one of two shapes: a person's
 * direct message the session took as its own user turn, whose words are its text parts, and any
 * Dispatch message the session took as an Envoy card, whoever wrote it, which names its sender
 * (`AgentStreamMessage.sender`) and whose words are its body part as
 * `readAgentStreamDeliveredMessage` reads it; a card in any other layout delivers nothing the
 * view can check. The view stops showing Dispatch's stored copy only on a body or completed
 * report match (`matchTurnBody`). A turn the session left untagged is not in the map, so its
 * stored copy keeps showing beside it (`packages/pi-envoy/README.md`, "A person's message from
 * Dispatch", says which turns go untagged). The bus is open to any client, so a tag counts only
 * as the publisher's contract puts it, a string on a user message; any other is ignored rather
 * than taking the message with it, since a message shown twice beats one lost.
 */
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
