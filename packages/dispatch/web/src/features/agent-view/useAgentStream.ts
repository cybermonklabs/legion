import {
  AGENT_STREAM_HISTORY_PROBE,
  AGENT_STREAM_PROTOCOL,
  type AgentStreamConversationFrame,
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
  EMPTY_CONVERSATION,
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

export interface AgentHistoryView {
  readonly control: EarlierTurns | undefined;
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

interface History {
  readonly canProbe: boolean;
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
    canProbe: false,
    cursorReplay: 0,
    earlier: undefined,
    error: false,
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

function pauseHistory(history: History): History {
  if (!history.canProbe && !history.loading) return history;
  return { ...history, canProbe: false, loading: false };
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
          // The responder event precedes the replay. Only a replay can say a probe is needed.
          stopRead();
          update((previous) => {
            const history = pauseHistory(previous.history);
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
          const earlier = "earlier" in replay ? replay.earlier : undefined;
          const replayEarlier =
            earlier === null || (typeof earlier === "string" && earlier !== "")
              ? earlier
              : undefined;
          stopRead();
          update((previous) => {
            const history = boundary === undefined ? previous.history : NOTHING_HEARD.history;
            const replays = previous.replays + 1;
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
                canProbe: previous.responding !== false,
                cursorReplay: history.earlier === undefined ? replays : history.cursorReplay,
                earlier: history.earlier === undefined ? replayEarlier : history.earlier,
                loading: false,
                replayEarlier,
                unavailable: replayEarlier === undefined && history.unavailable,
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
                history: NOTHING_HEARD.history,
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
      scope,
    };
    active.current = current;
    unsubscribe = subscribe();
    const off = scope.live.onState(() => {
      if (scope.live.state().state !== "reconnecting") return;
      stopRead();
      update((previous) => {
        const history = pauseHistory(previous.history);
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

  const load = async (beforePrepend: () => void) => {
    const current = active.current;
    const before = history.earlier;
    if (
      current?.scope !== scope ||
      current.request !== undefined ||
      connection !== "open" ||
      heard.responding === false ||
      heard.refused ||
      typeof before !== "string"
    ) {
      return;
    }
    const request = new AbortController();
    current.request = request;
    update((previous) => ({
      ...previous,
      history: { ...previous.history, error: false, loading: true },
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
      beforePrepend();
      update((previous) => ({
        ...previous,
        conversation: mergeHistory(previous.conversation, page.frames),
        history: {
          ...previous.history,
          cursorReplay: previous.replays,
          earlier: page.earlier ?? null,
          loading: false,
          pages: previous.history.pages + 1,
        },
      }));
    } catch (error) {
      if (current.request !== request) return;
      const rejected = isAgentHistoryNoAnswer(error);
      // An opaque cursor can expire when the host restarts. Use a newer replay if we have one.
      // Otherwise ask for a replay, not another page: the next page still takes a press.
      const fresh =
        replays > history.cursorReplay && history.replayEarlier !== before
          ? history.replayEarlier
          : undefined;
      update((previous) => ({
        ...previous,
        history: {
          ...previous.history,
          canProbe: rejected ? false : previous.history.canProbe,
          cursorReplay: previous.replays,
          earlier: rejected ? fresh : before,
          error: true,
          loading: false,
        },
      }));
      if (rejected && fresh === undefined) current.resubscribe();
    } finally {
      if (current.request === request) current.request = undefined;
    }
  };

  const status = streamStatus(heard, connection);
  return {
    conversation: heard.conversation,
    history: {
      control:
        typeof history.earlier === "string"
          ? {
              disabled: connection !== "open" || status !== "live" || history.loading,
              error: history.error,
              kind: "page",
              load,
            }
          : history.unavailable
            ? { kind: "unavailable" }
            : undefined,
      pages: history.pages,
    },
    replays,
    responding: heard.responding,
    status,
  };
}
