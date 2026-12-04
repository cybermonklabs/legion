import {
  AGENT_STREAM_HISTORY_PROBE,
  AGENT_STREAM_PROTOCOL,
  type AgentStreamConversationFrame,
  type AgentStreamMessage,
} from "@legion/contracts/agent-stream";
import { useQueryClient } from "@tanstack/react-query";
import {
  useCallback,
  useEffect,
  useLayoutEffect,
  useMemo,
  useRef,
  useState,
  useSyncExternalStore,
} from "react";

import { api, isAgentHistoryNoAnswer } from "../../api/client";
import { type LiveSocketConnection, liveSocketFor } from "../../api/live-socket";
import {
  type AgentConversation,
  applyFrame,
  compareMessages,
  EMPTY_CONVERSATION,
  isRenderableFrame,
  mergeHistory,
  mergeReplay,
  resetStreamedTurns,
} from "./conversation";

/** Where the view's connection to the session stands. `not-answering` is the relay saying nobody
 *  answers on the session's control subject (`responding === false`). */
export type AgentStreamStatus =
  | "connecting"
  | "live"
  | "not-answering"
  | "reconnecting"
  | "unavailable";

export type EarlierTurns =
  | { kind: "unavailable" }
  | {
      kind: "page";
      disabled: boolean;
      error: boolean;
      load: (beforePrepend: () => void) => Promise<void>;
    };

export type GapControl = Extract<EarlierTurns, { kind: "page" }> & {
  /** The stream ID of the first turn on the newer side of the gap. */
  readonly beforeMessageId: string;
};

export interface AgentHistoryView {
  readonly control: EarlierTurns | undefined;
  readonly gaps?: readonly GapControl[];
  readonly pages: number;
}

export interface AgentStreamState {
  readonly conversation: AgentConversation;
  readonly status: AgentStreamStatus;
  /** Counts each replay that reaches the transcript, so the scroll hook can keep the reader's place. */
  readonly replays: number;
  /** Whether the session answers the relay on its control subject; `undefined` until it says.
   *  `false` is a session that is not answering the live view - an older plugin, one started
   *  without its plugin, or one no longer running - and reads as `not-answering` in `status`. A
   *  later answer of `true`, or any frame of the session's, turns it true again without this
   *  viewer reconnecting. */
  readonly responding: boolean | undefined;
  readonly history: AgentHistoryView;
}

/** What the view has heard on its subscription to one session. */
interface Heard {
  readonly conversation: AgentConversation;
  readonly replays: number;
  readonly responding: boolean | undefined;
  /** Whether any of the session's frames has arrived since the view subscribed. */
  readonly answered: boolean;
  /** Dispatch refused the subscription: a viewer who is not a person, a deployment with no relay,
   *  a session id that is not a UUID, a socket at its cap. Final for this session id: the socket
   *  never sends a refused view again. */
  readonly refused: boolean;
  readonly history: History;
}

interface HistoryGap {
  readonly older: AgentStreamMessage;
  readonly newer: AgentStreamMessage;
  readonly before: string;
  readonly error: boolean;
  /** The replay cursor that started this walk, distinct from its next page. */
  readonly replayBefore: string;
}

interface History {
  readonly canProbe: boolean;
  /** The last turn held before waiting for a replay. Null means no turns, undefined no wait. */
  readonly beforeReplay: AgentStreamMessage | null | undefined;
  readonly gaps: readonly HistoryGap[];
  /** The most recent replay's position, used to recover from an unreadable cursor. */
  readonly replayEarlier: string | null | undefined;
  /** Next page position. Undefined is unknown; null means this view reached the start. */
  readonly earlier: string | null | undefined;
  readonly cursorReplay: number;
  readonly loading: boolean;
  readonly unavailable: boolean;
  readonly error: boolean;
  readonly pages: number;
}

