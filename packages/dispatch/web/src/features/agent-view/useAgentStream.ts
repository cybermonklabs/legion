import {
  AGENT_STREAM_HISTORY_PROBE,
  AGENT_STREAM_PROTOCOL,
  type AgentStreamConversationFrame,
  type AgentStreamFrame,
  type AgentStreamReplayNeededFrame,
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

import {
  ApiError,
  api,
  isAgentHistoryNoAnswer,
  isNotOfferedYet,
  isReadRefusal,
} from "../../api/client";
import { type LiveSocketConnection, liveSocketFor } from "../../api/live-socket";
import { useReadState } from "../../api/page-error";
import { beginReadAttempt } from "../../api/query-client";
import { trackLiveDisplay } from "../../lib/browser-timings";
import {
  type AgentHistory,
  acceptHistoryPage,
  acceptHistoryReplay,
  anchorPendingGap,
  beginHistoryPage,
  dueTopRead,
  EMPTY_HISTORY,
  finishHistoryProbe,
  type HistoryPageRead,
  type HistoryPress,
  historyReadOut,
  historyTopControl,
  type PageableGap,
  pageNeedsReplay,
  pauseHistory,
  rejectHistoryPage,
  rowsSince,
} from "./agent-history";
import type { PictureReadReports } from "./agent-images-part";
import {
  type AgentConversation,
  applyRenderableFrame,
  EMPTY_CONVERSATION,
  liveFrame,
  resetStreamedTurns,
} from "./conversation";
import { readRenderableFrame } from "./renderable-frame";

export type AgentStreamStatus =
  | "connecting"
  | "live"
  | "not-answering"
  | "reconnecting"
  | "unavailable";

export type EarlierTurns =
  | { kind: "checking" | "unavailable" }
  | { kind: "waiting"; disabled: true }
  | {
      kind: "page";
      disabled: boolean;
      error: boolean;
      held: boolean;
      loading: boolean;
      load: (beforePrepend: () => void) => Promise<void>;
    };

export type GapControl =
  | { kind: "unavailable" | "waiting"; readonly beforeMessageId: string }
  | {
      kind: "gap";
      readonly beforeMessageId: string;
      disabled: boolean;
      error: boolean;
      held: boolean;
      loading: boolean;
      load: () => Promise<void>;
    };

export interface AgentHistoryView {
  readonly control: EarlierTurns | undefined;
  readonly gaps: readonly GapControl[];
  readonly pages: number;
}

interface Restored<State> {
  readonly replay: number;
  readonly state: State;
}

export interface RestoredActivity {
  readonly plan: Restored<AgentConversation["plan"]> | undefined;
  readonly subagents: Restored<AgentConversation["subagents"]> | undefined;
}

export interface AgentStreamState {
  readonly conversation: AgentConversation;
  readonly replayedIds: ReadonlySet<string>;
  readonly restored: RestoredActivity;
  readonly status: AgentStreamStatus;
  readonly replays: number;
  readonly hasReplayOrCommands: boolean;
  readonly responding: boolean | undefined;
  readonly history: AgentHistoryView;
  readonly historyRefused: boolean;
  readonly rowsSince: number | undefined;
  readonly pictureReports: PictureReadReports;
}

export const agentHistoryKey = (sessionID: string) =>
  ["agents", sessionID, "stream", "history"] as const;

interface Heard {
  readonly conversation: AgentConversation;
  readonly conversationId: string | undefined;
  readonly replayedIds: ReadonlySet<string>;
  readonly restored: RestoredActivity;
  readonly replays: number;
  readonly replayedThrough: number | undefined;
  readonly responding: boolean | undefined;
  readonly answered: boolean;
  readonly unavailable: boolean;
  readonly history: AgentHistory;
}

const NOTHING_HEARD: Heard = {
  answered: false,
  conversation: EMPTY_CONVERSATION,
  conversationId: undefined,
  history: EMPTY_HISTORY,
  replayedIds: new Set<string>(),
  replayedThrough: undefined,
  replays: 0,
  responding: undefined,
  restored: { plan: undefined, subagents: undefined },
  unavailable: false,
};

function restoredBy(
  frame: AgentStreamFrame | undefined,
  { conversation: before, replayedThrough, replays, restored }: Heard,
  now: AgentConversation
): RestoredActivity {
  if (frame?.kind !== "plan" && frame?.kind !== "subagents") return restored;
  const { kind } = frame;
  const kept =
    frame.kept === true || (replayedThrough !== undefined && frame.seq <= replayedThrough);
  const ignored = now[kind] === before[kind];
  if ((!kept || ignored) && restored[kind]?.replay === replays) return restored;
  const { plan, subagents } = kept || replayedThrough === undefined ? now : before;
  return kind === "plan"
    ? { ...restored, plan: { replay: replays, state: plan } }
    : { ...restored, subagents: { replay: replays, state: subagents } };
}

function streamStatus(heard: Heard, connection: LiveSocketConnection): AgentStreamStatus {
  if (heard.unavailable) return "unavailable";
  if (connection === "reconnecting") return "reconnecting";
  if (heard.responding === false) return "not-answering";
  if (heard.answered) return "live";
  return "connecting";
}

export function agentHistoryRefused(error: unknown): boolean {
  return (
    error instanceof ApiError &&
    error.status !== 400 &&
    isReadRefusal(error) &&
    !isAgentHistoryNoAnswer(error) &&
    !isNotOfferedYet(error)
  );
}

function readHistoryCursor(value: unknown): string | null | undefined {
  return value === null || (typeof value === "string" && value !== "") ? value : undefined;
}

export interface HistoryPageFrames {
  readonly earlier: string | null | undefined;
  readonly frames: readonly unknown[];
}

export interface HistoryPageAnswer {
  readonly earlier?: string | null | undefined;
  readonly frames: readonly unknown[];
  readonly kind: string;
  readonly session_id: string;
  readonly v: number;
}

export function readHistoryPage(
  page: HistoryPageAnswer | undefined,
  sessionID: string
): HistoryPageFrames {
  if (
    page?.v !== AGENT_STREAM_PROTOCOL ||
    page.kind !== "history" ||
    page.session_id !== sessionID ||
    !Array.isArray(page.frames)
  ) {
    throw new Error("Invalid agent history page");
  }
  return { earlier: readHistoryCursor(page.earlier), frames: page.frames };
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

function isSequence(value: unknown): value is number {
  return typeof value === "number" && Number.isSafeInteger(value) && value > 0;
}

function readReplayNotice(value: unknown): number | undefined {
  if (typeof value !== "object" || value === null) return undefined;
  const frame = value as AgentStreamReplayNeededFrame;
  return frame.v === AGENT_STREAM_PROTOCOL &&
    frame.kind === "replay-needed" &&
    isSequence(frame.seq)
    ? frame.seq
    : undefined;
}

export function useAgentStream(sessionID: string): AgentStreamState {
  const queryClient = useQueryClient();
  const live = liveSocketFor(queryClient);
  const scope = useMemo(
    () => ({ live, sessionID, historyKey: agentHistoryKey(sessionID) }),
    [live, sessionID]
  );
  const historyRefused = useReadState(scope.historyKey).kind === "refused";
  const connection = useSyncExternalStore(live.onState, () => live.state().state);
  const [snapshot, setSnapshot] = useState<{ scope: typeof scope; heard: Heard }>();
  const heard = snapshot?.scope === scope ? snapshot.heard : NOTHING_HEARD;
  const { history } = heard;
  const active = useRef<{
    scope: typeof scope;
    request: AbortController | undefined;
    revision: number;
    picturesRestarted: boolean;
    picturesStuck: Set<string>;
    replayedSinceRestart: boolean;
    resubscribe: () => void;
    restart: () => void;
  }>(null);
  const pressPrepend = useRef<(() => void) | undefined>(undefined);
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
    const timing = trackLiveDisplay(scope.sessionID);
    const stopRead = () => {
      current.revision += 1;
      current.request?.abort();
      current.request = undefined;
    };
    const beginReplayRead = () => beginReadAttempt(queryClient, scope.historyKey);
    let replayRead = beginReplayRead();
    let activeChain: AgentStreamConversationFrame | undefined;
    let handledUnwatchedThrough = 0;
    const observeConversation = (next: AgentStreamConversationFrame): boolean => {
      const replaced =
        activeChain === undefined ? next.changed === true : next.id !== activeChain.id;
      activeChain = next;
      if (replaced) handledUnwatchedThrough = next.seq;
      return replaced;
    };
    const pauseForReplay = (responding: boolean, newSubscription = false) => {
      stopRead();
      update((previous) => {
        const history = pauseHistory(previous, newSubscription);
        if (
          previous.answered &&
          previous.responding === responding &&
          history === previous.history
        ) {
          return previous;
        }
        return { ...previous, answered: true, history, responding };
      });
    };
    const pauseAsNewSubscription = () => {
      stopRead();
      update((previous) => {
        const history = pauseHistory(previous, true);
        return history === previous.history ? previous : { ...previous, history };
      });
    };
    const subscribe = () =>
      scope.live.subscribeAgent(scope.sessionID, {
        onResponder: ({ responding }) => pauseForReplay(responding),
        onEnded: () => {
          replayRead = beginReplayRead();
          pauseAsNewSubscription();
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
          if (next !== undefined && activeChain !== undefined && next.seq < activeChain.seq) {
            return;
          }
          const matchesSession =
            "v" in replay &&
            replay.v === AGENT_STREAM_PROTOCOL &&
            "session_id" in replay &&
            replay.session_id === scope.sessionID;
          if (matchesSession && !replayRead.accept()) return;
          const observeReplay = timing?.beginReplay();
          const replayedIds = new Set<string>();
          for (const value of frames) {
            const frame = readRenderableFrame(value);
            if (frame === undefined) continue;
            observeReplay?.(frame);
            if (frame.kind === "message") replayedIds.add(frame.message.id);
          }
          const boundary = next !== undefined && observeConversation(next) ? next.seq : undefined;
          const conversationId = activeChain?.id;
          let freshRecovery = false;
          if (
            "unwatchedThrough" in replay &&
            matchesSession &&
            isSequence(replay.unwatchedThrough)
          ) {
            freshRecovery = replay.unwatchedThrough > handledUnwatchedThrough;
            handledUnwatchedThrough = Math.max(handledUnwatchedThrough, replay.unwatchedThrough);
          }
          const earlier = readHistoryCursor("earlier" in replay ? replay.earlier : undefined);
          const replayedThrough =
            "seq" in replay && isSequence(replay.seq) ? replay.seq : undefined;
          if (current.picturesRestarted) current.replayedSinceRestart = true;
          stopRead();
          update((previous) => {
            const replays = previous.replays + 1;
            const retained = freshRecovery
              ? { ...previous, history: pauseHistory(previous, true) }
              : previous;
            const rebuilt = acceptHistoryReplay(
              retained,
              frames,
              earlier,
              replays,
              previous.responding,
              boundary
            );
            return {
              ...previous,
              answered: true,
              ...rebuilt,
              conversationId,
              replayedIds,
              replayedThrough,
              replays,
            };
          });
        },
        onFrame: (frame, receivedAt, roundTrip) => {
          const through = readReplayNotice(frame);
          if (through !== undefined) {
            if (through <= handledUnwatchedThrough) return;
            handledUnwatchedThrough = through;
            pauseForReplay(true, true);
            current.resubscribe();
            return;
          }
          const next = readConversation(frame);
          const afterSeq = activeChain?.seq;
          if (next !== undefined) {
            if (afterSeq !== undefined && next.seq <= afterSeq) return;
            if (observeConversation(next)) {
              stopRead();
              update((previous) => ({
                ...previous,
                answered: true,
                conversation: resetStreamedTurns(previous.conversation, next.seq),
                conversationId: next.id,
                history: { ...EMPTY_HISTORY, beforeReplay: EMPTY_CONVERSATION.messages },
                responding: true,
              }));
              current.resubscribe();
              return;
            }
          }
          const renderable = liveFrame(frame, afterSeq);
          if (renderable !== undefined) timing?.observe(renderable, receivedAt, roundTrip);
          update((previous) => {
            const conversation =
              renderable === undefined
                ? previous.conversation
                : applyRenderableFrame(previous.conversation, renderable);
            const restored = restoredBy(renderable, previous, conversation);
            if (
              previous.answered &&
              previous.responding === true &&
              restored === previous.restored &&
              conversation === previous.conversation
            ) {
              return previous;
            }
            const history =
              conversation.messages === previous.conversation.messages
                ? previous.history
                : anchorPendingGap(previous.history, conversation);
            return {
              ...previous,
              answered: true,
              conversation,
              history,
              responding: true,
              restored,
            };
          });
        },
        onUnavailable: (code, message) => {
          timing?.cancelDraws();
          stopRead();
          if (code === "OAUTH_SCOPE_REQUIRED") {
            replayRead.refuse(new ApiError(403, { code, error: message }));
          }
          update((previous) =>
            previous.unavailable
              ? previous
              : { ...previous, history: pauseHistory(previous), unavailable: true }
          );
        },
      });
    let unsubscribe: () => void;
    const current = {
      picturesRestarted: false,
      picturesStuck: new Set<string>(),
      replayedSinceRestart: false,
      request: undefined as AbortController | undefined,
      resubscribe: () => {
        unsubscribe();
        replayRead = beginReplayRead();
        unsubscribe = subscribe();
      },
      restart: () => {
        pauseAsNewSubscription();
        current.resubscribe();
      },
      revision: 0,
      scope,
    };
    active.current = current;
    unsubscribe = subscribe();
    const off = scope.live.onState(({ state }) => {
      if (state === "open") replayRead = beginReplayRead();
      if (state !== "reconnecting") return;
      stopRead();
      update((previous) => {
        const history = pauseHistory(previous, true);
        if (previous.conversation.turn === undefined) {
          return history === previous.history ? previous : { ...previous, history };
        }
        const { turn: _oldTurn, ...conversation } = previous.conversation;
        return { ...previous, conversation, history };
      });
    });
    return () => {
      stopRead();
      active.current = null;
      off();
      unsubscribe();
      timing?.cancelDraws();
    };
  }, [queryClient, scope, update]);

  const { replays } = heard;
  const probeReplay =
    connection === "open" && !heard.unavailable && history.top.kind === "probe" ? replays : null;
  useEffect(() => {
    const current = active.current;
    if (probeReplay === null || current?.scope !== scope || current.request !== undefined) return;
    const request = new AbortController();
    current.request = request;
    const attempt = beginReadAttempt(queryClient, scope.historyKey);
    const reportSupport = (supported: boolean | undefined) => {
      if (current.request !== request) return;
      current.request = undefined;
      update((previous) => {
        const history = finishHistoryProbe(previous.history, supported);
        return history === previous.history ? previous : { ...previous, history };
      });
    };
    void api
      .getAgentStreamHistory(scope.sessionID, AGENT_STREAM_HISTORY_PROBE, request.signal)
      .then((page) => {
        if (current.request !== request) return;
        if (page.supported === false) {
          reportSupport(false);
          return;
        }
        readHistoryPage(page, scope.sessionID);
        reportSupport(attempt.accept() ? true : undefined);
      })
      .catch((error: unknown) => {
        if (current.request !== request) return;
        if (agentHistoryRefused(error)) attempt.refuse(error);
        reportSupport(isAgentHistoryNoAnswer(error) ? false : undefined);
      });
  }, [probeReplay, queryClient, scope, update]);

  const status = streamStatus(heard, connection);
  const canLoad = connection === "open" && status === "live" && history.beforeReplay === undefined;
  const readPage = useCallback(
    async (read: HistoryPageRead, beforePrepend?: () => void, press?: HistoryPress) => {
      const current = active.current;
      if (!canLoad || current?.scope !== scope || current.request !== undefined) return;
      const request = new AbortController();
      current.request = request;
      const attempt = beginReadAttempt(queryClient, scope.historyKey);
      current.revision += 1;
      const begun = beginHistoryPage(history, read, press);
      update((previous) => ({
        ...previous,
        history: beginHistoryPage(previous.history, read, press),
      }));
      try {
        const answer = await api.getAgentStreamHistory(
          scope.sessionID,
          read.cursor.before,
          request.signal
        );
        if (current.request !== request) return;
        const page = readHistoryPage(answer, scope.sessionID);
        if (!attempt.accept()) throw new Error("Agent history was refused during this read");
        const { earlier } = page;
        beforePrepend?.();
        update((previous) => ({
          ...previous,
          ...acceptHistoryPage(previous, read, page.frames, earlier, previous.replays),
        }));
        if (pageNeedsReplay(begun, read, earlier)) current.restart();
      } catch (error) {
        if (current.request !== request) return;
        if (agentHistoryRefused(error)) attempt.refuse(error);
        const failure = rejectHistoryPage(history, read, isAgentHistoryNoAnswer(error), replays);
        update((previous) => ({
          ...previous,
          history: anchorPendingGap(failure.history, previous.conversation),
        }));
        if (failure.resubscribe) current.restart();
      } finally {
        if (current.request === request) current.request = undefined;
      }
    },
    [canLoad, history, queryClient, replays, scope, update]
  );

  const loadGap = useCallback(
    (gap: PageableGap, press?: HistoryPress) =>
      readPage({ cursor: gap, kind: "gap" }, undefined, press),
    [readPage]
  );
  const due = useMemo(() => (canLoad ? dueTopRead(history) : undefined), [canLoad, history]);
  const { top } = history;
  const held = top.kind === "loading" || history.loadingGap !== undefined || due !== undefined;
  const disabled = !canLoad || top.kind === "probe" || held;
  const automatic = disabled
    ? undefined
    : history.gaps.find((gap) => gap.kind === "gap" && !gap.error);
  useEffect(() => {
    const current = active.current;
    if (automatic?.kind !== "gap" || current?.scope !== scope || current.request !== undefined) {
      return;
    }
    const revision = current.revision;
    let cancelled = false;
    queueMicrotask(() => {
      if (!cancelled && current.revision === revision) void loadGap(automatic);
    });
    return () => {
      cancelled = true;
    };
  }, [automatic, loadGap, scope]);

  useEffect(() => {
    const current = active.current;
    if (due === undefined || current?.scope !== scope || current.request !== undefined) return;
    const revision = current.revision;
    let cancelled = false;
    queueMicrotask(() => {
      if (!cancelled && current.revision === revision) void readPage(due, pressPrepend.current);
    });
    return () => {
      cancelled = true;
    };
  }, [due, readPage, scope]);

  const gaps = useMemo<readonly GapControl[]>(() => {
    const controls: GapControl[] = [];
    for (const gap of history.gaps) {
      const beforeMessageId = gap.newer.id;
      controls.push(
        gap.kind !== "gap"
          ? { beforeMessageId, kind: gap.kind }
          : {
              beforeMessageId,
              disabled,
              error: gap.error,
              held,
              kind: "gap",
              loading: historyReadOut(history, { cursor: gap, kind: "gap" }),
              load: () => loadGap(gap, "line"),
            }
      );
    }
    return controls;
  }, [disabled, held, history, loadGap]);
  const target = historyTopControl(history, heard.conversation.messages.length > 0);
  const control: AgentHistoryView["control"] =
    target?.kind === "page"
      ? {
          disabled,
          error: target.error,
          held,
          kind: "page",
          loading: due !== undefined || historyReadOut(history, target.read),
          load: (beforePrepend) => {
            pressPrepend.current = beforePrepend;
            return readPage(target.read, beforePrepend, "top");
          },
        }
      : target?.kind === "waiting" && replays > 0
        ? { kind: "checking" }
        : target;
  const { historyMessages } = heard.conversation;
  const { replayedIds: lastReplay } = heard;
  const replayedIds = useMemo(
    () =>
      historyMessages === undefined || historyMessages.size === 0
        ? lastReplay
        : new Set([...lastReplay, ...historyMessages]),
    [historyMessages, lastReplay]
  );
  const pictureReports = useMemo<PictureReadReports>(
    () => ({
      refused: (picture) => {
        const current = active.current;
        if (current?.scope !== scope || current.picturesRestarted) return;
        if (current.picturesStuck.has(picture)) return;
        current.picturesStuck.add(picture);
        current.picturesRestarted = true;
        current.replayedSinceRestart = false;
        current.restart();
      },
      shown: (picture) => {
        const current = active.current;
        if (current?.scope !== scope || !current.replayedSinceRestart) return;
        current.picturesStuck.delete(picture);
        current.picturesRestarted = false;
      },
    }),
    [scope]
  );
  return {
    conversation: historyRefused ? EMPTY_CONVERSATION : heard.conversation,
    hasReplayOrCommands:
      !historyRefused && (replays > 0 || heard.conversation.commands !== undefined),
    historyRefused,
    history: historyRefused
      ? { control: undefined, gaps: [], pages: 0 }
      : { control, gaps, pages: history.pages },
    pictureReports,
    replayedIds,
    replays,
    responding: heard.responding,
    restored: heard.restored,
    rowsSince:
      !historyRefused && status === "live"
        ? rowsSince(history, heard.conversation.messages, heard.conversationId, sessionID)
        : undefined,
    status,
  };
}
