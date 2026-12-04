import type { AgentStreamMessage } from "@legion/contracts";

import {
  type AgentConversation,
  compareMessages,
  isRenderableFrame,
  mergeHistory,
  mergeReplay,
  resetStreamedTurns,
} from "./conversation";

interface GapBounds {
  readonly older: AgentStreamMessage;
  readonly newer: AgentStreamMessage;
}

export interface PageableGap extends GapBounds {
  readonly kind: "gap";
  readonly before: string;
  readonly error: boolean;
  /** The replay that started this walk, distinct from the next page in it. */
  readonly replayBefore: string;
}

type HistoryGap = PageableGap | (GapBounds & { readonly kind: "unavailable" });

interface PendingGap {
  readonly older: AgentStreamMessage;
  readonly before: string | undefined;
  /** An update of a retained turn is not the first turn after the gap. */
  readonly keptIds: ReadonlySet<string>;
}

type UnpagedTop = "unknown" | "unsupported" | "refreshing";

interface TopCursor {
  readonly before: string;
  readonly replay: number;
}

type TopPage = TopCursor & { readonly kind: "page" };
type PageableTop = TopPage | (TopCursor & { readonly kind: "error" });

type HistoryTop =
  | { readonly kind: UnpagedTop | "start" }
  | { readonly kind: "probe"; readonly previous: UnpagedTop }
  | { readonly kind: "loading"; readonly page: TopPage }
  | PageableTop;

export interface AgentHistory {
  /** The turns held when a replay was requested, or undefined when not waiting for one. */
  readonly beforeReplay: readonly AgentStreamMessage[] | undefined;
  readonly gaps: readonly HistoryGap[];
  readonly loadingGap: PageableGap | undefined;
  readonly pages: number;
  /** An empty replay can leave a gap before the next new streamed turn. */
  readonly pendingGap: PendingGap | undefined;
  /** The latest replay's top cursor, which can replace a cursor the host has stopped answering. */
  readonly replayEarlier: string | null | undefined;
  readonly top: HistoryTop;
}

interface HistoryTranscript {
  readonly conversation: AgentConversation;
  readonly history: AgentHistory;
}

export const EMPTY_HISTORY: AgentHistory = {
  beforeReplay: undefined,
  gaps: [],
  loadingGap: undefined,
  pages: 0,
  pendingGap: undefined,
  replayEarlier: undefined,
  top: { kind: "unknown" },
};

export function pauseHistory({ conversation, history }: HistoryTranscript): AgentHistory {
  const { top } = history;
  if (
    history.beforeReplay !== undefined &&
    top.kind !== "loading" &&
    top.kind !== "probe" &&
    history.loadingGap === undefined
  ) {
    return history;
  }
  return {
    ...history,
    beforeReplay: history.beforeReplay ?? conversation.messages,
    loadingGap: undefined,
    top: top.kind === "loading" ? top.page : top.kind === "probe" ? { kind: top.previous } : top,
  };
}

interface ReplayCoverage {
  readonly first: AgentStreamMessage;
  readonly last: AgentStreamMessage;
  readonly ids: ReadonlySet<string>;
}

function messageCoverage(frames: readonly unknown[]): ReplayCoverage | undefined {
  let first: AgentStreamMessage | undefined;
  let last: AgentStreamMessage | undefined;
  const ids = new Set<string>();
  for (const frame of frames) {
    if (!isRenderableFrame(frame) || frame.kind !== "message" || frame.seq <= 0) continue;
    const { message } = frame;
    if (first === undefined || compareMessages(message, first) < 0) first = message;
    if (last === undefined || compareMessages(message, last) > 0) last = message;
    ids.add(message.id);
  }
  return first === undefined || last === undefined ? undefined : { first, last, ids };
}

function gapBetween(
  older: AgentStreamMessage,
  newer: AgentStreamMessage,
  before: string | null | undefined
): HistoryGap {
  return typeof before === "string"
    ? { before, error: false, kind: "gap", newer, older, replayBefore: before }
    : { kind: "unavailable", newer, older };
}

/** The replay can give a retained turn a different position. Its ID still proves overlap. */
function reachesOlder(coverage: ReplayCoverage, older: AgentStreamMessage): boolean {
  return coverage.ids.has(older.id) || compareMessages(coverage.first, older) <= 0;
}

function reachesNewer(coverage: ReplayCoverage, newer: AgentStreamMessage): boolean {
  return coverage.ids.has(newer.id) || compareMessages(coverage.last, newer) >= 0;
}

