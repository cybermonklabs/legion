import {
  AssistantRuntimeProvider,
  type ThreadMessageLike,
  useExternalStoreRuntime,
} from "@assistant-ui/react";
import type {
  AgentStreamCommand,
  AgentStreamSendState,
  MessageDeliveryMode,
} from "@legion/contracts";
import {
  completedShellOutput,
  MOVED_ACCEPTED_SEND_REPLY,
  shellCommandFrom,
} from "@legion/contracts/agent-stream";
import {
  type ReactNode,
  type Ref,
  useCallback,
  useLayoutEffect,
  useMemo,
  useRef,
  useState,
} from "react";
import { dispatchNow, subscribeDispatchClock } from "../../api/dispatch-clock";
import type { AgentComment, AgentCommentRow } from "../../api/read-shapes";
import {
  DISPATCH_TURN_PREFIX,
  dispatchId,
  rowKeyFromSendId,
  sendRowId,
  streamId,
} from "../../lib/dispatch-turn-id";
import { compareTimestamps } from "../../lib/timestamps";
import { withdrawnFromSession } from "../agents/attempts";
import { answeredId, rowPosts } from "../agents/exchange-delivery";
import type { SessionSends } from "../conversation/useSessionSends";
import { isViewer } from "../refs/actor";
import { postDeletion } from "../refs/post-marks";
import { AgentThread, type SendAgainControl, type StopPresentation } from "./AgentThread";
import type { PictureReadReports } from "./agent-images-part";
import {
  type AgentConversation,
  type DispatchTurn,
  dispatchTurns,
  matchTurnBody,
  type StreamMessage,
  type StreamPosition,
  toThreadMessages,
  type UnreadSend,
  unreadSends,
} from "./conversation";
import {
  type DispatchAuthor,
  type DispatchMarks,
  dispatchMetadata,
  type KeyedMessage,
  messageKey,
} from "./dispatch-marks";
import { useFirstScreen } from "./first-screen";
import { type LivePlace, useLiveViews } from "./live-views";
import { type SessionHeld, sendStatusMarks, sendStatusTimes } from "./send-status";
import { type SendTake, sendTakes } from "./send-takes";
import { acceptWindowEnd } from "./send-window";
import { shellCommandContent } from "./shell-output-part";
import { RememberedSubagents } from "./subagent-memory";
import type { LineHold } from "./use-live-follow";
import {
  placeSendRows,
  type ReconciledRows,
  type SendRowsCommit,
  type SendSlot,
  sendMessageId,
  sendSlotBody,
  type TranscriptMessage,
  type TranscriptSend,
  takesTurn,
  useSendRows,
} from "./use-send-rows";
import type { AgentHistoryView, AgentStreamStatus, GapControl } from "./useAgentStream";

function otherAuthor(post: AgentComment, viewer: string | undefined): DispatchAuthor | undefined {
  return isViewer(post.author, viewer)
    ? undefined
    : { actor: post.author, issue: post.issue_key ?? undefined };
}

function correctionMarks(post: AgentComment): DispatchMarks {
  return { deleted: postDeletion(post) ?? undefined, edited: post.edited_at ?? undefined };
}

function localSendContent(
  content: KeyedMessage["content"],
  body: string,
  exact: boolean,
  report: string | undefined
): KeyedMessage["content"] {
  if (report === undefined && !exact) return content;
  const original = { text: body, type: "text" as const };
  return report === undefined ? [original] : shellCommandContent(body, [report], content);
}

function sendRow(
  slot: SendSlot,
  message: Omit<TranscriptMessage, "id">,
  marks: DispatchMarks,
  storedAt?: string,
  stream?: StreamPosition,
  noTurn = false
): TranscriptSend {
  const held = slot.kind === "held" || (slot.kind === "bound" && slot.held);
  const bound = slot.kind === "bound" && !slot.held;
  return {
    awaitsTurn: stream === undefined && !noTurn && takesTurn(slot) ? true : undefined,
    bound: bound ? true : undefined,
    message: {
      ...message,
      id: sendRowId(slot.rowKey),
      metadata: dispatchMetadata({ ...marks, heldSendRowKey: held ? slot.rowKey : undefined }),
    },
    restored: slot.restored,
    storedAt,
    stream,
  };
}