const NOTHING_HEARD: Heard = {
  answered: false,
  conversation: EMPTY_CONVERSATION,
  history: {
    beforeReplay: undefined,
    canProbe: false,
    cursorReplay: 0,
    earlier: undefined,
    error: false,
    gaps: [],
    loading: false,
    pages: 0,
    replayEarlier: undefined,
    unavailable: false,
  },
  refused: false,
  replays: 0,
  responding: undefined,
};

/**
 * Where the view's connection to the session stands, from the socket's state and what the view
 * has heard. A refusal outranks the socket's state; a lost socket outranks what the view last
 * heard; and the relay's word that nobody answers outranks having heard from it at all, until a
 * frame or a later answer of `true` says the session speaks again.
 */
function streamStatus(heard: Heard, connection: LiveSocketConnection): AgentStreamStatus {
  if (heard.refused) return "unavailable";
  if (connection === "reconnecting") return "reconnecting";
  if (heard.responding === false) return "not-answering";
  if (heard.answered) return "live";
  return "connecting";
}

function pauseHistory({ conversation, history }: Heard): History {
  if (history.beforeReplay !== undefined && !history.canProbe && !history.loading) return history;
  return {
    ...history,
    beforeReplay:
      history.beforeReplay === undefined
        ? (conversation.messages.at(-1) ?? null)
        : history.beforeReplay,
    canProbe: false,
    loading: false,
  };
}

interface MessageBounds {
  readonly first: AgentStreamMessage;
  readonly last: AgentStreamMessage;
}

function messageBounds(frames: readonly unknown[]): MessageBounds | undefined {
  let first: AgentStreamMessage | undefined;
  let last: AgentStreamMessage | undefined;
  for (const frame of frames) {
    if (!isRenderableFrame(frame) || frame.kind !== "message" || frame.seq <= 0) continue;
    const { message } = frame;
    if (first === undefined || compareMessages(message, first) < 0) first = message;
    if (last === undefined || compareMessages(message, last) > 0) last = message;
  }
  return first === undefined || last === undefined ? undefined : { first, last };
}

function reachesTurn(oldest: AgentStreamMessage, turn: AgentStreamMessage): boolean {
  return oldest.id === turn.id || compareMessages(oldest, turn) <= 0;
}

function replayGaps(
  gaps: readonly HistoryGap[],
  bounds: MessageBounds | undefined,
  before: string | null | undefined
): readonly HistoryGap[] {
  if (bounds === undefined || gaps.length === 0) return gaps;
  const { first, last } = bounds;
  return gaps.flatMap((gap) => {
    if (compareMessages(last, gap.newer) < 0) return [gap];
    const startsAfter = compareMessages(first, gap.newer) > 0;
    if (!startsAfter && reachesTurn(first, gap.older)) return [];
    // A new replay cursor can restart a failed walk even if its tail starts after the gap.
    // The same replay cannot rewind a later page that still has its own cursor.
    if (typeof before === "string" && before !== gap.replayBefore && (!startsAfter || gap.error)) {
      return [
        {
          ...gap,
          before,
          error: false,
          newer: startsAfter ? gap.newer : first,
          replayBefore: before,
        },
      ];
    }
    return [gap];
  });
}

function readHistoryCursor(value: unknown): string | null | undefined {
  return value === null || (typeof value === "string" && value !== "") ? value : undefined;
}

function readConversation(value: unknown): AgentStreamConversationFrame | undefined {
  if (typeof value !== "object" || value === null) return undefined;
  const frame = value as AgentStreamConversationFrame;
  return frame.v === AGENT_STREAM_PROTOCOL &&
    frame.kind === "conversation" &&
    typeof frame.id === "string" &&
    frame.id !== "" &&
    Number.isSafeInteger(frame.seq) &&
    (frame.changed === undefined || frame.changed === true)
    ? frame
    : undefined;
}

/** The relay and query cache keep no transcript. This mount merges replays and pages for its
 * active chain, but leaves the abandoned turns behind when the session moves to another. */
