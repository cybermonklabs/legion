import {
  AssistantRuntimeProvider,
  type ThreadMessageLike,
  useExternalStoreRuntime,
} from "@assistant-ui/react";
import type { AgentStreamCommand, MessageDeliveryMode } from "@legion/contracts";
import { isShellCommandReport } from "@legion/contracts/agent-stream";
import { type ReactNode, useCallback, useLayoutEffect, useMemo, useRef } from "react";

import type { Message, MessageRead } from "../../api/types";
import { compareTimestamps } from "../../lib/timestamps";
import { withdrawnFromSession } from "../agents/attempts";
import type { SessionSends } from "../conversation/useSessionSends";
import { isViewer } from "../refs/actor";
import { postDeletion } from "../refs/post-marks";
import { AgentThread, type SendAgainControl, type StopPresentation } from "./AgentThread";
import {
  type AgentConversation,
  type DispatchTurn,
  dispatchTurns,
  toThreadMessages,
  turnSaysBody,
} from "./conversation";
import {
  type DispatchAuthor,
  dispatchMetadata,
  type KeyedMessage,
  turnKey,
} from "./dispatch-marks";
import { type LivePlace, useLiveViews } from "./live-views";
import { storedMessages } from "./stored-messages";
import type { AgentHistoryView, GapControl } from "./useAgentStream";

/** Who wrote a stored message, when it was not the viewer: its author as Dispatch recorded it
 *  (a session's stamped title with it, for `AgentName` to name it by), and its issue if any. */
function otherAuthor(message: Message, viewer: string | undefined): DispatchAuthor | undefined {
  return isViewer(message.author, viewer)
    ? undefined
    : { actor: message.author, issue: message.issue_key ?? undefined };
}

const DISPATCH_ID_PREFIX = "dispatch:";
const STREAM_ID_PREFIX = "stream:";

/** The id a stored Dispatch message is rendered under, which a streamed turn that took that
 *  message over carries as its `turn` mark: one key for both, spelt here alone. */
function dispatchId(messageId: string): string {
  return `${DISPATCH_ID_PREFIX}${messageId}`;
}

/** Escape both prefixes so rendered stream IDs stay distinct from stored IDs and each other. */
function streamId(rawId: string): string {
  return rawId.startsWith(DISPATCH_ID_PREFIX) || rawId.startsWith(STREAM_ID_PREFIX)
    ? `${STREAM_ID_PREFIX}${rawId}`
    : rawId;
}

/** History speaks in raw stream IDs, not in the keys assistant-ui renders. */
function originalStreamId(id: string, renamed: ReadonlyMap<string, string>): string | undefined {
  return renamed.get(id) ?? (id.startsWith(DISPATCH_ID_PREFIX) ? undefined : id);
}

/**
 * Whether a streamed user turn is the stored message it names, so the view draws the pair once
 * rather than one under the other, and which of the two it is.
 *
 * A turn saying what the person wrote is that message, beside what the stream names of what the
 * message carried, such as a picture's `[image]` (`turnSaysBody`, which holds the row to the
 * body's own lines and to the body's own pictures): `"says-body"`. So is the report of a
 * person's `!command` (INFRA-812, R4): the session runs the line itself and publishes the
 * person's line and what the command printed as one user message, because the person ran it and
 * the host wrote nothing (`shellCommandReport` in `packages/pi-envoy/src/typed-shell.ts`). What
 * a report reads like is one rule both packages import rather than spell twice
 * (`isShellCommandReport` in `@legion/contracts`): the body is a `!` command, and the turn opens
 * with that whole body and a blank line, so the turn still says what the person said and the
 * rest of it - the fenced output and how the command ended - is the session's answer to that
 * line. A report is named as one (`"report"`) because the session also posts it as its reply to
 * that message, which the caller draws nowhere.
 *
 * Anything else is left to show beside the stored copy (`"no"`): the bus is open to any client,
 * and a tag is no licence to put words in a person's mouth.
 */