interface StoredShellReport {
  firstAt: string;
  readonly outputs: Set<string>;
}

interface StoredShellReports {
  readonly byCommand: ReadonlyMap<string, StoredShellReport>;
  readonly replies: ReadonlySet<string>;
}

interface ShellEcho {
  readonly frame: StreamMessage;
  readonly drawn: TranscriptMessage | undefined;
  readonly output: string | undefined;
}

function collectStoredShellReports(
  stored: readonly AgentComment[],
  storedById: ReconciledRows["storedById"],
  sessionId: string
): StoredShellReports {
  const byCommand = new Map<string, StoredShellReport>();
  const replies = new Set<string>();
  for (const reply of stored) {
    const answered = answeredId(reply);
    if (reply.author.kind !== "session" || reply.author.id !== sessionId || answered === null) {
      continue;
    }
    const command = storedById.get(answered);
    if (command?.author.kind !== "user") continue;
    const output = completedShellOutput(reply.body, command.body);
    if (output === undefined) continue;
    const report = byCommand.get(command.id);
    if (report === undefined) {
      byCommand.set(command.id, { firstAt: reply.created_at, outputs: new Set([output]) });
    } else {
      if (compareTimestamps(reply.created_at, report.firstAt) < 0)
        report.firstAt = reply.created_at;
      report.outputs.add(output);
    }
    replies.add(reply.id);
  }
  return { byCommand, replies };
}

function collectAnswered(stored: readonly AgentComment[], sessionId: string): ReadonlySet<string> {
  const answered = new Set<string>();
  for (const reply of stored) {
    if (reply.author.kind !== "session" || reply.author.id !== sessionId) continue;
    const id = answeredId(reply);
    if (id !== null && reply.body !== MOVED_ACCEPTED_SEND_REPLY) answered.add(id);
  }
  return answered;
}

function indexDrawnRows(previous: readonly TranscriptMessage[] | undefined) {
  if (previous === undefined) return undefined;
  let drawn: Map<string, TranscriptMessage> | undefined;
  let borrowed: Map<string, string> | undefined;
  for (const row of previous) {
    if (row.role !== "user") continue;
    drawn ??= new Map();
    const key = messageKey(row);
    drawn.set(key, row);
    if (key !== row.id && !drawn.has(row.id)) drawn.set(row.id, row);
    if (row.stream !== undefined && row.id.startsWith(DISPATCH_TURN_PREFIX)) {
      borrowed ??= new Map();
      borrowed.set(row.stream.id, row.id);
    }
  }
  return drawn === undefined ? undefined : { borrowed, drawn };
}

function borrowStreamIds(
  timeline: TranscriptMessage[],
  streamedCount: number,
  drawn: ReadonlyMap<string, TranscriptMessage>,
  borrowed: ReadonlyMap<string, string> | undefined
): void {
  let neededStoredIds: Set<string> | undefined;
  for (let index = 0; index < streamedCount; index++) {
    const row = timeline[index];
    if (row?.role !== "user" || row.stream === undefined) continue;
    const key = messageKey(row);
    let id = borrowed?.get(row.stream.id);
    if (id !== undefined) {
      if (neededStoredIds === undefined) {
        neededStoredIds = new Set();
        for (let at = streamedCount; at < timeline.length; at++) {
          const storedRow = timeline[at];
          if (storedRow !== undefined) neededStoredIds.add(storedRow.id);
        }
      }
      if (neededStoredIds.has(id)) id = undefined;
    }
    if (id === undefined && key.startsWith(DISPATCH_TURN_PREFIX)) {
      const before = drawn.get(key);
      if (before?.id === key && before.stream === undefined) id = key;
    }
    if (id !== undefined) {
      timeline[index] = {
        ...row,
        id,
        metadata: dispatchMetadata({ ...row.metadata?.custom, turn: key === id ? undefined : key }),
      };
    }
  }
}