export function useAgentStream(sessionID: string): AgentStreamState {
  const queryClient = useQueryClient();
  const live = liveSocketFor(queryClient);
  const scope = useMemo(() => ({ live, sessionID }), [live, sessionID]);
  // The connection alone: none of the delivery pages' live state belongs to this view.
  const connection = useSyncExternalStore(live.onState, () => live.state().state);
  const [snapshot, setSnapshot] = useState<{ scope: typeof scope; heard: Heard }>();
  const heard = snapshot?.scope === scope ? snapshot.heard : NOTHING_HEARD;
  const { history } = heard;
  const active = useRef<{
    scope: typeof scope;
    request: AbortController | undefined;
    revision: number;
    resubscribe: () => void;
  }>(null);
  const update = useCallback(
    (change: (previous: Heard) => Heard) =>
      setSnapshot((previous) => {
        const last = previous?.scope === scope ? previous.heard : NOTHING_HEARD;
        const heard = change(last);
        return heard === last ? previous : { scope, heard };
      }),
    [scope]
  );

  useLayoutEffect(() => {
    setSnapshot((previous) => (previous?.scope === scope ? previous : undefined));
    const stopRead = () => {
      current.revision += 1;
      current.request?.abort();
      current.request = undefined;
    };
    let conversation: AgentStreamConversationFrame | undefined;
    const observeConversation = (next: AgentStreamConversationFrame): boolean => {
      const replaced =
        conversation === undefined ? next.changed === true : next.id !== conversation.id;
      conversation = next;
      return replaced;
    };
    const subscribe = () =>
      scope.live.subscribeAgent(scope.sessionID, {
        onResponder: ({ responding }) => {
          // The relay reports its responder before forwarding live frames, even when the replay
          // times out. Keep the old boundary until a replay arrives on a later watch tick.
          stopRead();
          update((previous) => {
            const history = pauseHistory(previous);
            if (
              previous.answered &&
              previous.responding === responding &&
              history === previous.history
            ) {
              return previous;
            }
            return { ...previous, answered: true, history, responding };
          });
        },
        onReplay: (replay) => {
          if (
            typeof replay !== "object" ||
            replay === null ||
            !("frames" in replay) ||
            !Array.isArray(replay.frames)
          ) {
            console.error("agent view: a replay with no list of frames", replay);
            update((previous) => (previous.answered ? previous : { ...previous, answered: true }));
            return;
          }
          const frames: readonly unknown[] = replay.frames;
          const next = "conversation" in replay ? readConversation(replay.conversation) : undefined;
          // The relay can forward frames queued during its replay request after the replay.
          // An older announcement or replay must not put a discarded chain back.
          if (next !== undefined && conversation !== undefined && next.seq < conversation.seq) {
            return;
          }
          const boundary = next !== undefined && observeConversation(next) ? next.seq : undefined;
          const earlier = readHistoryCursor("earlier" in replay ? replay.earlier : undefined);
          stopRead();
          update((previous) => {
            const history = boundary === undefined ? previous.history : NOTHING_HEARD.history;
            const replays = previous.replays + 1;
            const kept =
              history.beforeReplay === undefined
                ? previous.conversation.messages.at(-1)
                : history.beforeReplay;
            const bounded = typeof earlier === "string" && kept !== undefined && kept !== null;
            const bounds =
              history.gaps.length > 0 || (boundary === undefined && bounded)
                ? messageBounds(frames)
                : undefined;
            const first = bounds?.first;
            let gap: HistoryGap | undefined;
            if (
              boundary === undefined &&
              bounded &&
              first !== undefined &&
              !reachesTurn(first, kept)
            ) {
              gap = {
                before: earlier,
                error: false,
                newer: first,
                older: kept,
                replayBefore: earlier,
              };
            }
            const retainedGaps = replayGaps(history.gaps, bounds, earlier);
            // A replay cursor in the middle is not a position at the top, even if the gap closes.
            const replayEarlier =
              gap !== undefined || retainedGaps.some((gap) => gap.before === earlier)
                ? undefined
                : earlier;
            return {
              ...previous,
              answered: true,
              conversation: mergeReplay(
                boundary === undefined
                  ? previous.conversation
                  : resetStreamedTurns(previous.conversation, boundary),
                frames
              ),
              history: {
                ...history,
                beforeReplay: undefined,
                canProbe: previous.responding !== false && earlier === undefined,
                cursorReplay: history.earlier === undefined ? replays : history.cursorReplay,
                earlier: history.earlier === undefined ? replayEarlier : history.earlier,
                gaps: gap === undefined ? retainedGaps : [...retainedGaps, gap],
                loading: false,
                replayEarlier,
                unavailable: earlier === undefined && history.unavailable,
              },
              replays,
            };
          });
        },
        onFrame: (frame) => {
          const next = readConversation(frame);
          const afterSeq = conversation?.seq;
          if (next !== undefined) {
            if (afterSeq !== undefined && next.seq <= afterSeq) return;
            if (observeConversation(next)) {
              stopRead();
              update((previous) => ({
                ...previous,
                answered: true,
                conversation: resetStreamedTurns(previous.conversation, next.seq),
                history: { ...NOTHING_HEARD.history, beforeReplay: null },
                responding: true,
              }));
              // Replace just this subscription on the shared socket; its reply brings the
              // new chain's cursor and the turns already in its tail.
              current.resubscribe();
              return;
            }
          }
          update((previous) => {
            const conversation = applyFrame(previous.conversation, frame, afterSeq);
            if (
              previous.answered &&
              previous.responding === true &&
              conversation === previous.conversation
            ) {
              return previous;
            }
            return { ...previous, answered: true, conversation, responding: true };
          });
        },
        onUnavailable: () => {
          stopRead();
          update((previous) => (previous.refused ? previous : { ...previous, refused: true }));
        },
      });
    let unsubscribe: () => void;
    const current = {
      request: undefined as AbortController | undefined,
      resubscribe: () => {
        unsubscribe();
        unsubscribe = subscribe();
      },
      revision: 0,
      scope,
    };
    active.current = current;
    unsubscribe = subscribe();
    const off = scope.live.onState(() => {
      if (scope.live.state().state !== "reconnecting") return;
      stopRead();
      update((previous) => {
        const history = pauseHistory(previous);
        return history === previous.history ? previous : { ...previous, history };
      });
    });
    return () => {
      stopRead();
      active.current = null;
      off();
      unsubscribe();
    };
  }, [scope, update]);

  const { replays } = heard;
  const probeReplay =
    connection === "open" && !heard.refused && history.canProbe && history.earlier === undefined
      ? replays
      : null;
  useEffect(() => {
    const current = active.current;
    if (probeReplay === null || current?.scope !== scope || current.request !== undefined) return;
    const request = new AbortController();
    current.request = request;
    const reportSupport = (unavailable: boolean | undefined) => {
      if (current.request !== request) return;
      current.request = undefined;
      if (unavailable !== undefined) {
        update((previous) =>
          previous.history.unavailable === unavailable
            ? previous
            : { ...previous, history: { ...previous.history, unavailable } }
        );
      }
    };
    void api
      .getAgentStreamHistory(scope.sessionID, AGENT_STREAM_HISTORY_PROBE, request.signal)
      .then(
        () => reportSupport(false),
        (error: unknown) => reportSupport(isAgentHistoryNoAnswer(error) ? true : undefined)
      );
  }, [probeReplay, scope, update]);

  const status = streamStatus(heard, connection);
  const canLoad = connection === "open" && status === "live" && history.beforeReplay === undefined;
  const load = useCallback(
    async (gap: HistoryGap | undefined, beforePrepend?: () => void) => {
      const current = active.current;
      const before = gap?.before ?? history.earlier;
      if (
        !canLoad ||
        current?.scope !== scope ||
        current.request !== undefined ||
        typeof before !== "string"
      ) {
        return;
      }
      const request = new AbortController();
      current.request = request;
      current.revision += 1;
      update((previous) => ({
        ...previous,
        history: {
          ...previous.history,
          error: gap === undefined ? false : previous.history.error,
          loading: true,
        },
      }));
      try {
        const page = await api.getAgentStreamHistory(scope.sessionID, before, request.signal);
        if (current.request !== request) return;
        if (
          page?.v !== AGENT_STREAM_PROTOCOL ||
          page.kind !== "history" ||
          page.session_id !== scope.sessionID ||
          !Array.isArray(page.frames)
        ) {
          throw new Error("Invalid agent history page");
        }
        const earlier = readHistoryCursor(page.earlier);
        const first = gap === undefined ? undefined : messageBounds(page.frames)?.first;
        beforePrepend?.();
        update((previous) => {
          const history = {
            ...previous.history,
            loading: false,
            pages: previous.history.pages + 1,
          };
          if (gap === undefined) {
            history.cursorReplay = previous.replays;
            history.earlier = earlier ?? null;
          } else {
            const reached = first !== undefined && reachesTurn(first, gap.older);
            const more = typeof earlier === "string" && earlier !== before;
            history.gaps = history.gaps.flatMap((candidate) => {
              if (candidate !== gap) return [candidate];
              if (reached) return [];
              return [
                {
                  ...gap,
                  before: more ? earlier : before,
                  error: !more,
                  newer: first ?? gap.newer,
                },
              ];
            });
          }
          return {
            ...previous,
            conversation: mergeHistory(previous.conversation, page.frames),
            history,
          };
        });
      } catch (error) {
        if (current.request !== request) return;
        if (gap !== undefined) {
          update((previous) => ({
            ...previous,
            history: {
              ...previous.history,
              gaps: previous.history.gaps.map((candidate) =>
                candidate === gap ? { ...gap, error: true } : candidate
              ),
              loading: false,
            },
          }));
          // A retry may be using a cursor invalidated by a host restart.
          if (gap.error && isAgentHistoryNoAnswer(error)) current.resubscribe();
          return;
        }
        const rejected = isAgentHistoryNoAnswer(error);
        // An opaque top cursor can expire when the host restarts. Use a newer top cursor if
        // we have one. Never replace it with the cursor of a gap inside the transcript.
        const fresh =
          replays > history.cursorReplay && history.replayEarlier !== before
            ? history.replayEarlier
            : undefined;
        const refresh = rejected && fresh === undefined && history.gaps.length === 0;
        update((previous) => ({
          ...previous,
          history: {
            ...previous.history,
            canProbe: rejected ? false : previous.history.canProbe,
            cursorReplay: previous.replays,
            earlier: rejected && (fresh !== undefined || refresh) ? fresh : before,
            error: true,
            loading: false,
          },
        }));
        if (refresh) current.resubscribe();
      } finally {
        if (current.request === request) current.request = undefined;
      }
    },
    [canLoad, history, replays, scope, update]
  );

  const disabled = !canLoad || history.loading;
  const automatic = disabled ? undefined : history.gaps.find((gap) => !gap.error);
  useEffect(() => {
    const current = active.current;
    if (automatic === undefined || current?.scope !== scope || current.request !== undefined) {
      return;
    }
    const revision = current.revision;
    let cancelled = false;
    // Publish the control first. A press and this automatic read share one request slot.
    queueMicrotask(() => {
      if (!cancelled && current.revision === revision) void load(automatic);
    });
    return () => {
      cancelled = true;
    };
  }, [automatic, load, scope]);

  const gaps = useMemo<readonly GapControl[]>(
    () =>
      history.gaps.map((gap) => ({
        beforeMessageId: gap.newer.id,
        disabled,
        error: gap.error,
        kind: "page",
        load: () => load(gap),
      })),
    [disabled, history.gaps, load]
  );
  let control: AgentHistoryView["control"] = gaps[0];
  if (typeof history.earlier === "string") {
    control = {
      disabled,
      error: history.error,
      kind: "page",
      load: (beforePrepend) => load(undefined, beforePrepend),
    };
  } else if (history.unavailable) {
    control = { kind: "unavailable" };
  }
  return {
    conversation: heard.conversation,
    history: {
      control,
      ...(gaps.length > 0 ? { gaps } : {}),
      pages: history.pages,
    },
    replays,
    responding: heard.responding,
    status,
  };
}
