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
import { shellCommandFrom } from "@legion/contracts/shell-command-report";
import {
  type ReactNode,
  useCallback,
  useEffect,
  useLayoutEffect,
  useMemo,
  useRef,
  useState,
} from "react";

import { REQUEST_DEADLINE_MS } from "../../api/client";
import { dispatchNow, subscribeDispatchClock } from "../../api/dispatch-clock";
import type { Message } from "../../api/types";
import {
  DISPATCH_TURN_PREFIX,
  dispatchId,
  rowKeyFromSendId,
  sendRowId,
  streamId,
} from "../../lib/dispatch-turn-id";
import { compareTimestamps } from "../../lib/timestamps";
import { withdrawnFromSession } from "../agents/attempts";
import type { SessionSends } from "../conversation/useSessionSends";
import { AgentThread, type SendAgainControl, type StopPresentation } from "./AgentThread";
import {
  type AgentConversation,
  type CallChild,
  type StreamMessage,
  type StreamPosition,
  sameValue,
  toThreadMessages,
} from "./conversation";
import { type DispatchMarks, dispatchMetadata, messageKey } from "./dispatch-marks";
import { type DispatchTurn, dispatchTurns, matchTurnBody } from "./dispatch-turns";
import { type LivePlace, useLiveViews } from "./live-views";
import { type SendTake, sendTakes } from "./send-takes";
import {
  closedBeforeTurn,
  collectStoredShellReports,
  correctionMarks,
  directTurnEnd,
  localSendContent,
  otherAuthor,
  type ShellEcho,
  type StoredShellReports,
  sendRow,
  shellContent,
  storedContent,
  taggedTurn,
  withShellReports,
} from "./stored-message-rows";
import { storedMessages } from "./stored-messages";
import {
  placeSendRows,
  type ReconciledRows,
  type SendRowsCommit,
  sendMessageId,
  sendSlotBody,
  type TranscriptMessage,
  type TranscriptSend,
  useSendRows,
} from "./use-send-rows";
import type { AgentHistoryView, AgentStreamStatus, GapControl } from "./useAgentStream";