/** Only a turn received on the stream, not one fetched by an earlier page, anchors this gap. */
export function anchorPendingGap(
  history: AgentHistory,
  { applied, messages }: AgentConversation
): AgentHistory {
  const { pendingGap } = history;
  if (pendingGap === undefined) return history;
  const { before, keptIds, older } = pendingGap;
  const newer = messages.find(
    (message) =>
      !keptIds.has(message.id) &&
      compareMessages(message, older) > 0 &&
      Object.hasOwn(applied, `m:${message.id}`)
  );
  if (newer === undefined) return history;
  return {
    ...history,
    gaps: [...history.gaps, gapBetween(older, newer, before)],
    pendingGap: undefined,
  };
}

function gapAfterReplay(
  gap: HistoryGap,
  coverage: ReplayCoverage,
  before: string | null | undefined
): HistoryGap | undefined {
  const { first, ids } = coverage;
  const { older, newer } = gap;
  if (!reachesNewer(coverage, newer)) return gap;
  const startsAfter = !ids.has(newer.id) && compareMessages(first, newer) > 0;
  if (!startsAfter && reachesOlder(coverage, older)) return undefined;
  if (gap.kind === "unavailable") {
    return startsAfter ? gap : gapBetween(older, first, before);
  }
  // A fresh cursor can restart a failed walk even if the new tail starts after the gap.
  // Neither a cursorless replay nor the same replay overwrites a cursor further back.
  return typeof before === "string" && before !== gap.replayBefore && (!startsAfter || gap.error)
    ? { ...gap, before, error: false, newer: startsAfter ? newer : first, replayBefore: before }
    : gap;
}

function topAfterReplay(
  top: HistoryTop,
  earlier: AgentHistory["replayEarlier"],
  shouldProbe: boolean,
  replay: number
): HistoryTop {
  if (top.kind === "loading") return top.page;
  if (top.kind === "page" || top.kind === "error" || top.kind === "start") return top;
  const previous = top.kind === "probe" ? top.previous : top.kind;
  if (earlier === null) return { kind: "start" };
  if (typeof earlier === "string") {
    return { before: earlier, kind: previous === "refreshing" ? "error" : "page", replay };
  }
  return shouldProbe ? { kind: "probe", previous } : { kind: previous };
}

export function acceptHistoryReplay(
  previous: HistoryTranscript,
  frames: readonly unknown[],
  earlier: AgentHistory["replayEarlier"],
  replay: number,
  responding: boolean | undefined,
  boundary: number | undefined
): HistoryTranscript {
  const history =
    boundary === undefined
      ? anchorPendingGap(previous.history, previous.conversation)
      : EMPTY_HISTORY;
  const kept = history.beforeReplay ?? previous.conversation.messages;
  let { gaps, pendingGap } = history;
  // A cursorless first subscription is not a rebuild. Explicit start is not a truncated tail.
  const rebuilt = history.beforeReplay !== undefined || replay > 1;
  const older =
    pendingGap?.older ??
    (boundary === undefined && (rebuilt || typeof earlier === "string") ? kept.at(-1) : undefined);
  const coverage = older !== undefined || gaps.length > 0 ? messageCoverage(frames) : undefined;
  if (coverage !== undefined && gaps.length > 0) {
    gaps = gaps.flatMap((gap) => gapAfterReplay(gap, coverage, earlier) ?? []);
  }
  let inline = false;
  if (earlier === null) {
    pendingGap = undefined;
  } else if (older !== undefined) {
    const covered =
      coverage !== undefined &&
      (reachesOlder(coverage, older) ||
        kept.some(({ id }) => coverage.ids.has(id) && (pendingGap?.keptIds.has(id) ?? true)));
    if (covered) {
      // A replay entirely before the retained turn cannot resolve an already pending gap.
      if (pendingGap !== undefined && reachesNewer(coverage, older)) pendingGap = undefined;
    } else {
      inline = true;
      if (gaps.at(-1)?.older.id === older.id) {
        pendingGap = undefined;
      } else if (coverage !== undefined) {
        gaps = [...gaps, gapBetween(older, coverage.first, earlier ?? pendingGap?.before)];
        pendingGap = undefined;
      } else if (pendingGap === undefined) {
        pendingGap = { before: earlier, keptIds: new Set(kept.map(({ id }) => id)), older };
      } else if (typeof earlier === "string" && earlier !== pendingGap.before) {
        pendingGap = { ...pendingGap, before: earlier };
      }
    }
  }
  // An inline cursor cannot replace the cursor at the top of the transcript.
  const replayEarlier =
    inline || gaps.some((gap) => gap.kind === "gap" && gap.replayBefore === earlier)
      ? undefined
      : earlier;
  // Start in an empty view does not prove that a later tail starts there.
  const top = kept.length === 0 && history.top.kind === "start" ? EMPTY_HISTORY.top : history.top;
  return {
    conversation: mergeReplay(
      boundary === undefined
        ? previous.conversation
        : resetStreamedTurns(previous.conversation, boundary),
      frames
    ),
    history: anchorPendingGap(
      {
        ...history,
        beforeReplay: undefined,
        gaps,
        loadingGap: undefined,
        pendingGap,
        replayEarlier,
        top: topAfterReplay(
          top,
          replayEarlier,
          responding !== false && earlier === undefined,
          replay
        ),
      },
      previous.conversation
    ),
  };
}

