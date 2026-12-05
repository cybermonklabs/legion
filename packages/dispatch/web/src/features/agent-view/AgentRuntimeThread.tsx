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
  SHELL_COMMAND_REPORT_SEPARATOR,
  shellCommandReportOutput,
} from "@legion/contracts/agent-stream";
import { type ReactNode, useCallback, useLayoutEffect, useMemo, useRef } from "react";

import type { Message } from "../../api/types";
import { compareTimestamps } from "../../lib/timestamps";
import type { SessionSends } from "../conversation/useSessionSends";
import { isViewer } from "../refs/actor";
import { postDeletion } from "../refs/post-marks";
import { AgentThread } from "./AgentThread";
import {
  type AgentConversation,
  type DispatchTurn,
  dispatchTurns,
  type StreamMessage,
  type StreamPosition,
  toThreadMessages,
  turnSaysBody,
} from "./conversation";
import {
  type DispatchAuthor,
  type DispatchMarks,
  dispatchMetadata,
  type KeyedMessage,
  messageKey,
  rowKeyFromSendId,
  sendRowId,
} from "./dispatch-marks";
import { type LivePlace, useLiveViews } from "./live-views";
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
  useSendRows,
} from "./use-send-rows";
import type { AgentStreamStatus } from "./useAgentStream";

/** Who wrote a stored message, when it was not the viewer: its author as Dispatch recorded it
 *  (a session's stamped title with it, for `AgentName` to name it by), and its issue if any. */
function otherAuthor(message: Message, viewer: string | undefined): DispatchAuthor | undefined {
  return isViewer(message.author, viewer)
    ? undefined
    : { actor: message.author, issue: message.issue_key ?? undefined };
}

const DISPATCH_ID_PREFIX = "dispatch:";
const STREAM_ID_PREFIX = "stream:";
const SEND_ID_PREFIX = sendRowId("");

/** The id a stored Dispatch message is rendered under, which a streamed turn that took that
 *  message over carries as its `turn` mark: one key for both, spelt here alone. */
function dispatchId(messageId: string): string {
  return `${DISPATCH_ID_PREFIX}${messageId}`;
}

/** Escape the reserved prefixes so raw frame IDs cannot claim another row's rendered ID. */
function streamId(rawId: string): string {
  const reserved =
    rawId.startsWith(DISPATCH_ID_PREFIX) ||
    rawId.startsWith(STREAM_ID_PREFIX) ||
    rawId.startsWith(SEND_ID_PREFIX);
  return reserved ? `${STREAM_ID_PREFIX}${rawId}` : rawId;
}

/** An exact takeover uses the original Markdown part, with shell output in a separate part.
 *  When the stream represents part of the body differently (e.g. pictures as placeholders),
 *  leave that content as the stream supplied it. */
function localSendContent(
  content: KeyedMessage["content"],
  body: string,
  text: string,
  report: string | undefined
): KeyedMessage["content"] {
  if (report === undefined && text !== body) return content;
  const original = { text: body, type: "text" as const };
  return report === undefined ? [original] : [original, { text: report, type: "text" }];
}

