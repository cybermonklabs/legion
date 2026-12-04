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

type AnchoredGap = PageableGap | (GapBounds & { readonly kind: "unavailable" });
type HistoryGap =
  | AnchoredGap
  | {
      readonly kind: "unavailable";
      readonly older: AgentStreamMessage;
      readonly newer: undefined;
      /** An update of a retained turn is not the first turn after the gap. */
      readonly keptIds: ReadonlySet<string>;
    };
type UnpagedTop = "unknown" | "unsupported" | "refreshing";

interface PageableTop {
  readonly kind: "page" | "error";
  readonly before: string;
  readonly replay: number;
}

type HistoryTop =
  | { readonly kind: UnpagedTop | "start" }
  | { readonly kind: "probe"; readonly previous: UnpagedTop }
  | { readonly kind: "loading"; readonly page: PageableTop }
  | PageableTop;

export interface AgentHistory {
  /** The turns held when a replay was requested, or undefined when not waiting for one. */
  readonly beforeReplay: readonly AgentStreamMessage[] | undefined;
  readonly gaps: readonly HistoryGap[];
  readonly loadingGap: PageableGap | undefined;
  readonly pages: number;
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

/** An empty replay has no newer boundary until there is a new turn to mark. */
export function gapNewerTurn(
  gap: HistoryGap,
  messages: readonly AgentStreamMessage[]
): AgentStreamMessage | undefined {
  if (gap.newer !== undefined) return gap.newer;
  return messages.find(
    (message) => !gap.keptIds.has(message.id) && !reachesTurn(message, gap.older)
  );
}

function gapBetween(
  older: AgentStreamMessage,
  newer: AgentStreamMessage,
  before: string | null | undefined
): AnchoredGap {
  return typeof before === "string"
    ? { before, error: false, kind: "gap", newer, older, replayBefore: before }
    : { kind: "unavailable", newer, older };
}

/** A replay can change a held turn's tie, so ordering alone is not proof of a gap. */
function overlapsTurns(frames: readonly unknown[], kept: readonly AgentStreamMessage[]): boolean {
  const ids = new Set<string>();
  for (const frame of frames) {
    if (isRenderableFrame(frame) && frame.kind === "message" && frame.seq > 0) {
      ids.add(frame.message.id);
    }
  }
  return kept.some(({ id }) => ids.has(id));
}

function gapsAfterReplay(
  gaps: readonly HistoryGap[],
  messages: readonly AgentStreamMessage[],
  frames: readonly unknown[],
  bounds: MessageBounds | undefined,
  before: string | null | undefined
): readonly HistoryGap[] {
  if (gaps.length === 0 || (bounds === undefined && gaps.at(-1)?.newer !== undefined)) {
    return gaps;
  }
  return gaps.flatMap((held) => {
    const { older } = held;
    const newer = gapNewerTurn(held, messages);
    if (newer === undefined) {
      if (bounds === undefined) return [held];
      const { first, last } = bounds;
      if (overlapsTurns(frames, [older])) return [];
      if (compareMessages(last, older) < 0) return [held];
      return reachesTurn(first, older) ? [] : [gapBetween(older, first, before)];
    }
    const gap = held.newer === undefined ? gapBetween(older, newer, undefined) : held;
    if (bounds === undefined) return [gap];
    const { first, last } = bounds;
    if (last.id !== gap.newer.id && compareMessages(last, gap.newer) < 0) return [gap];
    const startsAfter = first.id !== gap.newer.id && compareMessages(first, gap.newer) > 0;
    const reachesOlder =
      reachesTurn(first, older) || (held.newer === undefined && overlapsTurns(frames, [older]));
    if (!startsAfter && reachesOlder) return [];
    if (gap.kind === "unavailable") {
      if (startsAfter) return [gap];
      return [gapBetween(older, first, before)];
    }
    // A new replay cursor can restart a failed walk even if its tail starts after the gap.
    // Neither a cursorless replay nor the same replay can overwrite a cursor further back.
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
  const history = boundary === undefined ? previous.history : EMPTY_HISTORY;
  const kept = history.beforeReplay ?? previous.conversation.messages;
  const older = boundary === undefined ? kept.at(-1) : undefined;
  // A cursorless first subscription has not kept another replay's turns. Without a start or a
  // cursor, only a rebuild with a retained boundary can tell us there may be an inline gap.
  const canLeaveGap =
    older !== undefined &&
    (typeof earlier === "string" || (earlier === undefined && history.beforeReplay !== undefined));
  const bounds = canLeaveGap || history.gaps.length > 0 ? messageBounds(frames) : undefined;
  const first = bounds?.first;
  let gaps = gapsAfterReplay(history.gaps, previous.conversation.messages, frames, bounds, earlier);
  const disjoint =
    canLeaveGap &&
    first !== undefined &&
    !reachesTurn(first, older) &&
    !overlapsTurns(frames, kept);
  const lastGap = gaps.at(-1);
  if (canLeaveGap && lastGap?.older.id !== older.id) {
    if (disjoint) {
      gaps = [...gaps, gapBetween(older, first, earlier)];
    } else if (
      first === undefined &&
      earlier === undefined &&
      (lastGap === undefined || lastGap.newer !== undefined)
    ) {
      gaps = [
        ...gaps,
        {
          keptIds: new Set(kept.map(({ id }) => id)),
          kind: "unavailable",
          newer: undefined,
          older,
        },
      ];
    }
  }
  // A cursor for an inline gap cannot replace the cursor at the top of the transcript.
  const replayEarlier =
    disjoint || gaps.some((gap) => gap.kind === "gap" && gap.replayBefore === earlier)
      ? undefined
      : earlier;
  return {
    conversation: mergeReplay(
      boundary === undefined
        ? previous.conversation
        : resetStreamedTurns(previous.conversation, boundary),
      frames
    ),
    history: {
      ...history,
      beforeReplay: undefined,
      gaps,
      loadingGap: undefined,
      replayEarlier,
      top: topAfterReplay(
        history.top,
        replayEarlier,
        responding !== false && earlier === undefined,
        replay
      ),
    },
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
  const first = messageBounds(frames)?.first;
  const reached = first !== undefined && reachesTurn(first, gap.older);
  const more = typeof earlier === "string" && earlier !== gap.before;
  return gaps.flatMap((candidate) => {
    if (candidate !== gap) return [candidate];
    if (reached) return [];
    return [
      {
        ...gap,
        before: more ? earlier : gap.before,
        error: !more,
        newer: first !== undefined && reachesTurn(first, gap.newer) ? first : gap.newer,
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
  const resubscribe = noAnswer && fresh === undefined && history.gaps.length === 0;
  const top: HistoryTop =
    fresh === null
      ? { kind: "start" }
      : resubscribe
        ? { kind: "refreshing" }
        : { before: fresh ?? before, kind: "error", replay };
  return { history: { ...history, top }, resubscribe };
}
