import {
  AssistantRuntimeProvider,
  type ThreadMessageLike,
  useExternalStoreRuntime,
} from "@assistant-ui/react";
import type {
  AgentConversationMessage,
  AgentConversationRead,
  AgentStreamCommand,
  MessageDeliveryMode,
} from "@legion/contracts";
import {
  completedShellOutput,
  MOVED_ACCEPTED_SEND_REPLY,
  SHELL_COMMAND_REPORT_SEPARATOR,
  shellCommandFrom,
} from "@legion/contracts/agent-stream";
import { type ReactNode, useCallback, useLayoutEffect, useMemo, useRef } from "react";

import type { Message } from "../../api/types";
import {
  DISPATCH_TURN_PREFIX,
  dispatchId,
  rowKeyFromSendId,
  sendRowId,
  streamId,
} from "../../lib/dispatch-turn-id";
import { compareTimestamps } from "../../lib/timestamps";
import { latestAttemptTo, withdrawnFromSession } from "../agents/attempts";
import {
  type AttemptOutcome,
  attemptLines,
  attemptOutcome,
  deliveryOutcome,
  heldNotice,
} from "../conversation/attempt-outcome";
import type { SessionSends } from "../conversation/useSessionSends";
import { isViewer } from "../refs/actor";
import { postDeletion } from "../refs/post-marks";
import { AgentThread, type SendAgainControl, type StopPresentation } from "./AgentThread";
import {
  type AgentConversation,
  type DispatchTurn,
  dispatchTurns,
  matchTurnBody,
  type StreamMessage,
  type StreamPosition,
  toThreadMessages,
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
import { type SendTake, sendTakes } from "./send-takes";
import { storedMessages } from "./stored-messages";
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

function otherAuthor(message: Message, viewer: string | undefined): DispatchAuthor | undefined {
  return isViewer(message.author, viewer)
    ? undefined
    : { actor: message.author, issue: message.issue_key ?? undefined };
}

function correctionMarks(message: Message): DispatchMarks {
  return { deleted: postDeletion(message) ?? undefined, edited: message.edited_at ?? undefined };
}

function localSendContent(
  content: KeyedMessage["content"],
  body: string,
  exact: boolean,
  report: string | undefined
): KeyedMessage["content"] {
  if (report === undefined && !exact) return content;
  const original = { text: body, type: "text" as const };
  return report === undefined ? [original] : [original, { text: report, type: "text" }];
}

function closedBeforeTurn(
  source: Message,
  storedById: ReconciledRows["storedById"],
  sessionId: string
): boolean {
  return (
    source.deliveries?.some((attempt) => {
      if (
        attempt.session_id !== sessionId ||
        attempt.accepted_as !== "user_turn" ||
        attempt.reply_id === null
      ) {
        return false;
      }
      const reply = storedById.get(attempt.reply_id);
      return (
        reply?.author.kind === "session" &&
        reply.author.id === sessionId &&
        reply.in_reply_to === source.id &&
        reply.body === MOVED_ACCEPTED_SEND_REPLY
      );
    }) === true
  );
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
    awaitsTurn: stream === undefined && (bound || !noTurn) && takesTurn(slot) ? true : undefined,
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

function shellContent(
  body: string,
  outputs: Iterable<string>,
  previous: KeyedMessage["content"] | undefined
): KeyedMessage["content"] {
  const content = [{ text: body, type: "text" as const }];
  for (const text of outputs) content.push({ text, type: "text" });
  if (previous === undefined || typeof previous === "string") return content;
  const priorReport = previous[0];
  const output = content.length === 2 ? content[1]?.text : undefined;
  if (previous.length === 1 && priorReport?.type === "text" && output !== undefined) {
    const outputAt = body.length + SHELL_COMMAND_REPORT_SEPARATOR.length;
    if (
      priorReport.text.length === outputAt + output.length &&
      priorReport.text.startsWith(body) &&
      priorReport.text.startsWith(SHELL_COMMAND_REPORT_SEPARATOR, body.length) &&
      priorReport.text.startsWith(output, outputAt)
    ) {
      return previous;
    }
  }
  let unchanged = previous.length === content.length;
  for (const [index, part] of content.entries()) {
    const before = previous[index];
    if (before?.type === "text" && before.text === part.text) content[index] = before;
    else unchanged = false;
  }
  return unchanged ? previous : content;
}

interface ShellEcho {
  readonly frame: StreamMessage;
  readonly drawn: TranscriptMessage | undefined;
  readonly output: string | undefined;
}

function collectStoredShellReports(
  stored: readonly AgentConversationMessage[],
  storedById: ReconciledRows["storedById"],
  sessionId: string
): StoredShellReports {
  const byCommand = new Map<string, StoredShellReport>();
  const replies = new Set<string>();
  for (const reply of stored) {
    if (
      reply.author.kind !== "session" ||
      reply.author.id !== sessionId ||
      reply.in_reply_to === null
    ) {
      continue;
    }
    const command = storedById.get(reply.in_reply_to);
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

const STREAMED_ROW_OUTCOMES: Partial<Record<AttemptOutcome, true>> = {
  "not-yet-known": true,
  taken: true,
};

function storedDeliveryNotice(
  message: Message,
  sessionId: string,
  answered: ReadonlySet<string | null>,
  sessionGone: boolean,
  streamed: boolean
): string | undefined {
  if (postDeletion(message) !== null || answered.has(message.id)) return undefined;
  const latest = latestAttemptTo(message, sessionId);
  if (latest === undefined) return undefined;
  const attempt = { ...deliveryOutcome(latest), sessionGone };
  const outcome = attemptOutcome(attempt);
  const lines =
    outcome === "refused"
      ? [`Failed: ${latest.error ?? "delivery failed"}`]
      : attemptLines(outcome, attempt);
  if (streamed && STREAMED_ROW_OUTCOMES[outcome] !== true) {
    const reported = heldNotice(attempt.heldReason ?? null);
    if (outcome === "pending" && sessionGone && reported !== undefined) return reported;
    const held = [reported, heldNotice("undecided_input")];
    const heldLines = lines.filter((line) => held.includes(line));
    if (heldLines.length === 0) return undefined;
    if (outcome === "unconfirmed") return heldLines.join("\n");
  }
  return lines.length === 0 ? undefined : lines.join("\n");
}

function storedDeliveryNotices(
  stored: readonly AgentConversationMessage[],
  sessionId: string,
  sessionGone: boolean
): (message: Message, streamed: boolean) => string | undefined {
  const answered = new Set(
    stored
      .filter((message) => message.author.kind === "session" && message.author.id === sessionId)
      .map((message) => message.in_reply_to)
  );
  const storedRows = new Map<Message, string | undefined>();
  const streamedRows = new Map<Message, string | undefined>();
  return (message, streamed) => {
    const notices = streamed ? streamedRows : storedRows;
    if (notices.has(message)) return notices.get(message);
    const notice = storedDeliveryNotice(message, sessionId, answered, sessionGone, streamed);
    notices.set(message, notice);
    return notice;
  };
}

function mergeTranscript(
  stream: readonly StreamMessage[],
  turns: ReadonlyMap<string, DispatchTurn>,
  stored: readonly AgentConversationMessage[],
  knownTakes: ReadonlyMap<string, SendTake>,
  previous: readonly TranscriptMessage[] | undefined,
  shellReports: StoredShellReports,
  deliveryNotice: (message: Message, streamed: boolean) => string | undefined,
  rows: ReconciledRows,
  sessionId: string,
  viewer: string | undefined
) {
  const { byMessage, deferred, posted, slots, storedById } = rows;
  const timeline: TranscriptMessage[] = [];
  const local = new Map<string, TranscriptSend>();
  const deferredPlaces = new Map<string, StreamPosition | null>();
  const shellEchoes = new Map<string, ShellEcho>();
  const priorRows = indexDrawnRows(previous);
  const holders = new Map<string, string>();
  const observedTakes = new Map<string, StreamPosition>();

  let streamIds: Set<string> | undefined;
  function hasStreamRow(id: string): boolean {
    if (streamIds === undefined) {
      streamIds = new Set();
      for (const frame of stream) streamIds.add(frame.id);
    }
    return streamIds.has(id);
  }

  function storedRowKey(source: Message): string {
    const slot = byMessage.get(source.id);
    return slot === undefined ? dispatchId(source.id) : sendRowId(slot.rowKey);
  }

  function addUser(message: TranscriptMessage, marks: DispatchMarks, source: Message): void {
    const withdrawn = withdrawnFromSession(source, sessionId);
    const sourceMarks = withdrawn ? { ...marks, withdrawnBody: source.body } : marks;
    const slot = byMessage.get(source.id);
    if (slot === undefined) {
      timeline.push({ ...message, metadata: dispatchMetadata(sourceMarks) });
      return;
    }
    local.set(
      slot.rowKey,
      sendRow(
        slot,
        message,
        { ...sourceMarks, dispatchTurn: dispatchId(source.id), turn: undefined },
        source.created_at,
        message.stream,
        withdrawn || closedBeforeTurn(source, storedById, sessionId)
      )
    );
  }

  function storedTime(message: Message): string {
    const report = shellReports.byCommand.get(message.id);
    if (report === undefined || byMessage.has(message.id)) return message.created_at;
    return priorRows?.drawn.get(dispatchId(message.id))?.storedAt ?? report.firstAt;
  }

  function addStored(message: Message, stream?: StreamPosition): void {
    const storedAt = storedTime(message);
    const id = dispatchId(message.id);
    const corrected: DispatchMarks = {
      ...correctionMarks(message),
      deliveryNotice: deliveryNotice(message, false),
    };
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
      first === undefined && stream === undefined ? knownTakes.get(message.id) : undefined;
    const content =
      outputs === undefined && echo === undefined
        ? [{ text: message.body, type: "text" as const }]
        : shellContent(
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

  const taken = new Set<string>();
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
    const turn = turns.get(frame.id);
    const id = streamId(frame.id);
    const message = id === frame.id ? frame : { ...frame, id };
    holders.set(frame.id, id);
    if (turn === undefined) {
      timeline.push(message);
      continue;
    }
    const slot = byMessage.get(turn.dispatchMessageId);
    const source =
      storedById.get(turn.dispatchMessageId) ??
      (slot?.kind === "posted" ? slot.message : undefined);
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
            turn.via === "card" || turn.text === source.body,
            report
          );
    addUser(
      { ...message, content },
      {
        ...correctionMarks(source),
        deliveryNotice: deliveryNotice(source, true),
        author: otherAuthor(source, viewer),
        turn: first && slot === undefined ? dispatchId(source.id) : undefined,
      },
      source
    );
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
  return { holders, observedTakes, sends, timeline };
}

function keepMessage(message: ThreadMessageLike): ThreadMessageLike {
  return message;
}

export function AgentRuntimeThread({
  commands,
  conversation,
  empty,
  firstScreenReady,
  front,
  history,
  modes,
  notice,
  onPickMode,
  onSend,
  ownSendCount,
  sends,
  placeholder,
  replayCount,
  replayedIds,
  resetKey,
  sendAgain,
  sendDisabled,
  sessionId,
  sessionGone = false,
  stop,
  stored,
  storedPending,
  streamStatus,
  viewer,
}: {
  commands: readonly AgentStreamCommand[] | undefined;
  conversation: AgentConversation;
  empty: string;
  firstScreenReady: boolean;
  front: boolean;
  history: AgentHistoryView;
  modes: readonly MessageDeliveryMode[];
  notice: string | undefined;
  onPickMode: (mode: MessageDeliveryMode) => void;
  onSend: (body: string, again?: string, press?: Event) => void;
  ownSendCount: number;
  sends: SessionSends;
  placeholder: string;
  replayCount: number;
  replayedIds: ReadonlySet<string>;
  resetKey: string;
  sendAgain: SendAgainControl;
  sendDisabled: boolean;
  sessionId: string;
  sessionGone?: boolean;
  stop: StopPresentation;
  stored: readonly AgentConversationRead[] | undefined;
  storedPending: boolean;
  streamStatus: AgentStreamStatus;
  viewer: string | undefined;
}): ReactNode {
  const { messages: streamedMessages, results } = conversation;
  const storedRows = useMemo(() => (stored === undefined ? [] : storedMessages(stored)), [stored]);
  const stream = useMemo(
    () => toThreadMessages({ messages: streamedMessages, results }),
    [results, streamedMessages]
  );
  const turns = useMemo(() => dispatchTurns({ messages: streamedMessages }), [streamedMessages]);
  const previous = useRef<SendRowsCommit | null>(null);
  const rows = useSendRows(previous, sends.pending, storedRows, turns, sessionId, viewer);
  const shellReports = useMemo(
    () => collectStoredShellReports(storedRows, rows.storedById, sessionId),
    [rows.storedById, sessionId, storedRows]
  );
  const deliveryNotice = useMemo(
    () => storedDeliveryNotices(storedRows, sessionId, sessionGone),
    [sessionId, sessionGone, storedRows]
  );
  const takes = useMemo(() => sendTakes(sessionId, viewer), [sessionId, viewer]);
  const merged = useMemo(
    () =>
      mergeTranscript(
        stream,
        turns,
        storedRows,
        takes.positions,
        previous.current?.transcript.messages,
        shellReports,
        deliveryNotice,
        rows,
        sessionId,
        viewer
      ),
    [deliveryNotice, rows, sessionId, shellReports, storedRows, stream, takes, turns, viewer]
  );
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
    takes.remember(merged.observedTakes);
  }, [merged.observedTakes, rows, takes, transcript]);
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
      <AgentThread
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
        sessionId={sessionId}
        showRest={showRest}
        stop={stop}
        storedPending={storedPending}
        submittedAt={submittedAt}
      />
    </AssistantRuntimeProvider>
  );
}
