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
  AgentStreamToolCallView,
  AgentStreamToolKind,
  AgentStreamToolResult,
  AgentStreamToolResultView,
  AgentStreamToolStatus,
  AgentStreamTurnFrame,
} from "@legion/contracts";
import {
  agentStreamDeliveredHeading,
  compareAgentStreamHistoryPosition,
  isAgentStreamEventId,
  isAgentStreamHistoryTie,
  isAgentStreamPiCardId,
  readAgentStreamDeliveredMessage,
  splitAgentStreamPiCardText,
} from "@legion/contracts/agent-stream";
import { PICTURE_PLACEHOLDER } from "@legion/contracts/dispatch-text-rules";
import { dispatchMetadata, type KeyedMessage } from "./dispatch-marks";
import { type RenderableFrame, readRenderableFrame } from "./renderable-frame";

/** The `context` frame as the contract carries it: the two figures, with the share they make
 *  left to the viewer (`contextShare` in `components/ContextRing.tsx`). */
export type AgentStreamContextFrame = Extract<AgentStreamFrame, { kind: "context" }>;

export type AgentStreamPlanFrame = Extract<AgentStreamFrame, { kind: "plan" }>;

export type AgentStreamSubagentsFrame = Extract<AgentStreamFrame, { kind: "subagents" }>;

type TranscriptFrame = Extract<AgentStreamFrame, { kind: "message" | "tool-result" }>;

/** The key a transcript record goes by in `AgentConversation.applied` and in the record order a
 *  replay or a page proves (`AgentHistory.predecessors`): a message by its id, a tool result by
 *  its call's. Only `readTranscriptKey` reads one back. */
export function transcriptKey(frame: TranscriptFrame): string {
  return frame.kind === "message"
    ? messageRecordKey(frame.message.id)
    : resultRecordKey(frame.result.toolCallId);
}

/** The key of the message `id` (`transcriptKey`). */
export function messageRecordKey(id: string): string {
  return `m:${id}`;
}

/** The key of the result of the call `toolCallId` (`transcriptKey`). */
export function resultRecordKey(toolCallId: string): string {
  return `t:${toolCallId}`;
}

/** The record a key of `transcriptKey` names, or undefined for any other key, such as a slot's of
 *  `AgentConversation.applied`. */