function mergeTranscript(
  stream: readonly StreamMessage[],
  turns: ReadonlyMap<string, DispatchTurn>,
  unread: ReadonlyMap<string, UnreadSend>,
  stored: readonly AgentComment[],
  knownTakes: ReadonlyMap<string, SendTake>,
  previous: readonly TranscriptMessage[] | undefined,
  shellReports: StoredShellReports,
  answered: ReadonlySet<string>,
  rows: ReconciledRows,
  sessionId: string,
  viewer: string | undefined,
  windowClock: number | undefined,
  sessionListed: boolean | undefined,
  sessionHeld: SessionHeld | undefined,
  turnRunning: boolean,
  rowsSince: number | undefined,
  reportsSaved: boolean
) {
  const { byMessage, deferred, posted, slots, storedById } = rows;
  const timeline: TranscriptMessage[] = [];
  const local = new Map<string, TranscriptSend>();
  const deferredPlaces = new Map<string, StreamPosition | null>();
  const shellEchoes = new Map<string, ShellEcho>();
  const priorRows = indexDrawnRows(previous);
  const holders = new Map<string, string>();
  const observedTakes = new Map<string, StreamPosition>();
  const carried = new Set<string>();
  const unreadStates = new Map<string, AgentStreamSendState>();
  for (const { id } of stream) {
    const read = turns.get(id);
    if (read !== undefined) unreadStates.delete(read.dispatchMessageId);
    const send = unread.get(id);
    if (send !== undefined) unreadStates.set(send.dispatchMessageId, send.state);
  }
  let staleAt: number | undefined;
  const now = dispatchNow() ?? Date.now();

  let streamIds: Set<string> | undefined;
  function hasStreamRow(id: string): boolean {
    if (streamIds === undefined) {
      streamIds = new Set();
      for (const frame of stream) streamIds.add(frame.id);
    }
    return streamIds.has(id);
  }

  function storedRowKey(source: AgentComment): string {
    const slot = byMessage.get(source.id);
    return slot === undefined ? dispatchId(source.id) : sendRowId(slot.rowKey);
  }

  function addUser(message: TranscriptMessage, marks: DispatchMarks, source: AgentComment): void {
    const withdrawn = withdrawnFromSession(source.deliveries, sessionId);
    const slot = byMessage.get(source.id);
    const state = unreadStates.get(source.id);
    const shown =
      !withdrawn &&
      (state !== undefined || (message.stream === undefined && !carried.has(source.id)));
    const status = shown
      ? sendStatusMarks(source, {
          answered: answered.has(source.id),
          held: sessionHeld,
          listed: sessionListed,
          now,
          reportsSaved,
          rowsSince,
          sessionId,
          state,
          storedById,
          turnRunning,
          watched: slot !== undefined,
        })
      : {};
    for (const at of shown ? sendStatusTimes(source, sessionId) : []) {
      if (at > now) staleAt = Math.min(staleAt ?? at, at);
    }
    const sourceMarks = withdrawn
      ? { ...marks, withdrawnBody: answered.has(source.id) ? "" : source.body }
      : { ...marks, ...status };
    if (slot === undefined) {
      timeline.push({ ...message, metadata: dispatchMetadata(sourceMarks) });
      return;
    }
    const end =
      message.stream === undefined && takesTurn(slot) ? acceptWindowEnd(source) : undefined;
    const passed = end !== undefined && windowClock !== undefined && windowClock > end;
    if (end !== undefined && !passed) staleAt = Math.min(staleAt ?? end, end);
    local.set(
      slot.rowKey,
      sendRow(
        slot,
        message,
        { ...sourceMarks, dispatchTurn: dispatchId(source.id), turn: undefined },
        source.created_at,
        message.stream,
        passed
      )
    );
  }

  function storedTime(message: AgentComment): string {
    const report = shellReports.byCommand.get(message.id);
    if (report === undefined || byMessage.has(message.id)) return message.created_at;
    return priorRows?.drawn.get(dispatchId(message.id))?.storedAt ?? report.firstAt;
  }

  function addStored(message: AgentComment, stream?: StreamPosition): void {
    const storedAt = storedTime(message);
    const id = dispatchId(message.id);
    const corrected = correctionMarks(message);
    if (message.author.kind === "session" && message.author.id === sessionId) {
      timeline.push({
        content: [{ text: message.body, type: "text" }],
        createdAt: new Date(storedAt),
        id,
        metadata: dispatchMetadata({ ...corrected, dispatch: true }),
        role: "assistant",
        status: { reason: "stop", type: "complete" },
        storedAt,
      });
      return;
    }
    const outputs = shellReports.byCommand.get(message.id)?.outputs;
    const echo = shellEchoes.get(message.id);
    let first: TranscriptMessage | undefined;
    if (
      message.author.kind === "user" &&
      !byMessage.has(message.id) &&
      shellCommandFrom(message.body) !== undefined
    ) {
      const known = priorRows?.drawn.get(id);
      const keepsFrame =
        known?.stream !== undefined &&
        !known.id.startsWith(DISPATCH_TURN_PREFIX) &&
        (known.id === echo?.drawn?.id || !hasStreamRow(known.stream.id));
      first = known?.id === id || keepsFrame ? known : echo?.drawn;
      if (outputs === undefined) first ??= echo?.frame;
    }
    // A take this tab saw before its frame left the replay places the stored copy where that take
    // frame did (`sendTakes`); native history brings the frame itself back.
    const observed =
      first === undefined && stream === undefined && !unreadStates.has(message.id)
        ? knownTakes.get(message.id)
        : undefined;
    const content =
      outputs === undefined && echo === undefined
        ? [{ text: message.body, type: "text" as const }]
        : shellCommandContent(
            message.body,
            outputs ?? (echo?.output === undefined ? [] : [echo.output]),
            first?.content
          );
    addUser(
      {
        content,
        createdAt: first?.createdAt ?? new Date(storedAt),
        id: first?.id ?? id,
        role: "user",
        storedAt: first === undefined && observed === undefined ? storedAt : first?.storedAt,
        stream: first?.stream ?? stream ?? observed,
      },
      {
        ...corrected,
        author: otherAuthor(message, viewer),
        turn: first === undefined || first.id === id ? undefined : id,
      },
      message
    );
  }

  function storedMessage(id: string): AgentComment | undefined {
    const slot = byMessage.get(id);
    return storedById.get(id) ?? (slot?.kind === "posted" ? slot.message : undefined);
  }

  const taken = new Set<string>();
  const replaced = new Set<string>();
  for (const frame of stream) {
    const waiting = deferred.get(frame.id);
    if (waiting !== undefined) {
      const { matchesBody, slot } = waiting;
      if (matchesBody) {
        deferredPlaces.set(slot.rowKey, deferredPlaces.has(slot.rowKey) ? null : frame.stream);
      }
      holders.set(frame.id, sendRowId(slot.rowKey));
      continue;
    }
    const waits = unread.get(frame.id);
    if (waits !== undefined) {
      const source = storedMessage(waits.dispatchMessageId);
      if (source !== undefined) {
        holders.set(frame.id, storedRowKey(source));
        continue;
      }
      if (unreadStates.get(waits.dispatchMessageId) !== waits.state) {
        replaced.add(frame.id);
        continue;
      }
    }
    const turn = turns.get(frame.id);
    const id = streamId(frame.id);
    const message = id === frame.id ? frame : { ...frame, id };
    holders.set(frame.id, id);
    if (turn === undefined) {
      timeline.push(message);
      continue;
    }
    carried.add(turn.dispatchMessageId);
    const slot = byMessage.get(turn.dispatchMessageId);
    const source = storedMessage(turn.dispatchMessageId);
    const match = source === undefined ? undefined : matchTurnBody(turn, source.body);
    if (source === undefined || match === undefined) {
      timeline.push(message);
      continue;
    }
    if (!observedTakes.has(source.id)) observedTakes.set(source.id, frame.stream);
    const report = match === true ? undefined : match;
    const outputs = shellReports.byCommand.get(source.id)?.outputs;
    if (
      slot === undefined &&
      turn.via !== "event" &&
      source.author.kind === "user" &&
      shellCommandFrom(source.body) !== undefined
    ) {
      const echo = shellEchoes.get(source.id);
      const differs =
        report !== undefined &&
        (outputs !== undefined
          ? !outputs.has(report)
          : echo?.output !== undefined && echo.output !== report);
      if (differs) {
        timeline.push(message);
        continue;
      }
      const prior = priorRows?.drawn.get(message.id);
      const before = prior?.id === message.id ? prior : undefined;
      const canonical = dispatchId(source.id);
      const key = before === undefined ? undefined : messageKey(before);
      const first =
        key === canonical ? before : (echo?.drawn ?? (key === message.id ? before : undefined));
      shellEchoes.set(source.id, {
        frame: echo?.frame ?? message,
        drawn: first,
        output: echo?.output ?? report,
      });
      holders.set(frame.id, storedRowKey(source));
      continue;
    }
    if (outputs !== undefined) {
      if (report !== undefined && !outputs.has(report)) {
        timeline.push(message);
      } else {
        holders.set(frame.id, storedRowKey(source));
        if (slot !== undefined && !taken.has(source.id)) {
          taken.add(source.id);
          addStored(source, message.stream);
        }
      }
      continue;
    }
    const first = !taken.has(source.id);
    if (first || slot !== undefined) holders.set(frame.id, storedRowKey(source));
    if (first) taken.add(source.id);
    else if (slot !== undefined) continue;
    const content =
      slot === undefined && turn.via === "turn"
        ? message.content
        : localSendContent(
            message.content,
            source.body,
            turn.via !== "turn" || turn.text === source.body,
            report
          );
    addUser(
      { ...message, content },
      {
        ...correctionMarks(source),
        author: otherAuthor(source, viewer),
        turn: first && slot === undefined ? dispatchId(source.id) : undefined,
      },
      source
    );
  }

  if (replaced.size > 0) {
    let next: string | undefined;
    for (let at = stream.length - 1; at >= 0; at--) {
      const id = stream[at]?.id ?? "";
      const holder = holders.get(id);
      if (holder !== undefined) next = holder;
      else if (next !== undefined && replaced.has(id)) holders.set(id, next);
    }
  }

  const messagesOfReads = posted.length === 0 ? stored : [...stored, ...posted];
  const remaining = messagesOfReads
    .filter((message) => !taken.has(message.id) && !shellReports.replies.has(message.id))
    .sort((left, right) => compareTimestamps(storedTime(left), storedTime(right)));
  const streamedCount = timeline.length;
  for (const message of remaining) addStored(message);

  if (priorRows !== undefined) {
    borrowStreamIds(timeline, streamedCount, priorRows.drawn, priorRows.borrowed);
  }

  const sends = new Map<string, TranscriptSend>();
  for (const slot of slots.values()) {
    let row = local.get(slot.rowKey);
    if (row === undefined && (slot.kind === "held" || slot.kind === "acknowledged")) {
      row = sendRow(
        slot,
        { content: [{ text: sendSlotBody(slot), type: "text" }], role: "user" },
        {},
        undefined,
        deferredPlaces.get(slot.rowKey) ?? undefined
      );
    }
    if (row !== undefined) sends.set(row.message.id, row);
  }
  return { holders, observedTakes, sends, staleAt, timeline, unreadStates };
}

