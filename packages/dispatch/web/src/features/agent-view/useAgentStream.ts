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

import { api, canReadAgain, isAgentHistoryNoAnswer } from "../../api/client";
import { type LiveSocketConnection, liveSocketFor } from "../../api/live-socket";
import {
  backgroundRead,
  claimedRead,
  readContext,
  readingAs,
  waitForStart,
} from "../../api/read-purpose";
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
  isLauncherLog,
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
      refused?: boolean;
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
  readonly rowsSince: number | undefined;
  readonly fromLauncherLog: boolean;
  readonly pictureReports: PictureReadReports;
}

interface Heard {
  readonly conversation: AgentConversation;
  readonly conversationId: string | undefined;
  readonly replayedIds: ReadonlySet<string>;
  readonly restored: RestoredActivity;
  readonly replays: number;
  readonly replayedThrough: number | undefined;
  readonly responding: boolean | undefined;
  readonly answered: boolean;
  readonly refused: boolean;
  readonly history: AgentHistory;
}

const NOTHING_HEARD: Heard = {
  answered: false,
  conversation: EMPTY_CONVERSATION,
  conversationId: undefined,
  history: EMPTY_HISTORY,
  replayedIds: new Set<string>(),
  refused: false,
  replayedThrough: undefined,
  replays: 0,
  responding: undefined,
  restored: { plan: undefined, subagents: undefined },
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
  if (heard.refused) return "unavailable";
  if (connection === "reconnecting") return "reconnecting";
  if (heard.responding === false) return "not-answering";
  if (heard.answered) return "live";
  return "connecting";
}

function readHistoryCursor(value: unknown): string | null | undefined {
  return value === null || (typeof value === "string" && value !== "") ? value : undefined;
}

export interface HistoryPageFrames {
  readonly earlier: string | null | undefined;
  readonly frames: readonly unknown[];
  readonly supported?: boolean | undefined;
}