function takesOverStored(turn: DispatchTurn, body: string): "no" | "report" | "says-body" {
  if (isShellCommandReport(turn.text, body)) return "report";
  return turnSaysBody(turn, body) ? "says-body" : "no";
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
  history,
  modes,
  notice,
  onPickMode,
  onSend,
  ownSendCount,
  sends,
  placeholder,
  replayCount,
  resetKey,
  sendAgain,
  sendDisabled,
  sessionId,
  stop,
  stored,
  viewer,
}: {
  /** The slash commands the composer completes, or undefined to offer none. */
  commands: readonly AgentStreamCommand[] | undefined;
  conversation: AgentConversation;
  empty: string;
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
  onSend: (body: string) => void;
  /** Bumped once per message this viewer sent that the session accepted, so their own send takes
   *  them back to the live end (`AgentThread`'s `useLiveFollow`). */
  ownSendCount: number;
  /** Every message to the session Dispatch has not yet made, each shown as its own turn, and what
   *  acts on them. */
  sends: SessionSends;
  placeholder: string;
  /** Bumped once per replay merged into the transcript (`useAgentStream`'s `replays`). */
  replayCount: number;
  resetKey: string;
  sendAgain: SendAgainControl;
  /** Holds the composer's Send while a model or thinking switch awaits the session. */
  sendDisabled: boolean;
  sessionId: string;
  stop: StopPresentation;
  stored: readonly MessageRead[] | undefined;
  /** The signed-in human's login: their own messages read as theirs, every other one names its
   *  author. */
  viewer: string | undefined;
}): ReactNode {
  const { messages: streamedMessages, results } = conversation;
  // Use raw IDs here. Keep only the stored users and borrowers in the last committed transcript.
  const committedKeys = useRef<{
    readonly storedUsers: ReadonlySet<string>;
    readonly borrowed: ReadonlyMap<string, string>;
  } | null>(null);
  const { rowKeys, messages, renamedStreamIds } = useMemo(() => {
    const renamed = new Map<string, string>();
    const previousKeys = committedKeys.current;
    const nextKeys = { storedUsers: new Set<string>(), borrowed: new Map<string, string>() };
    const transcript = { messages: streamedMessages, results };
    const messagesOfReads = storedMessages(stored ?? []);
    // A person's direct message the session took as its own user turn is in the stream too,
    // normally tagged with its Dispatch id: then it shows once, where the session took it, still
    // naming whoever wrote it. An untagged one is returned unchanged and its stored copy is never
    // taken, so it shows twice (`packages/pi-envoy/README.md`, "A person's message from
    // Dispatch", says which turns go untagged). Any
    // bus client can publish a tag, so only a person's stored message can be one, and only a
    // streamed message saying what that person wrote - beside what the stream names of what the
    // message carried, such as a picture's `[image]` - or answering their `!` line, replaces its
    // stored copy (`takesOverStored`). A `!` line's report also reaches Dispatch as this
    // session's reply to that message, which is the same text once more: the turn the stream
    // took over is the one the reader gets, and that reply is drawn nowhere (`reported`).
    const byID = new Map<string, Message>();
    for (const message of messagesOfReads) byID.set(message.id, message);
    const matched = new Map<string, Message>();
    // If several turns match the same source, only the first can inherit its stored row's ID.
    const taken = new Map<string, string>();
    // The `!` messages whose report the stream took over. The plugin posts that report twice -
    // this frame, and the reply on Dispatch every message to a session gets - so the stored
    // reply to one of these is the same text again, and the view draws it nowhere.
    const reported = new Set<string>();
    const withdrawnBody = (message: Message): string | undefined =>
      withdrawnFromSession(message.deliveries, sessionId) ? message.body : undefined;
    for (const [id, turn] of dispatchTurns(transcript)) {
      const source = byID.get(turn.dispatchMessageId);
      if (source?.author.kind !== "user") continue;
      const takeover = takesOverStored(turn, source.body);
      if (takeover === "no") continue;
      matched.set(id, source);
      if (!taken.has(source.id)) taken.set(source.id, id);
      if (takeover === "report") reported.add(source.id);
    }
    // Hide the session's own reply to a `!` message whose report the stream already took over.
    const remainsStored = (message: Message): boolean =>
      !taken.has(message.id) &&
      !(
        message.author.kind === "session" &&
        message.author.id === sessionId &&
        message.in_reply_to !== null &&
        reported.has(message.in_reply_to)
      );
    const streamed = toThreadMessages(transcript).map((message) => {
      const rawId = message.id;
      const ownId = streamId(rawId);
      const source = matched.get(rawId);
      let borrowed = message.role === "user" ? previousKeys?.borrowed.get(rawId) : undefined;
      if (borrowed !== undefined) {
        // Losing the match changes attribution, not the ID, unless the stored row needs it.
        const formerSource = byID.get(borrowed);
        if (formerSource !== undefined && remainsStored(formerSource)) borrowed = undefined;
      }
      if (
        borrowed === undefined &&
        source !== undefined &&
        previousKeys?.storedUsers.has(source.id) &&
        taken.get(source.id) === rawId
      ) {
        borrowed = source.id;
      }
      if (borrowed !== undefined) nextKeys.borrowed.set(rawId, borrowed);
      const id = borrowed === undefined ? ownId : dispatchId(borrowed);
      if (borrowed !== undefined || id !== rawId) renamed.set(id, rawId);
      if (borrowed === undefined && source === undefined) {
        return id === rawId ? message : { ...message, id };
      }
      return {
        ...message,
        id,
        metadata: dispatchMetadata({
          author: source === undefined ? undefined : otherAuthor(source, viewer),
          turn:
            source === undefined
              ? ownId
              : borrowed === source.id
                ? undefined
                : dispatchId(source.id),
          withdrawnBody: source === undefined ? undefined : withdrawnBody(source),
        }),
      };
    });
    // Dispatch's side of the conversation, interleaved with the stream by time: what the session
    // wrote is its reply, what the viewer wrote is theirs, and anything anyone else sent the
    // session (another human's direct message, an issue message, another agent) says who. The
    // stream's times are whole milliseconds, so the merge below compares milliseconds; the stored
    // messages carry microseconds, so they are put in time order first, and the stable merge keeps
    // that order between two stored messages in one millisecond.
    const dispatch: KeyedMessage[] = messagesOfReads
      .filter(remainsStored)
      .sort((left, right) => compareTimestamps(left.created_at, right.created_at))
      .map((message) => {
        const content = [{ text: message.body, type: "text" as const }];
        const createdAt = new Date(message.created_at);
        const id = dispatchId(message.id);
        if (message.author.kind === "user") nextKeys.storedUsers.add(message.id);
        // A deleted message's body is cleared, and an edited one carries the time of the edit:
        // the turn reads both from the marks and draws the deleted line where the text was.
        const deleted = postDeletion(message);
        const corrected = {
          ...(deleted === null ? {} : { deleted }),
          ...(message.edited_at === null ? {} : { edited: message.edited_at }),
        };
        if (message.author.kind === "session" && message.author.id === sessionId) {
          return {
            content,
            createdAt,
            id,
            metadata: dispatchMetadata({ ...corrected, dispatch: true }),
            role: "assistant" as const,
            status: { reason: "stop", type: "complete" } as const,
          };
        }
        return {
          content,
          createdAt,
          id,
          metadata: dispatchMetadata({
            ...corrected,
            author: otherAuthor(message, viewer),
            withdrawnBody: withdrawnBody(message),
          }),
          role: "user" as const,
        };
      });
    return {
      rowKeys: nextKeys,
      renamedStreamIds: renamed,
      messages: [...streamed, ...dispatch].sort(
        (left, right) => (left.createdAt?.getTime() ?? 0) - (right.createdAt?.getTime() ?? 0)
      ),
    };
  }, [streamedMessages, results, sessionId, stored, viewer]);
  useLayoutEffect(() => {
    committedKeys.current = rowKeys;
  }, [rowKeys]);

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
    (place: LivePlace | null) => views.setPlace(sessionId, place),
    [sessionId, views]
  );

  // What `useLiveFollow` reads the transcript from, in render order; `AgentThread` renders the
  // same key into each turn's `data-message-id`, so the hook can find the turn a reader was on.
  const contentIds = useMemo(
    () => messages.map((message) => turnKey(message.metadata?.custom ?? {}, message.id)),
    [messages]
  );
  const historyMessages = conversation.historyMessages;
  const earlierIds = useMemo(() => {
    if (historyMessages === undefined || historyMessages.size === 0) return undefined;
    const ids = new Set<string>();
    for (const [index, message] of messages.entries()) {
      const key = contentIds[index];
      const rawId = originalStreamId(message.id, renamedStreamIds);
      if (rawId !== undefined && key !== undefined && historyMessages.has(rawId)) {
        ids.add(key);
      }
    }
    return ids;
  }, [contentIds, historyMessages, messages, renamedStreamIds]);
  const gapControls = useMemo(() => {
    if (history.gaps.length === 0) return undefined;
    const byStreamId = new Map(history.gaps.map((gap) => [gap.beforeMessageId, gap]));
    const byTurn = new Map<string, GapControl>();
    for (const [index, message] of messages.entries()) {
      // Match by stream ID, then render at the same key as the turn (possibly a Dispatch ID).
      const rawId = originalStreamId(message.id, renamedStreamIds);
      const gap = rawId === undefined ? undefined : byStreamId.get(rawId);
      const key = contentIds[index];
      if (gap !== undefined && key !== undefined) byTurn.set(key, gap);
    }
    return byTurn;
  }, [contentIds, history.gaps, messages, renamedStreamIds]);

  return (
    <AssistantRuntimeProvider runtime={runtime}>
      <AgentThread
        commands={commands}
        contentIds={contentIds}
        earlierIds={earlierIds}
        earlierTurns={history.control}
        empty={empty}
        front={front}
        gapControls={gapControls}
        held={sendDisabled}
        historyPages={history.pages}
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
        stop={stop}
      />
    </AssistantRuntimeProvider>
  );
}