function sendRow(
  slot: SendSlot,
  message: Omit<KeyedMessage, "id">,
  marks: DispatchMarks,
  storedAt?: string,
  stream?: StreamPosition
): TranscriptSend {
  const held = slot.kind === "held" || (slot.kind === "bound" && slot.held);
  return {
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

interface StoredShellReports {
  readonly byCommand: ReadonlyMap<string, ReadonlySet<string>>;
  readonly replies: ReadonlySet<string>;
}

const NOTHING_PRINTED = "The command printed nothing.";
const CUT = `${SHELL_COMMAND_REPORT_SEPARATOR}The output was cut at 8000 characters.`;
const WITHHELD = `${SHELL_COMMAND_REPORT_SEPARATOR}The agent was not handed this output: this session is no longer the one open here.`;
const FENCE = /^(`{3,})\n/u;
const EXIT_STATUS =
  /^\n\nThe command (?:ended with exit status -?[1-9]\d*|was stopped|was killed by SIG[A-Z0-9]+(?:[+-]\d+)?)\.$/u;
const TIMEOUT =
  /^\n\nThe command was stopped after -?(?:\d+(?:\.\d+)?(?:e[+-]\d+)?|Infinity) ms\.$/u;
const SPAWN_FAILURE = /^\n\nThe command could not start: [\s\S]*\.$/u;

function isShellCommand(body: string): boolean {
  return body.startsWith("!") && body.slice(1).trim() !== "";
}

/** The shared helper checks the exact prefix. The live view also checks what follows it:
 *  `shellCommandReport` fences even output that looks like a trailer, and refusals have
 *  neither a fence nor the sentence for empty output. */
function completedShellOutput(text: string, body: string): string | undefined {
  const output = shellCommandReportOutput(text, body);
  if (output === undefined || !isShellCommand(body)) return undefined;
  const fence = FENCE.exec(output)?.[1];
  let end: number;
  if (fence === undefined) {
    if (!output.startsWith(NOTHING_PRINTED)) return undefined;
    end = NOTHING_PRINTED.length;
  } else {
    // The writer chooses a fence longer than any backtick run in the output. Its first
    // reappearance must therefore close the block on its own line after nonempty output.
    const close = output.indexOf(fence, fence.length + 1);
    if (close <= fence.length + 2 || output[close - 1] !== "\n") return undefined;
    end = close + fence.length;
  }
  let tail = output.slice(end);
  if (tail.endsWith(WITHHELD)) tail = tail.slice(0, -WITHHELD.length);
  if (fence === undefined && SPAWN_FAILURE.test(tail)) return output;
  if (tail.startsWith(CUT)) tail = tail.slice(CUT.length);
  return tail === "" || EXIT_STATUS.test(tail) || TIMEOUT.test(tail) ? output : undefined;
}

/** Reuse the parts that are already drawn, including a replay's single full report part. */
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

/** Only a reply from this session to the exact stored command can supply its output. A reply's
 *  parent is the Dispatch id it names, not necessarily the root read that contains it. */
function collectStoredShellReports(
  stored: readonly AgentConversationMessage[],
  storedById: ReconciledRows["storedById"],
  sessionId: string
): StoredShellReports {
  const byCommand = new Map<string, Set<string>>();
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
    const outputs = byCommand.get(command.id);
    if (outputs === undefined) byCommand.set(command.id, new Set([output]));
    else outputs.add(output);
    replies.add(reply.id);
  }
  return { byCommand, replies };
}

/** Match stored user messages with the streamed turns that reproduce their text or report
 *  their shell output. A tag alone is not enough: any bus client can publish one. */
function mergeTranscript(
  stream: readonly StreamMessage[],
  turns: ReadonlyMap<string, DispatchTurn>,
  stored: readonly AgentConversationMessage[],
  previous: readonly TranscriptMessage[] | undefined,
  shellReports: StoredShellReports,
  rows: ReconciledRows,
  sessionId: string,
  viewer: string | undefined
) {
  const { byMessage, deferred, posted, slots, storedById } = rows;
  const timeline: TranscriptMessage[] = [];
  const local = new Map<string, TranscriptSend>();
  const deferredPlaces = new Map<string, StreamPosition | null>();
  const shellEchoes = new Map<string, ShellEcho>();
  let drawn: Map<string, TranscriptMessage> | undefined;
  let borrowed: Map<string, string> | undefined;
  function drawnRow(id: string): TranscriptMessage | undefined {
    if (drawn === undefined) {
      drawn = new Map();
      for (const row of previous ?? []) {
        if (row.role !== "user") continue;
        // The logical key can differ from a row's runtime ID. Prefer the logical match.
        const key = messageKey(row);
        drawn.set(key, row);
        if (key !== row.id && !drawn.has(row.id)) drawn.set(row.id, row);
        if (row.stream !== undefined && row.id.startsWith(DISPATCH_ID_PREFIX)) {
          borrowed ??= new Map();
          borrowed.set(row.stream.id, row.id);
        }
      }
    }
    return drawn.get(id);
  }

  let streamIds: Set<string> | undefined;
  function hasStreamRow(id: string): boolean {
    if (streamIds === undefined) {
      streamIds = new Set();
      for (const frame of stream) streamIds.add(frame.id);
    }
    return streamIds.has(id);
  }

  function addUser(message: TranscriptMessage, marks: DispatchMarks, source: Message): void {
    const slot = byMessage.get(source.id);
    if (slot === undefined) {
      timeline.push({ ...message, metadata: dispatchMetadata(marks) });
      return;
    }
    local.set(
      slot.rowKey,
      sendRow(
        slot,
        message,
        { ...marks, dispatchTurn: dispatchId(source.id), turn: undefined },
        source.created_at,
        message.stream
      )
    );
  }

  function addStored(message: Message, stream?: StreamPosition): void {
    const storedAt = message.created_at;
    const id = dispatchId(message.id);
    const corrected: DispatchMarks = {
      deleted: postDeletion(message) ?? undefined,
      edited: message.edited_at ?? undefined,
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
    const outputs = shellReports.byCommand.get(message.id);
    const echo = shellEchoes.get(message.id);
    let first: TranscriptMessage | undefined;
    if (
      message.author.kind === "user" &&
      !byMessage.has(message.id) &&
      isShellCommand(message.body)
    ) {
      // `turn` is written only after matching stored text. A raw frame counts as the first
      // row only if it passed the match in this merge. Do not reuse an id now drawn separately.
      const known = drawnRow(id);
      const keepsFrame =
        known?.stream !== undefined &&
        !known.id.startsWith(DISPATCH_ID_PREFIX) &&
        (known.id === echo?.drawn?.id || !hasStreamRow(known.stream.id));
      first = known?.id === id || keepsFrame ? known : echo?.drawn;
      // With no earlier paint, use the stored position for a stored report, as without replay.
      if (outputs === undefined) first ??= echo?.frame;
    }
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
        storedAt: first === undefined ? storedAt : first.storedAt,
        stream: first?.stream ?? stream,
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
    const turn = turns.get(frame.id);
    if (waiting !== undefined) {
      const body = sendSlotBody(waiting);
      if (
        turn !== undefined &&
        (completedShellOutput(turn.text, body) !== undefined || turnSaysBody(turn, body))
      ) {
        // The current holder and a single matching tag can suggest a position, not an identity.
        deferredPlaces.set(
          waiting.rowKey,
          deferredPlaces.has(waiting.rowKey) ? null : frame.stream
        );
      }
      continue;
    }
    const id = streamId(frame.id);
    const message = id === frame.id ? frame : { ...frame, id };
    if (turn === undefined) {
      timeline.push(message);
      continue;
    }
    const slot = byMessage.get(turn.dispatchMessageId);
    const source =
      storedById.get(turn.dispatchMessageId) ??
      (slot?.kind === "posted" ? slot.message : undefined);
    if (source?.author.kind !== "user") {
      timeline.push(message);
      continue;
    }
    const report = completedShellOutput(turn.text, source.body);
    if (report === undefined && !turnSaysBody(turn, source.body)) {
      timeline.push(message);
      continue;
    }
    const outputs = shellReports.byCommand.get(source.id);
    if (slot === undefined && isShellCommand(source.body)) {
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
      const prior = drawnRow(message.id);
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
      continue;
    }
    if (outputs !== undefined) {
      // A matching local echo is placement evidence; report text comes from the stored read.
      if (report !== undefined && !outputs.has(report)) {
        timeline.push(message);
      } else if (slot !== undefined && !taken.has(source.id)) {
        taken.add(source.id);
        addStored(source, message.stream);
      }
      continue;
    }
    const first = !taken.has(source.id);
    if (first) taken.add(source.id);
    else if (slot !== undefined) continue;
    const content =
      slot === undefined
        ? message.content
        : localSendContent(message.content, source.body, turn.text, report);
    addUser(
      { ...message, content },
      {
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
    .sort((left, right) => compareTimestamps(left.created_at, right.created_at));
  const streamedCount = timeline.length;
  for (const message of remaining) addStored(message);

  // Only ordinary streamed rows can borrow a stored runtime ID. Keep it after attribution
  // disappears unless a stored row needs it. A matching echo can also take over a stored user
  // already on screen; its other echoes keep their own turn keys.
  let neededStoredIds: Set<string> | undefined;
  for (let index = 0; previous !== undefined && index < streamedCount; index++) {
    const row = timeline[index];
    if (row?.role !== "user" || row.stream === undefined) continue;
    const key = messageKey(row);
    const before = drawnRow(key);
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
    if (
      id === undefined &&
      key.startsWith(DISPATCH_ID_PREFIX) &&
      before?.id === key &&
      before.stream === undefined
    ) {
      id = key;
    }
    if (id !== undefined) {
      timeline[index] = {
        ...row,
        id,
        metadata: dispatchMetadata({ ...row.metadata?.custom, turn: key === id ? undefined : key }),
      };
    }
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
  return { sends, timeline };
}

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
  commands,
  conversation,
  empty,
  front,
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
  sendDisabled,
  sessionId,
  stored,
  storedPending,
  streamStatus,
  viewer,
}: {
  /** The slash commands the composer completes, or undefined to offer none. */
  commands: readonly AgentStreamCommand[] | undefined;
  conversation: AgentConversation;
  empty: string;
  /** Whether this is the view the person is looking at; the transcript's own scrolling reads
   *  it (`AgentThread`). */
  front: boolean;
  /** The delivery modes this session takes, which the `/` list offers beside its commands. */
  modes: readonly MessageDeliveryMode[];
  /** The line above a transcript that holds turns while the session is silent, by the relay's
   *  word or the session list's, or undefined for none (`AgentThread`). */
  notice: string | undefined;
  /** Picks the mode the next message goes in, as the row under the message box does. */
  onPickMode: (mode: MessageDeliveryMode) => void;
  /** Hands `body` to the session as a write of its own, as the page's delivery mode stands. */
  onSend: (body: string) => void;
  /** Bumped once per message this viewer sent that the session accepted, so their own send takes
   *  them back to the live end (`AgentThread`'s `useLiveFollow`). */
  ownSendCount: number;
  /** Every message to the session Dispatch has not yet made, each shown as its own turn, and what
   *  acts on them. */
  sends: SessionSends;
  placeholder: string;
  /** Bumped once per rebuild of the whole transcript from the session's replay
   *  (`useAgentStream`'s `replays`). */
  replayCount: number;
  replayedIds: ReadonlySet<string>;
  resetKey: string;
  /** Holds the composer's Send while a model or thinking switch awaits the session. */
  sendDisabled: boolean;
  sessionId: string;
  stored: readonly AgentConversationRead[] | undefined;
  /** Whether the first stored read is still out (not a refresh of an existing answer). */
  storedPending: boolean;
  streamStatus: AgentStreamStatus;
  /** The signed-in human's login: their own messages read as theirs, every other one names its
   *  author. */
  viewer: string | undefined;
}): ReactNode {
  const storedRows = useMemo(() => (stored === undefined ? [] : storedMessages(stored)), [stored]);
  const stream = useMemo(() => toThreadMessages(conversation), [conversation]);
  const turns = useMemo(() => dispatchTurns(conversation), [conversation]);
  const previous = useRef<SendRowsCommit | null>(null);
  const rows = useSendRows(previous, sends.pending, storedRows, turns, sessionId, viewer);
  const shellReports = useMemo(
    () => collectStoredShellReports(storedRows, rows.storedById, sessionId),
    [rows.storedById, sessionId, storedRows]
  );
  const merged = useMemo(
    () =>
      mergeTranscript(
        stream,
        turns,
        storedRows,
        previous.current?.transcript.messages,
        shellReports,
        rows,
        sessionId,
        viewer
      ),
    [rows, sessionId, shellReports, storedRows, stream, turns, viewer]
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
  }, [rows, transcript]);
  const { slots } = rows;
  const { messages } = transcript;

  // `MountedLiveViews` keys each view by its session, so this component never outlives a move to
  // another session - the shell mounts one of it per session - and a view that sleeps is
  // unmounted altogether (D6). So neither the box nor this component owns what the person has
  // written or where they were reading: the session's entry in the live-view store does.
  const views = useLiveViews();

  const runtime = useExternalStoreRuntime({
    // The frames already arrive in assistant-ui's own message shape, so the store's converter
    // is the identity: `conversation.ts` is the one place the session's wire shape is read.
    convertMessage: (message: ThreadMessageLike) => message,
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
      const body = message.content
        .filter((part) => part.type === "text")
        .map((part) => part.text ?? "")
        .join("\n")
        .trim();
      onSend(body);
    },
  });

  // The box holds this session's kept draft, and every change of it goes back to the store as it
  // is made. Before paint, so the box never shows one session's draft under another. React runs
  // this effect's own cleanup before it runs again and at unmount, so the last text is written
  // back under the session it was written to, whatever took the view away - a move to another
  // session, or the view sleeping, which unmounts it.
  useLayoutEffect(() => {
    const composer = runtime.thread.composer;
    composer.setText(views.draft(sessionId));
    const keep = () => views.setDraft(sessionId, composer.getState().text);
    const unsubscribe = composer.subscribe(keep);
    return () => {
      unsubscribe();
      keep();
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

  return (
    <AssistantRuntimeProvider runtime={runtime}>
      <AgentThread
        commands={commands}
        contentIds={contentIds}
        empty={empty}
        front={front}
        held={sendDisabled}
        initialPlace={initialPlace}
        modes={modes}
        notice={notice}
        onPickMode={onPickMode}
        onPlace={onPlace}
        ownSendCount={ownSendCount}
        placeholder={placeholder}
        replayCount={replayCount}
        resetKey={resetKey}
        sends={sends}
        sessionId={sessionId}
        storedPending={storedPending}
      />
    </AssistantRuntimeProvider>
  );
}