export function finishHistoryProbe(
  history: AgentHistory,
  supported: boolean | undefined
): AgentHistory {
  const { top } = history;
  if (top.kind !== "probe") return history;
  let kind = top.previous;
  if (supported === false) kind = "unsupported";
  if (supported === true && kind === "unsupported") kind = "unknown";
  return { ...history, top: { kind } };
}

export type HistoryPageRead =
  | { readonly kind: "top"; readonly cursor: PageableTop }
  | { readonly kind: "gap"; readonly cursor: PageableGap };

export function beginHistoryPage(history: AgentHistory, read: HistoryPageRead): AgentHistory {
  return read.kind === "top"
    ? {
        ...history,
        top: {
          kind: "loading",
          page: read.cursor.kind === "error" ? { ...read.cursor, kind: "page" } : read.cursor,
        },
      }
    : { ...history, loadingGap: read.cursor };
}

function fillGap(
  gaps: readonly HistoryGap[],
  gap: PageableGap,
  frames: readonly unknown[],
  earlier: string | null | undefined
): readonly HistoryGap[] {
  const coverage = messageCoverage(frames);
  const first = coverage?.first;
  const reached = coverage !== undefined && reachesOlder(coverage, gap.older);
  const more = typeof earlier === "string" && earlier !== gap.before;
  return gaps.flatMap((candidate) => {
    if (candidate !== gap) return [candidate];
    if (reached) return [];
    return [
      {
        ...gap,
        before: more ? earlier : gap.before,
        error: !more,
        newer: first !== undefined && compareMessages(first, gap.newer) <= 0 ? first : gap.newer,
      },
    ];
  });
}

export function acceptHistoryPage(
  { conversation, history }: HistoryTranscript,
  read: HistoryPageRead,
  frames: readonly unknown[],
  earlier: string | null | undefined,
  replay: number
): HistoryTranscript {
  const pages = history.pages + 1;
  const merged = mergeHistory(conversation, frames);
  if (read.kind === "gap") {
    return {
      conversation: merged,
      history: {
        ...history,
        gaps: fillGap(history.gaps, read.cursor, frames, earlier),
        loadingGap: undefined,
        pages,
      },
    };
  }
  const top: HistoryTop =
    typeof earlier === "string" ? { before: earlier, kind: "page", replay } : { kind: "start" };
  return {
    conversation: merged,
    history: { ...history, pages, top },
  };
}

/** Failure uses the state at the start of the read, before the loading state. */
export function rejectHistoryPage(
  history: AgentHistory,
  read: HistoryPageRead,
  noAnswer: boolean,
  replay: number
): { history: AgentHistory; resubscribe: boolean } {
  if (read.kind === "gap") {
    return {
      history: {
        ...history,
        gaps: history.gaps.map((gap) => (gap === read.cursor ? { ...gap, error: true } : gap)),
      },
      resubscribe: read.cursor.error && noAnswer,
    };
  }
  const { before, replay: cursorReplay } = read.cursor;
  const fresh =
    noAnswer && replay > cursorReplay && history.replayEarlier !== before
      ? history.replayEarlier
      : undefined;
  const resubscribe =
    noAnswer &&
    fresh === undefined &&
    history.gaps.length === 0 &&
    history.pendingGap === undefined;
  const top: HistoryTop =
    fresh === null
      ? { kind: "start" }
      : resubscribe
        ? { kind: "refreshing" }
        : { before: fresh ?? before, kind: "error", replay };
  return { history: { ...history, top }, resubscribe };
}