export interface HistoryPageAnswer {
  readonly earlier?: string | null | undefined;
  readonly frames: readonly unknown[];
  readonly kind: string;
  readonly session_id: string;
  readonly supported?: boolean | undefined;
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
  const { frames, supported } = page;
  return { earlier: readHistoryCursor(page.earlier), frames, supported };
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
  const scope = useMemo(() => ({ live, sessionID }), [live, sessionID]);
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
    restart: (asked: boolean) => void;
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
    const pauseAsNewSubscription = (asked = false) => {
      stopRead();
      update((previous) => {
        const paused = pauseHistory(previous, true);
        const history: AgentHistory = asked ? { ...paused, replayAsked: true } : paused;
        return history === previous.history ? previous : { ...previous, history };
      });
    };
    const subscribe = () =>
      scope.live.subscribeAgent(scope.sessionID, {
        onResponder: ({ responding }) => pauseForReplay(responding),
        onEnded: () => pauseAsNewSubscription(),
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
          const earlier = readHistoryCursor("earlier" in replay ? replay.earlier : undefined);
          const replayedThrough =
            "seq" in replay && isSequence(replay.seq) ? replay.seq : undefined;
          // A session still reading its transcript replays nothing and names no place in it.
          // One with no turns names its place.
          if (
            frames.length === 0 &&
            next === undefined &&
            earlier === undefined &&
            replayedThrough === undefined
          ) {
            return;
          }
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
            "v" in replay &&
            replay.v === AGENT_STREAM_PROTOCOL &&
            "session_id" in replay &&
            replay.session_id === scope.sessionID &&
            isSequence(replay.unwatchedThrough)
          ) {
            freshRecovery = replay.unwatchedThrough > handledUnwatchedThrough;
            handledUnwatchedThrough = Math.max(handledUnwatchedThrough, replay.unwatchedThrough);
          }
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
        onUnavailable: () => {
          timing?.cancelDraws();
          stopRead();
          update((previous) =>
            previous.refused
              ? previous
              : { ...previous, history: pauseHistory(previous), refused: true }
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
        unsubscribe = subscribe();
      },
      restart: (asked: boolean) => {
        pauseAsNewSubscription(asked);
        current.resubscribe();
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
  }, [scope, update]);

  const { replays } = heard;
  const probeReplay =
    connection === "open" && !heard.refused && history.top.kind === "probe" ? replays : null;
  useEffect(() => {
    const current = active.current;
    if (probeReplay === null || current?.scope !== scope || current.request !== undefined) return;
    const request = new AbortController();
    current.request = request;
    const reportSupport = (supported: boolean | undefined) => {
      if (current.request !== request) return;
      current.request = undefined;
      update((previous) => {
        const history = finishHistoryProbe(previous.history, supported);
        return history === previous.history ? previous : { ...previous, history };
      });
    };
    void readingAs(probeReplay > 1 ? backgroundRead() : readContext(), () =>
      api.getAgentStreamHistory(scope.sessionID, AGENT_STREAM_HISTORY_PROBE, request.signal)
    ).then(
      (page) => reportSupport(page.supported !== false),
      (error: unknown) => reportSupport(isAgentHistoryNoAnswer(error) ? false : undefined)
    );
  }, [probeReplay, scope, update]);

  const status = streamStatus(heard, connection);
  const canLoad = connection === "open" && status === "live" && history.beforeReplay === undefined;
  const readPage = useCallback(
    async (read: HistoryPageRead, beforePrepend?: () => void, press?: HistoryPress) => {
      const current = active.current;
      if (!canLoad || current?.scope !== scope || current.request !== undefined) return;
      const request = new AbortController();
      current.request = request;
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
        const { earlier, supported } = page;
        beforePrepend?.();
        update((previous) => ({
          ...previous,
          ...acceptHistoryPage(previous, read, page.frames, earlier, previous.replays, supported),
        }));
        if (pageNeedsReplay(begun, read, earlier)) current.restart(true);
      } catch (error) {
        if (current.request !== request) return;
        const noAnswer = isAgentHistoryNoAnswer(error);
        const failed = canReadAgain(error) || "refused";
        const failure = rejectHistoryPage(history, read, noAnswer, replays, failed);
        update((previous) => ({
          ...previous,
          history: anchorPendingGap(failure.history, previous.conversation),
        }));
        if (failure.resubscribe) current.restart(true);
      } finally {
        if (current.request === request) current.request = undefined;
      }
    },
    [canLoad, history, replays, scope, update]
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
  const pressed =
    history.run?.pressed === true &&
    automatic?.kind === "gap" &&
    history.run.next === automatic.before;
  useEffect(() => {
    const current = active.current;
    if (automatic?.kind !== "gap" || current?.scope !== scope || current.request !== undefined) {
      return;
    }
    const revision = current.revision;
    const wait = new AbortController();
    const start = pressed ? undefined : waitForStart(backgroundRead(), wait.signal);
    void Promise.resolve(start).then(
      () => {
        if (wait.signal.aborted || current.revision !== revision) return;
        if (pressed) void loadGap(automatic);
        else void readingAs(claimedRead(1), () => loadGap(automatic));
      },
      () => undefined
    );
    return () => wait.abort();
  }, [automatic, loadGap, pressed, scope]);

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
              error: gap.error !== false,
              held,
              kind: "gap",
              loading: historyReadOut(history, { cursor: gap, kind: "gap" }),
              load: () => loadGap(gap, "line"),
              refused: gap.error === "refused",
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
        current.restart(false);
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
    conversation: heard.conversation,
    fromLauncherLog: isLauncherLog(heard.conversationId),
    hasReplayOrCommands: replays > 0 || heard.conversation.commands !== undefined,
    history: {
      control,
      gaps,
      pages: history.pages,
    },
    pictureReports,
    replayedIds,
    replays,
    responding: heard.responding,
    restored: heard.restored,
    rowsSince:
      status === "live"
        ? rowsSince(history, heard.conversation.messages, heard.conversationId, sessionID)
        : undefined,
    status,
  };
}