export function readTranscriptKey(
  key: string
): { readonly kind: "message" | "tool-result"; readonly id: string } | undefined {
  if (key.startsWith("m:")) return { id: key.slice(2), kind: "message" };
  if (key.startsWith("t:")) return { id: key.slice(2), kind: "tool-result" };
  return undefined;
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
  return readTranscriptKey(key) !== undefined || key === "plan" || key === "subagents";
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
    messages: state.messages.filter(({ id }) => Object.hasOwn(applied, messageRecordKey(id))),
    results: Object.fromEntries(
      Object.entries(state.results).filter(([id]) => Object.hasOwn(applied, resultRecordKey(id)))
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
    const key = resultRecordKey(frame.result.toolCallId);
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
  const key = messageRecordKey(frame.message.id);
  if ((state.applied[key] ?? 0) >= frame.seq) return state;
  const index = state.messages.findIndex((message) => message.id === frame.message.id);
  const before = index === -1 ? undefined : state.messages[index];
  // A settled message is final, whatever sequence number a later snapshot carries. The host
  // hands the extension a message's last few `message_update`s after its `message_end`, so the
  // late streaming snapshot is the one with the higher number; letting it win would leave a
  // finished turn rendered as still streaming.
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

/** The ids a message frame takes the place of (`supersedes`), its own aside; none where this
 *  build cannot read the field, which then shows the frame as one without it. */
function supersededIds(frame: Extract<AgentStreamFrame, { kind: "message" }>): readonly string[] {
  const { supersedes } = frame as { readonly supersedes?: unknown };
  if (!Array.isArray(supersedes) || !supersedes.every((id) => typeof id === "string")) return [];
  return supersedes.filter((id) => id !== frame.message.id);
}

/** `state` without the messages `frame` supersedes, unless it holds one at a higher `seq`. Each
 *  superseded id keeps the frame's `seq`, so an older frame of it, live or replayed, draws no copy
 *  again. */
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
    if (!accept(messageRecordKey(message.id))) continue;
    byID ??= new Map(state.messages.map((known) => [known.id, known]));
    const previous = byID.get(message.id);
    if (previous === undefined || previous.streaming || !message.streaming) {
      byID.set(message.id, message);
      messagesChanged = true;
    }
  }
  // A replay's message that supersedes a copy leaves the copy's id applied with no message of it
  // (`withoutSuperseded`): the page drops a copy it holds at a lower `seq`.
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
 *  sender heading, the body under it, whether that body is a card's fenced block, which draws
 *  as code, and, on a notice about subagents, the ids of the children it is about. */
export interface AgentEventData {
  readonly kind: AgentEventKind;
  readonly source: string;
  readonly body: string;
  readonly code: boolean;
  readonly subagentIds?: readonly string[];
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
  /** The result's output as drawn (`shownOutput`); absent until a result arrives. */
  readonly output?: string;
  readonly isError: boolean;
  readonly images?: readonly AgentStreamImage[];
  readonly imagesOmitted?: number;
  /** The children the call started, each as its row draws it (`callChildren`). */
  readonly children?: readonly CallChild[];
  /** The children its result lists that the view was sent nothing of, and those the result
   *  itself left out. */
  readonly childrenOmitted?: number;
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

/** A call's status: its result's, else what its result's error flag says, else what its part last
 *  said, else `incomplete` once its turn ended with no result, else `pending`. So the view never
 *  overrides a status its publisher sent: only an older publisher's call, which carries none, reads
 *  a status the view decides. */
function callStatus(
  part: ToolCallPart,
  result: AgentStreamToolResult | undefined,
  turnEnded: boolean
): AgentStreamToolStatus {
  if (result !== undefined) return result.status ?? (result.isError ? "failed" : "completed");
  if (part.status !== undefined) return part.status;
  return turnEnded ? "incomplete" : "pending";
}

/** A result's output as the view draws it, beside the result's images. The publisher writes a
 *  placeholder line for each image of the result, for viewers older than `images`, so one such
 *  line goes for each image the result lists, the first ones first; any other stays, as for an
 *  image past the cap or a line of the tool's own that reads the same. */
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
  return {
    isError: result?.isError ?? false,
    status,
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

/** A child a subagent call started, as its row draws it: its title, its kind of agent, its state
 *  and the cursor of its own transcript, where its runtime records one. */
export type CallChild = AgentStreamStartedChild;

interface CallChildren {
  readonly children: readonly CallChild[];
  readonly omitted: number;
}

/** A child as the `subagents` frame holds it, with the kind and cursor its call's result sent
 *  where the frame's entry lacks them: the frame's state is the newer one. */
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

/**
 * The children of the call `toolCallId`, in the order its result lists them, then those of the
 * `subagents` frame that name the call and the result does not list. Each listed child is drawn
 * from the frame where the frame holds it, else from the entry the result sent for it
 * (`started`), which keeps its title and last state once the frame has dropped it; a listed child
 * neither holds is counted as left out, with those the result itself left out. Undefined where
 * there is no child to draw and none left out, whose rows are then the tasks the call asked for.
 */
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
export function messageTexts(message: AgentStreamMessage): string[] {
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
        ...(message.subagentIds === undefined ? {} : { subagentIds: message.subagentIds }),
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

/** What converting a message reads besides the message itself (`convertMessage`): whether its
 *  turn has ended, where it has calls, and each of its calls' result and the children drawn under
 *  it, in the order of its calls. */
interface ConversionInputs {
  readonly children: readonly (CallChildren | undefined)[];
  readonly ended: boolean;
  readonly results: readonly (AgentStreamToolResult | undefined)[];
}

/** A message's last conversion, none where it draws no row, with what it read and the
 *  `subagents` frame its calls' children were read from. */
interface Converted extends ConversionInputs {
  readonly message: StreamMessage | undefined;
  readonly slot: readonly AgentStreamSubagent[] | undefined;
}

/** Each message's last conversion, by the frame's message object: a conversation change keeps
 *  the object of every message it does not change. */
const CONVERTED = new WeakMap<AgentStreamMessage, Converted>();

/** Whether two plain values hold the same data: one primitive, two dates of one time, or two
 *  arrays or objects whose own entries are each the same. */
export function sameValue(left: unknown, right: unknown): boolean {
  if (Object.is(left, right)) return true;
  if (typeof left !== "object" || typeof right !== "object" || left === null || right === null) {
    return false;
  }
  if (left instanceof Date || right instanceof Date) {
    return left instanceof Date && right instanceof Date && left.getTime() === right.getTime();
  }
  if (Array.isArray(left) !== Array.isArray(right)) return false;
  const keys = Object.keys(left);
  return (
    keys.length === Object.keys(right).length &&
    keys.every(
      (key) =>
        Object.hasOwn(right, key) &&
        sameValue((left as Record<string, unknown>)[key], (right as Record<string, unknown>)[key])
    )
  );
}

/** `message` as assistant-ui renders it (`toThreadMessages`), from it and `inputs` alone; none
 *  where it draws no row. */
function convertMessage(
  message: AgentStreamMessage,
  { children, ended, results }: ConversionInputs
): StreamMessage | undefined {
  const images = imagesPart(message);
  // A settled reply with no part, picture or model would draw an empty row where the runtime's
  // own terminal draws none: a publisher settles a reply that failed or stopped before it wrote
  // anything that way, and its error, if it has one, follows as an event of its own.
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
 *
 * A message the conversation keeps, whose calls' results, turn and children are as they were,
 * keeps its converted object, so assistant-ui keeps its message and does not draw its turn again.
 */
export function toThreadMessages(
  state: Pick<AgentConversation, "messages" | "results" | "turn"> & {
    readonly subagents?: Pick<AgentStreamSubagentsFrame, "subagents">;
  }
): StreamMessage[] {
  const noTurnRuns = state.turn?.running === false;
  const later = laterTurns(state.messages);
  const slot = state.subagents?.subagents;
  return state.messages.flatMap<StreamMessage>((message, index) => {
    const calls = message.parts.filter((part): part is ToolCallPart => part.type === "tool-call");
    const results = calls.map((call) => state.results[call.toolCallId]);
    const ended = calls.length > 0 && (noTurnRuns || later[index] === true);
    const kept = CONVERTED.get(message);
    const keeps =
      kept !== undefined &&
      kept.ended === ended &&
      kept.results.length === results.length &&
      kept.results.every((result, at) => result === results[at]);
    if (keeps && (calls.length === 0 || kept.slot === slot)) return kept.message ?? [];
    // The `subagents` frame holds every call's children, so a frame about one call is a new frame
    // for each: the message converts again only where its own calls' children changed.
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