function indexDrawnRows(previous: readonly TranscriptMessage[] | undefined) {
  if (previous === undefined) return undefined;
  let drawn: Map<string, TranscriptMessage> | undefined;
  let borrowed: Map<string, string> | undefined;
  for (const row of previous) {
    if (row.role !== "user") continue;
    drawn ??= new Map();
    // The logical key can differ from a row's runtime ID. Prefer the logical match.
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

/** Only ordinary streamed rows can borrow a stored runtime ID. Keep it after attribution
 *  disappears unless a stored row needs it. A matching echo can also take over a stored user
 *  already on screen; its other echoes keep their own turn keys. */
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

/** The stored message a tagged turn names: the one a read holds, else the viewer's own Send that
 *  Dispatch has made but no read holds yet. */
function turnSource(turn: DispatchTurn, rows: ReconciledRows): Message | undefined {
  const slot = rows.byMessage.get(turn.dispatchMessageId);
  return (
    rows.storedById.get(turn.dispatchMessageId) ??
    (slot?.kind === "posted" ? slot.message : undefined)
  );
}

/**
 * The cards whose stored message no read holds, while the view has no stored read yet: with
 * `hold`, they are left out of `stream`, so each is drawn once, in the form that read gives it;
 * once the wait for the read has passed its bound or failed, they are drawn under their sender
 * and named in `kept`, so each keeps that form when its stored message comes later.
 */
function waitingCards(
  stream: readonly StreamMessage[],
  turns: ReadonlyMap<string, DispatchTurn>,
  rows: ReconciledRows,
  hold: boolean
): {
  readonly heldCard: boolean;
  readonly kept: readonly string[];
  readonly stream: readonly StreamMessage[];
} {
  const waiting = (frame: StreamMessage) => {
    const turn = turns.get(frame.id);
    return turn?.via === "card" && turnSource(turn, rows) === undefined;
  };
  if (!hold) return { heldCard: false, kept: stream.filter(waiting).map(({ id }) => id), stream };
  const shown = stream.filter((frame) => !waiting(frame));
  return { heldCard: shown.length < stream.length, kept: [], stream: shown };
}

interface TranscriptInputs {
  readonly stream: readonly StreamMessage[];
  readonly turns: ReadonlyMap<string, DispatchTurn>;
  readonly stored: readonly AgentConversationMessage[];
  readonly knownTakes: ReadonlyMap<string, SendTake>;
  readonly previous: readonly TranscriptMessage[] | undefined;
  readonly shellReports: StoredShellReports;
  readonly rows: ReconciledRows;
  /** The cards drawn under their sender while the view waited for its first stored read
   *  (`waitingCards`), by raw frame id, which keep that form. */
  readonly keptCards: ReadonlySet<string>;
  /** The session's last replay said it streams the card of a Dispatch message
   *  (`AgentStreamReplay.dispatchCards`). */
  readonly dispatchCards: boolean;
  /** Dispatch's time as the page started the last stored read it made at a Send's accept window's
   *  end that answered, or undefined before any did. */
  readonly windowRead: number | undefined;
  readonly sessionId: string;
  readonly viewer: string | undefined;
}

/** Match stored user messages with the streamed turns that reproduce their text or report
 *  their shell output. A tag alone is not enough: any bus client can publish one.
 *
 *  `holders` names the row each frame is drawn in, by the frame's raw id: the frame's own row,
 *  or the row that shows it in its stead - the Send row that holds it back or took its message,
 *  or the stored command whose report it repeats. History names turns by raw id, so a gap's line
 *  and a fetched turn's mark find their row here, whichever row that is. `staleAt` is the earliest
 *  Dispatch time at which a Send still waiting for its take will find that no frame can take it
 *  (`directTurnEnd`), so the page reads the stored message again then. */
function mergeTranscript({
  dispatchCards,
  keptCards,
  knownTakes,
  previous,
  rows,
  sessionId,
  shellReports,
  stored,
  stream,
  turns,
  viewer,
  windowRead,
}: TranscriptInputs) {
  const { byMessage, deferred, posted, slots, storedById } = rows;
  const timeline: TranscriptMessage[] = [];
  const local = new Map<string, TranscriptSend>();
  const deferredPlaces = new Map<string, StreamPosition | null>();
  const shellEchoes = new Map<string, ShellEcho>();
  const priorRows = indexDrawnRows(previous);
  const holders = new Map<string, string>();
  const observedTakes = new Map<string, StreamPosition>();
  let staleAt: number | undefined;
  let streamIds: Set<string> | undefined;
  function hasStreamRow(id: string): boolean {
    if (streamIds === undefined) {
      streamIds = new Set();
      for (const frame of stream) streamIds.add(frame.id);
    }
    return streamIds.has(id);
  }

  /** The key of the row a person's stored message is drawn in: its Send row, else its Dispatch
   *  key, which a streamed row that takes the message over keeps as its `turn` mark. */
  function storedRowKey(source: Message): string {
    const slot = byMessage.get(source.id);
    return slot === undefined ? dispatchId(source.id) : sendRowId(slot.rowKey);
  }

  /** A row of `source`: in the viewer's own Send row where the message is one of theirs, else as
   *  the stored message (`storedContent`), under its author where that is not the viewer. */
  function addUser(message: TranscriptMessage, marks: DispatchMarks, source: Message): void {
    const withdrawn = withdrawnFromSession(source.deliveries, sessionId);
    const sourceMarks = withdrawn ? { ...marks, withdrawnBody: source.body } : marks;
    const slot = byMessage.get(source.id);
    if (slot === undefined) {
      timeline.push({
        ...message,
        content: storedContent(message.content, source, marks.author),
        metadata: dispatchMetadata(sourceMarks),
      });
      return;
    }
    // A session that does not say it streams the card of a Dispatch message, as an older plugin
    // does not, may take the message as a card that no frame shows.
    const end =
      dispatchCards || message.stream !== undefined
        ? false
        : directTurnEnd(source, storedById, sessionId);
    const neverTaken =
      end === true || (typeof end === "number" && windowRead !== undefined && windowRead > end);
    if (typeof end === "number" && !neverTaken) staleAt = Math.min(staleAt ?? end, end);
    local.set(
      slot.rowKey,
      sendRow(
        slot,
        message,
        { ...sourceMarks, dispatchTurn: dispatchId(source.id), turn: undefined },
        source.created_at,
        message.stream,
        withdrawn || closedBeforeTurn(source, storedById, sessionId),
        neverTaken
      )
    );
  }

  /** Only a newly drawn, non-local folded command takes the stored report's position. */
  function storedTime(message: Message): string {
    const report = shellReports.byCommand.get(message.id);
    if (report === undefined || byMessage.has(message.id)) return message.created_at;
    return priorRows?.drawn.get(dispatchId(message.id))?.storedAt ?? report.firstAt;
  }

  function addStored(message: Message, stream?: StreamPosition): void {
    const storedAt = storedTime(message);
    const id = dispatchId(message.id);
    const corrected = correctionMarks(message);
    if (message.author.kind === "session" && message.author.id === sessionId) {
      timeline.push({
        content: storedContent([], message, { reply: true }),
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
      // `turn` is written only after matching stored text. A raw frame counts as the first
      // row only if it passed the match in this merge. Do not reuse an id now drawn separately.
      const known = priorRows?.drawn.get(id);
      const keepsFrame =
        known?.stream !== undefined &&
        !known.id.startsWith(DISPATCH_TURN_PREFIX) &&
        (known.id === echo?.drawn?.id || !hasStreamRow(known.stream.id));
      first = known?.id === id || keepsFrame ? known : echo?.drawn;
      // With no earlier paint, stored reports take their reply time, even with replay present.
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
            outputs?.values() ?? (echo?.output === undefined ? [] : [echo.output]),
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
        // The current holder and a single matching tag can suggest a position, not an identity.
        deferredPlaces.set(slot.rowKey, deferredPlaces.has(slot.rowKey) ? null : frame.stream);
      }
      holders.set(frame.id, sendRowId(slot.rowKey));
      continue;
    }
    const turn = turns.get(frame.id);
    const id = streamId(frame.id);
    const message = id === frame.id ? frame : { ...frame, id };
    // Its own row, unless a branch below shows it in another.
    holders.set(frame.id, id);
    if (turn === undefined) {
      timeline.push(message);
      continue;
    }
    const slot = byMessage.get(turn.dispatchMessageId);
    const source = turnSource(turn, rows);
    const match = source === undefined ? undefined : matchTurnBody(turn, source.body);
    if (source === undefined || match === undefined) {
      // Any bus client can tag any words with a message id, so only words that say the stored
      // message take its place and its author. Any other tagged turn, and one no read names yet,
      // is drawn where the session took it, as the frame says: a card as an event row under the
      // sender it names (`toThreadMessages`).
      timeline.push(taggedTurn(message));
      continue;
    }
    if (!observedTakes.has(source.id)) observedTakes.set(source.id, frame.stream);
    if (slot === undefined && keptCards.has(frame.id)) {
      // It says its message, so it stands for the stored copy, in the form it was first drawn.
      timeline.push(message);
      taken.add(source.id);
      continue;
    }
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
          ? !outputs.has(report.report)
          : echo?.output !== undefined && echo.output.report !== report.report);
      if (differs) {
        timeline.push(taggedTurn(message));
        continue;
      }
      const prior = priorRows?.drawn.get(message.id);
      const before = prior?.id === message.id ? prior : undefined;
      const canonical = dispatchId(source.id);
      const key = before === undefined ? undefined : messageKey(before);
      // Prefer the canonical row if it already took over this command from a raw frame.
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
      // A matching local echo is placement evidence; report text comes from the stored read.
      if (report !== undefined && !outputs.has(report.report)) {
        timeline.push(taggedTurn(message));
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
    // A Send's row shows every turn of its message; another message's row shows its first.
    if (first || slot !== undefined) holders.set(frame.id, storedRowKey(source));
    if (first) taken.add(source.id);
    else if (slot !== undefined) continue;
    // A card's frame is drawn as an event row and may hold only the server's cut of the body,
    // so a card that says its message draws the stored body.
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
        author: otherAuthor(source, viewer),
        turn: first && slot === undefined ? dispatchId(source.id) : undefined,
      },
      source
    );
  }

  const messagesOfReads = posted.length === 0 ? stored : [...stored, ...posted];
  // Keep the stored order to the microsecond; placement interleaves that with whole-ms frames.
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
  return { holders, observedTakes, sends, staleAt, timeline };
}

/** `rows`, each one equal by value to the row of its id in `drawn` given as that row: a rebuild of
 *  the transcript writes a new object for every row Dispatch holds, and each new object draws its
 *  turn again. */
function keepDrawnRows(
  drawn: readonly TranscriptMessage[] | undefined,
  rows: readonly TranscriptMessage[]
): readonly TranscriptMessage[] {
  if (drawn === undefined) return rows;
  let byId: Map<string, TranscriptMessage> | undefined;
  let kept: TranscriptMessage[] | undefined;
  for (const [index, row] of rows.entries()) {
    let before: TranscriptMessage | undefined = drawn[index];
    if (before?.id !== row.id) {
      byId ??= new Map(drawn.map((each) => [each.id, each]));
      before = byId.get(row.id);
    }
    if (before === undefined || before === row || !sameValue(before, row)) continue;
    kept ??= [...rows];
    kept[index] = before;
  }
  return kept ?? rows;
}

/** The store's converter, one function for the life of the page: assistant-ui drops every
 *  converted message and converts the whole transcript again whenever the store's
 *  `convertMessage` is a different function (`ExternalStoreThreadRuntimeCore`), and each new
 *  message object re-renders its turn. A converter written in the render made every render of
 *  this component - a view going behind another, a pane's controls changing - re-render every
 *  turn of the transcript. */
function keepMessage(message: ThreadMessageLike): ThreadMessageLike {
  return message;
}

const NO_KEPT_CARDS: ReadonlySet<string> = new Set();

/**
 * Everything that reads the conversation, in one component so a boundary can be put around it.
 *
 * assistant-ui converts every message while the runtime is built, so a message it refuses throws
 * from `useExternalStoreRuntime` — in the render of whichever component calls it. Called from the
 * page, it would throw where no boundary the page renders can catch it, and a bad frame would take
 * the header and the delivery controls with the thread. Here, a boundary the page puts around this
 * component does catch it, and the page's own render never touches a frame.
 */
export function AgentRuntimeThread({
  activity,
  announceAs,
  commands,
  conversation,
  dispatchCards,
  empty,
  firstScreenReady,
  front,
  history,
  modes,
  notice,
  onPickMode,
  onSend,
  onWindowEnd,
  ownSendCount,
  sends,
  placeholder,
  replayCount,
  replayedIds,
  resetKey,
  sendAgain,
  sendDisabled,
  sessionId,
  stop,
  stored,
  storedPending,
  streamStatus,
  viewer,
  windowRead,
}: {
  /** How the page shows the session's to-do list and subagents: whether it draws the pills, at
   *  which width, the subagents whose own pages stand over the transcript, and the session's
   *  name the first of them goes back to (`AgentThread`). */
  activity: {
    readonly onOpenSubagents: (pages: readonly CallChild[]) => void;
    readonly openedSubagents: readonly CallChild[];
    readonly pills: boolean;
    readonly sessionName: string;
    readonly wide: boolean;
  };
  /** The name the live region's announcements begin with, where the page shows more than one
   *  live view (`AgentThread`). */
  announceAs?: string | undefined;
  /** The slash commands the composer completes, or undefined to offer none. */
  commands: readonly AgentStreamCommand[] | undefined;
  conversation: AgentConversation;
  /** The session's last replay said it streams the card of a Dispatch message
   *  (`AgentStreamReplay.dispatchCards`). */
  dispatchCards: boolean;
  empty: string;
  firstScreenReady: boolean;
  /** Whether this is the view the person is looking at; the transcript's own scrolling reads
   *  it (`AgentThread`). */
  front: boolean;
  history: AgentHistoryView;
  /** The delivery modes this session takes, which the `/` list offers beside its commands. */
  modes: readonly MessageDeliveryMode[];
  /** The line above a transcript that holds turns while the session is silent, by the relay's
   *  word or the session list's, or undefined for none (`AgentThread`). */
  notice: string | undefined;
  /** Picks the mode the next message goes in, as the row under the message box does. */
  onPickMode: (mode: MessageDeliveryMode) => void;
  /** Hands `body` to the session as a write of its own, as the page's delivery mode stands. */
  onSend: (body: string, again?: string, press?: Event) => void;
  /** Reads the stored messages again once a Send's accept window has ended. Resolves true once the
   *  read answered and `windowRead` holds the time it started, false when it failed. One function
   *  for the life of the page. */
  onWindowEnd: () => Promise<boolean>;
  /** Bumped once per message this viewer sent that the session accepted, so their own send takes
   *  them back to the live end (`AgentThread`'s `useLiveFollow`). */
  ownSendCount: number;
  /** Every message to the session Dispatch has not yet made, each shown as its own turn, and what
   *  acts on them. */
  sends: SessionSends;
  placeholder: string;
  /** Bumped once per replay merged into the transcript (`useAgentStream`'s `replays`). */
  replayCount: number;
  replayedIds: ReadonlySet<string>;
  resetKey: string;
  sendAgain: SendAgainControl;
  /** Holds the composer's Send while a model or thinking switch awaits the session. */
  sendDisabled: boolean;
  sessionId: string;
  stop: StopPresentation;
  stored: readonly AgentConversationRead[] | undefined;
  /** Whether the first stored read is still out (not a refresh of an existing answer). */
  storedPending: boolean;
  streamStatus: AgentStreamStatus;
  /** The signed-in human's login: their own messages read as theirs, every other one names its
   *  author. */
  viewer: string | undefined;
  /** Dispatch's time as the page started the last read `onWindowEnd` made that answered, or
   *  undefined before any did. */
  windowRead: number | undefined;
}): ReactNode {
  const { messages: streamedMessages, plan, results, subagents, turn } = conversation;
  const storedRows = useMemo(() => (stored === undefined ? [] : storedMessages(stored)), [stored]);
  const turns = useMemo(() => dispatchTurns({ messages: streamedMessages }), [streamedMessages]);
  const stream = useMemo(
    () =>
      withShellReports(
        toThreadMessages({ messages: streamedMessages, results, subagents, turn }),
        turns
      ),
    [results, streamedMessages, subagents, turn, turns]
  );
  const previous = useRef<SendRowsCommit | null>(null);
  const rows = useSendRows(previous, sends.pending, storedRows, turns, sessionId, viewer);
  const shellReports = useMemo(
    () => collectStoredShellReports(storedRows, rows.storedById, sessionId),
    [rows.storedById, sessionId, storedRows]
  );
  const takes = useMemo(() => sendTakes(sessionId, viewer), [sessionId, viewer]);
  const [cardBoundPassed, setCardBoundPassed] = useState(false);
  // The cards drawn before their stored read came. Only a commit adds to them, so a render React
  // throws away keeps none.
  const [keptCards, setKeptCards] = useState<ReadonlySet<string>>(NO_KEPT_CARDS);
  const cards = useMemo(
    () =>
      stored === undefined
        ? waitingCards(stream, turns, rows, storedPending && !cardBoundPassed)
        : undefined,
    [cardBoundPassed, rows, stored, storedPending, stream, turns]
  );
  const merged = useMemo(
    () =>
      mergeTranscript({
        dispatchCards,
        keptCards,
        knownTakes: takes.positions,
        previous: previous.current?.transcript.messages,
        rows,
        sessionId,
        shellReports,
        stored: storedRows,
        stream: cards?.stream ?? stream,
        turns,
        viewer,
        windowRead,
      }),
    [
      cards,
      dispatchCards,
      keptCards,
      rows,
      sessionId,
      shellReports,
      storedRows,
      stream,
      takes,
      turns,
      viewer,
      windowRead,
    ]
  );
  // A Send's accept window can end while the page receives nothing. The page then reads the
  // stored message again, and the Send moves only on that read, so an accept the session made
  // after the read before keeps it waiting for its take. A reading of Dispatch's clock can bring
  // the end nearer, so each one arms the timer again; none renders the view. A read that answered
  // gives the view a later `windowRead` and so a new `staleAt`; after one that failed the Send
  // waits, and the next reading, which says Dispatch answers again, has the page read again.
  const { staleAt } = merged;
  useEffect(() => {
    if (staleAt === undefined) return;
    let timer: number | undefined;
    let reading = false;
    const arm = () => {
      const now = dispatchNow();
      if (reading || now === undefined) return;
      window.clearTimeout(timer);
      if (now > staleAt) {
        reading = true;
        void onWindowEnd().then((answered) => {
          reading = answered;
        });
      } else {
        timer = window.setTimeout(arm, staleAt - now + 1);
      }
    };
    arm();
    const stopArming = subscribeDispatchClock(arm);
    return () => {
      stopArming();
      window.clearTimeout(timer);
    };
  }, [onWindowEnd, staleAt]);
  const initialReady = stored !== undefined && (replayCount > 0 || streamStatus === "unavailable");
  const transcript = useMemo(() => {
    const drawn = previous.current?.transcript ?? null;
    const placed = placeSendRows(drawn, merged.timeline, merged.sends, replayedIds, initialReady);
    const messages = keepDrawnRows(drawn?.messages, placed.messages);
    return messages === placed.messages ? placed : { ...placed, messages };
  }, [initialReady, merged, replayedIds]);
  useLayoutEffect(() => {
    previous.current = { rows, transcript };
    takes.remember(merged.observedTakes);
  }, [merged.observedTakes, rows, takes, transcript]);
  const kept = cards?.kept;
  useLayoutEffect(() => {
    if (kept === undefined || kept.every((id) => keptCards.has(id))) return;
    setKeptCards(new Set([...keptCards, ...kept]));
  }, [kept, keptCards]);
  // A card waits for the first stored read no longer than the request deadline, the bound the app
  // puts on every wait for a read (`readWithinBound`): a read out that long may be paused offline
  // or failing, and until it lands every row it brings is missing as well.
  const heldCard = cards?.heldCard === true;
  useEffect(() => {
    if (!heldCard) return;
    const bound = window.setTimeout(() => setCardBoundPassed(true), REQUEST_DEADLINE_MS);
    return () => window.clearTimeout(bound);
  }, [heldCard]);
  const { slots } = rows;
  const { messages } = transcript;

  // `MountedLiveViews` keys each view by its session, so this component never outlives a move to
  // another session - the shell mounts one of it per session - and a view that sleeps is
  // unmounted altogether (D6). So neither the box nor this component owns what the person has
  // written or where they were reading: the session's entry in the live-view store does.
  const views = useLiveViews();
  const submittedAt = useRef<Event | undefined>(undefined);

  const runtime = useExternalStoreRuntime({
    // The frames already arrive in assistant-ui's own message shape, so the store's converter
    // is the identity: `conversation.ts` is the one place the session's wire shape is read.
    convertMessage: keepMessage,
    // Never running, and said so: left out, assistant-ui reads a running trailing assistant
    // message as a running thread, and while a thread runs without the `queue` capability it
    // disables Send and swallows Enter. Dispatch's runtime starts no run - the session decides
    // what a message does mid-turn by its delivery mode - and each streamed message carries its
    // own running or complete status (`toThreadMessages`), which still renders. Claiming the
    // `queue` capability instead would show a queue of messages nothing holds. Not running also
    // keeps assistant-ui from planting an empty upcoming assistant turn after the viewer's
    // newest message.
    isRunning: false,
    // The composer cannot send while a model or thinking switch is pending on this session, and
    // the box still takes the next message. A message still out, late or refused holds nothing:
    // the next one goes out behind it (INFRA-442).
    isSendDisabled: sendDisabled,
    messages,
    // assistant-ui's composer has already emptied the box when this runs. The write store owns the
    // message from here, under its key, and keeps its draft for Retry after a refusal.
    onNew: async (message: { content: readonly { type: string; text?: string }[] }) => {
      const text = message.content
        .filter((part) => part.type === "text")
        .map((part) => part.text ?? "")
        .join("\n");
      // A message sends as written, except one that opens with `/` or `!` after whitespace: the
      // session's host runs it as a command or a shell command only from the start of the body.
      const lead = text.trimStart();
      const body = lead.startsWith("/") || lead.startsWith("!") ? text.trim() : text;
      const press = submittedAt.current;
      submittedAt.current = undefined;
      onSend(body, undefined, press);
    },
  });

  // Mount with the current draft before paint. Edits go to the store as they happen, and a file
  // that lands while this composer is mounted updates the box from the store. Cleanup only
  // detaches the two subscriptions. An old composer must never write during a login change.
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

  // Where this session's reader was, as the store holds it: read for the session being shown,
  // not watched, since the transcript below is what reports it and a render per scroll event
  // would buy nothing.
  const initialPlace = useMemo(() => views.place(sessionId), [sessionId, views]);
  const onPlace = useCallback(
    (place: LivePlace | null) => {
      const rowKey = rowKeyFromSendId(place?.id);
      const slot = rowKey === undefined ? undefined : slots.get(rowKey);
      // An unbound Retry clears the old fallback. With no local slot (as on wake), keep it.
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

  // The stored ID can arrive after this row became the reader's anchor (including while the
  // view lingers behind another). Save it without needing a scroll or changing the row's key.
  useLayoutEffect(() => {
    onPlace(views.place(sessionId));
  }, [onPlace, sessionId, views]);

  // What `useLiveFollow` reads the transcript from, in render order; `AgentThread` renders the
  // same key into each turn's `data-message-id`, so the hook can find the turn a reader was on.
  const contentIds = useMemo(() => messages.map(messageKey), [messages]);
  // History speaks in raw stream IDs; each frame shows in the row `mergeTranscript` names for it,
  // its own or one standing in for it, at that row's transcript key.
  const { holders } = merged;
  const historyMessages = conversation.historyMessages;
  const earlierIds = useMemo(() => {
    if (historyMessages === undefined || historyMessages.size === 0) return undefined;
    const ids = new Set<string>();
    for (const rawId of historyMessages) {
      const key = holders.get(rawId);
      if (key !== undefined) ids.add(key);
    }
    return ids;
  }, [historyMessages, holders]);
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
        {...activity}
        announceAs={announceAs}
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
        historyPages={history.pages}
        initialPlace={initialPlace}
        messages={messages}
        modes={modes}
        notice={notice}
        onPickMode={onPickMode}
        onPlace={onPlace}
        ownSendCount={ownSendCount}
        placeholder={placeholder}
        plan={plan?.plan}
        replayCount={replayCount}
        resetKey={resetKey}
        sendAgain={sendAgain}
        sends={sends}
        sessionId={sessionId}
        stop={stop}
        storedPending={storedPending}
        subagents={subagents}
        submittedAt={submittedAt}
        turn={turn}
      />
    </AssistantRuntimeProvider>
  );
}