export function keepMessage(message: ThreadMessageLike): ThreadMessageLike {
  return message;
}

export function AgentRuntimeThread({
  activityShown,
  commands,
  conversation,
  empty,
  firstScreenReady,
  front,
  history,
  lineHold,
  pictureReports,
  modes,
  notice,
  onPickMode,
  onSend,
  ownSendCount,
  sends,
  placeholder,
  replayCount,
  replayedIds,
  reportsSaved,
  resetKey,
  rowsSince,
  sendAgain,
  sendDisabled,
  sessionHeld,
  sessionId,
  sessionListed,
  stop,
  stored,
  storedPending,
  streamStatus,
  viewer,
}: {
  activityShown: boolean;
  commands: readonly AgentStreamCommand[] | undefined;
  conversation: AgentConversation;
  empty: string;
  firstScreenReady: boolean;
  front: boolean;
  history: AgentHistoryView;
  lineHold: Ref<LineHold>;
  pictureReports: PictureReadReports;
  modes: readonly MessageDeliveryMode[];
  notice: string | undefined;
  onPickMode: (mode: MessageDeliveryMode) => void;
  onSend: (body: string, again?: string, press?: Event) => void;
  ownSendCount: number;
  sends: SessionSends;
  placeholder: string;
  replayCount: number;
  replayedIds: ReadonlySet<string>;
  reportsSaved: boolean;
  resetKey: string;
  rowsSince: number | undefined;
  sendAgain: SendAgainControl;
  sendDisabled: boolean;
  sessionHeld: SessionHeld | undefined;
  sessionId: string;
  sessionListed: boolean | undefined;
  stop: StopPresentation;
  stored: readonly AgentCommentRow[] | undefined;
  storedPending: boolean;
  streamStatus: AgentStreamStatus;
  viewer: string | undefined;
}): ReactNode {
  const { messages: streamedMessages, rememberedSubagents, results } = conversation;
  const storedRows = useMemo(() => (stored ?? []).flatMap(rowPosts), [stored]);
  const stream = useMemo(
    () => toThreadMessages({ messages: streamedMessages, results }, viewer),
    [results, streamedMessages, viewer]
  );
  const turns = useMemo(() => dispatchTurns({ messages: streamedMessages }), [streamedMessages]);
  const unread = useMemo(() => unreadSends({ messages: streamedMessages }), [streamedMessages]);
  const turnRunning = streamStatus === "live" && conversation.turn?.running === true;
  const previous = useRef<SendRowsCommit | null>(null);
  const rows = useSendRows(previous, sends.pending, storedRows, turns, sessionId, viewer);
  const shellReports = useMemo(
    () => collectStoredShellReports(storedRows, rows.storedById, sessionId),
    [rows.storedById, sessionId, storedRows]
  );
  const answered = useMemo(() => collectAnswered(storedRows, sessionId), [sessionId, storedRows]);
  const takes = useMemo(() => sendTakes(sessionId, viewer), [sessionId, viewer]);
  const [windowClock, setWindowClock] = useState(dispatchNow);
  const merged = useMemo(
    () =>
      mergeTranscript(
        stream,
        turns,
        unread,
        storedRows,
        takes.positions,
        previous.current?.transcript.messages,
        shellReports,
        answered,
        rows,
        sessionId,
        viewer,
        windowClock,
        sessionListed,
        sessionHeld,
        turnRunning,
        rowsSince,
        reportsSaved
      ),
    [
      answered,
      reportsSaved,
      rows,
      rowsSince,
      sessionHeld,
      sessionId,
      sessionListed,
      shellReports,
      storedRows,
      stream,
      takes,
      turnRunning,
      turns,
      unread,
      viewer,
      windowClock,
    ]
  );
  const { staleAt } = merged;
  useLayoutEffect(() => {
    if (staleAt === undefined) return;
    let timer: number | undefined;
    const arm = () => {
      window.clearTimeout(timer);
      const now = dispatchNow();
      if (now === undefined) return;
      if (now > staleAt) setWindowClock(now);
      else timer = window.setTimeout(arm, staleAt - now + 1);
    };
    arm();
    const stopArming = subscribeDispatchClock(arm);
    return () => {
      stopArming();
      window.clearTimeout(timer);
    };
  }, [staleAt]);
  const initialReady = stored !== undefined && (replayCount > 0 || streamStatus === "unavailable");
  const transcript = useMemo(
    () =>
      placeSendRows(
        previous.current?.transcript ?? null,
        merged.timeline,
        merged.sends,
        replayedIds,
        initialReady
      ),
    [initialReady, merged, replayedIds]
  );
  useLayoutEffect(() => {
    previous.current = { rows, transcript };
    takes.remember(merged.observedTakes, merged.unreadStates);
  }, [merged.observedTakes, merged.unreadStates, rows, takes, transcript]);
  const { slots } = rows;

  const views = useLiveViews();
  const submittedAt = useRef<Event | undefined>(undefined);
  const initialPlace = useMemo(() => views.place(sessionId), [sessionId, views]);
  const { messages, revealed, showRest } = useFirstScreen(
    transcript.messages,
    replayCount > 0 || streamStatus === "unavailable",
    initialPlace
  );

  const runtime = useExternalStoreRuntime({
    convertMessage: keepMessage,
    isRunning: false,
    isSendDisabled: sendDisabled,
    messages,
    onNew: async (message: { content: readonly { type: string; text?: string }[] }) => {
      const text = message.content
        .filter((part) => part.type === "text")
        .map((part) => part.text ?? "")
        .join("\n");
      const lead = text.trimStart();
      const body = lead.startsWith("/") || lead.startsWith("!") ? text.trim() : text;
      const press = submittedAt.current;
      submittedAt.current = undefined;
      onSend(body, undefined, press);
    },
  });

  useLayoutEffect(() => {
    const composer = runtime.thread.composer;
    const take = () => {
      const text = views.draft(sessionId);
      if (text !== composer.getState().text) composer.setText(text);
    };
    take();
    const stopTaking = views.subscribe(take);
    const stopKeeping = composer.subscribe(() =>
      views.setDraft(sessionId, composer.getState().text)
    );
    return () => {
      stopKeeping();
      stopTaking();
    };
  }, [runtime, sessionId, views]);

  const onPlace = useCallback(
    (place: LivePlace | null) => {
      const rowKey = rowKeyFromSendId(place?.id);
      const slot = rowKey === undefined ? undefined : slots.get(rowKey);
      const messageId = slot === undefined ? undefined : sendMessageId(slot);
      const dispatchTurn = messageId === undefined ? undefined : dispatchId(messageId);
      views.setPlace(
        sessionId,
        place === null || slot === undefined || place.dispatchTurn === dispatchTurn
          ? place
          : { ...place, dispatchTurn }
      );
    },
    [sessionId, slots, views]
  );

  useLayoutEffect(() => {
    onPlace(views.place(sessionId));
  }, [onPlace, sessionId, views]);

  const contentIds = useMemo(() => messages.map(messageKey), [messages]);
  const { holders } = merged;
  const historyMessages = conversation.historyMessages;
  const earlierIds = useMemo(() => {
    if ((historyMessages === undefined || historyMessages.size === 0) && revealed === undefined) {
      return undefined;
    }
    const ids = new Set<string>(revealed);
    for (const rawId of historyMessages ?? []) {
      const key = holders.get(rawId);
      if (key !== undefined) ids.add(key);
    }
    return ids;
  }, [historyMessages, holders, revealed]);
  const gapControls = useMemo(() => {
    if (history.gaps.length === 0) return undefined;
    const byTurn = new Map<string, GapControl>();
    for (const gap of history.gaps) {
      const key = holders.get(gap.beforeMessageId);
      if (key !== undefined) byTurn.set(key, gap);
    }
    return byTurn;
  }, [history.gaps, holders]);

  return (
    <AssistantRuntimeProvider runtime={runtime}>
      <RememberedSubagents.Provider value={rememberedSubagents}>
        <AgentThread
          activity={conversation}
          activityShown={activityShown}
          commands={commands}
          composer={runtime.thread.composer}
          contentIds={contentIds}
          earlierIds={earlierIds}
          earlierTurns={history.control}
          empty={empty}
          firstScreenReady={firstScreenReady}
          front={front}
          gapControls={gapControls}
          held={sendDisabled}
          historyPages={history.pages + (revealed === undefined ? 0 : 1)}
          initialPlace={initialPlace}
          lineHold={lineHold}
          modes={modes}
          notice={notice}
          onPickMode={onPickMode}
          onPlace={onPlace}
          ownSendCount={ownSendCount}
          placeholder={placeholder}
          replayCount={replayCount}
          resetKey={resetKey}
          sendAgain={sendAgain}
          sends={sends}
          pictureReports={pictureReports}
          sessionId={sessionId}
          showRest={showRest}
          stop={stop}
          storedPending={storedPending}
          submittedAt={submittedAt}
        />
      </RememberedSubagents.Provider>
    </AssistantRuntimeProvider>
  );
}
