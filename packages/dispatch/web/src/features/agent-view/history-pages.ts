/**
 * The page reads of a live view's history: the read a press of "Load earlier turns" issues
 * (`historyTopControl`) and the one it still owes (`dueTopRead`), the reads of a line and of the
 * pending line, the run each belongs to, and what a page, or a failed read, does to the history
 * (`agent-history.ts`).
 */
import {
  type AgentHistory,
  cursorPosition,
  type EarlierCursor,
  gapBetween,
  type HistoryCursor,
  type HistoryGap,
  type HistoryPress,
  type HistoryRun,
  type HistoryTop,
  type HistoryTranscript,
  type MessageCoverage,
  type PageableGap,
  type PageablePendingGap,
  type PageableTop,
  pendingCursor,
  reachesNewer,
  reachesOlder,
  recordCoverage,
  topAt,
  turnBefore,
  withoutProvenGaps,
  withRecordAfter,
} from "./agent-history";
import { compareMessages, mergeHistory, readTranscriptKey } from "./conversation";
import { carriedTurns, replacedTurns, withoutReplaced } from "./replaced-turns";

export type HistoryPageRead =
  | { readonly kind: "top"; readonly cursor: PageableTop }
  | { readonly kind: "gap"; readonly cursor: PageableGap }
  | { readonly kind: "pending"; readonly cursor: PageablePendingGap };

type HistoryTopControl =
  | { kind: "page"; read: HistoryPageRead; error: boolean }
  | { kind: "unavailable" }
  | { kind: "waiting"; disabled: true }
  | undefined;

function directTop(top: HistoryTop): PageableTop | undefined {
  return top.kind === "loading"
    ? top.page
    : top.kind === "page" || top.kind === "error"
      ? top
      : undefined;
}

/** Until a page or replay reaches the oldest held turn, walk back from a known gap. */
export function historyTopControl(history: AgentHistory, hasTurns = false): HistoryTopControl {
  const { top, gaps, pendingGap } = history;
  if (top.kind === "start") return undefined;
  const direct = directTop(top);
  if (direct !== undefined) {
    return { error: direct.kind === "error", kind: "page", read: { cursor: direct, kind: "top" } };
  }
  const gap = gaps.find((candidate) => candidate.kind === "gap");
  if (gap?.kind === "gap") {
    return { error: gap.error, kind: "page", read: { cursor: gap, kind: "gap" } };
  }
  if (pendingCursor(pendingGap)) {
    return {
      error: pendingGap.error,
      kind: "page",
      read: { cursor: pendingGap, kind: "pending" },
    };
  }
  if (top.kind === "unsupported" || (top.kind === "probe" && top.previous === "unsupported")) {
    return { kind: "unavailable" };
  }
  return hasTurns ? { disabled: true, kind: "waiting" } : undefined;
}

/**
 * The read a press of the top control still owes: its last page gave a cursor and added no turn,
 * so the press reads that cursor next, wherever the top control now reads it (the top, a pending
 * line or a line). None once no place holds that cursor.
 */
export function dueTopRead(history: AgentHistory): HistoryPageRead | undefined {
  const { run } = history;
  if (run?.top !== true || run.next === undefined) return undefined;
  const control = historyTopControl(history);
  return control?.kind === "page" && control.read.cursor.before === run.next
    ? control.read
    : undefined;
}

/** The run `read` belongs to: a press starts one, and a read by itself goes on with the run whose
 *  last page gave its cursor. Only the top control reads the top or a pending line. */
function runOf(
  run: HistoryRun | undefined,
  read: HistoryPageRead,
  press: HistoryPress | undefined
): HistoryRun {
  const { before } = read.cursor;
  if (press === undefined && run?.next === before) {
    return { read: new Set(run.read).add(before), retry: run.retry, top: run.top };
  }
  return {
    read: new Set([before]),
    retry: press !== undefined && read.kind !== "top" && read.cursor.error,
    top: press === "top" || read.kind !== "gap",
  };
}

export function beginHistoryPage(
  history: AgentHistory,
  read: HistoryPageRead,
  press?: HistoryPress
): AgentHistory {
  const run = runOf(history.run, read, press);
  return read.kind === "top"
    ? {
        ...history,
        run,
        top: {
          kind: "loading",
          page:
            read.cursor.kind === "error"
              ? {
                  ...cursorPosition(read.cursor),
                  kind: "page",
                  replay: read.cursor.replay,
                }
              : read.cursor,
        },
      }
    : { ...history, loadingGap: read.cursor, run };
}

/**
 * A page answered with an older cursor is no failure: a gap that shares the read cursor and stays
 * open takes that cursor, even once the walk has passed its older turn. A gap shows an error only
 * after its own read got no older cursor; a top read leaves a shared gap to read the cursor itself.
 */
function fillGaps(
  gaps: readonly HistoryGap[],
  { before, beforeTurnId, recordsBefore }: HistoryCursor,
  coverage: MessageCoverage | undefined,
  next: HistoryCursor | undefined,
  olderThroughResults: string | undefined,
  ownRead: boolean
): readonly HistoryGap[] {
  const error = ownRead && next === undefined;
  return gaps.flatMap<HistoryGap>((gap) => {
    // The same cursor can serve several gaps, including one that anchored during this read.
    const requested = gap.kind === "gap" && gap.before === before;
    const { older, newer } = gap;
    const reachesLowerThroughResults = olderThroughResults === older.id;
    if (coverage === undefined) {
      if (reachesLowerThroughResults && beforeTurnId === newer.id) return [];
      return requested ? [{ ...gap, ...next, error }] : [gap];
    }
    const { first, last, ids } = coverage;
    const coveredUpper = reachesNewer(coverage, newer) || beforeTurnId === newer.id;
    const reachesLowerEdge =
      reachesOlder(coverage, older) || (coveredUpper && reachesLowerThroughResults);
    if (!reachesLowerEdge && !ids.has(newer.id) && compareMessages(first, newer) > 0) {
      // A restarted walk can return an entirely newer page. Advance toward this gap,
      // but do not move its mark or assume the next cursor is at its newer edge.
      return requested ? [{ ...gap, ...next, error }] : [gap];
    }

    const reachesUpperEdge =
      coveredUpper ||
      // An unpositioned tail can locate its gap only once the page enters the interval.
      (requested &&
        beforeTurnId === undefined &&
        recordsBefore === undefined &&
        compareMessages(last, older) > 0);
    if (reachesUpperEdge && reachesLowerEdge) return [];
    if (reachesUpperEdge) {
      const edge = first.id === newer.id ? newer : first;
      // Even a duplicate can locate a fresh continuation immediately before this edge.
      const sameUnrequestedEdge = !requested && edge === newer;
      if (sameUnrequestedEdge && next === undefined) return [gap];
      const cursor = next ?? (gap.kind === "gap" ? gap : undefined);
      const replayBefore = gap.kind === "gap" ? gap.replayBefore : next?.before;
      return [
        gapBetween(
          older,
          edge,
          cursor,
          replayBefore,
          requested
            ? error
            : next === undefined ||
                (sameUnrequestedEdge &&
                  gap.kind === "gap" &&
                  next.before === gap.before &&
                  gap.error)
        ),
      ];
    }
    if (compareMessages(last, older) <= 0) {
      return requested ? [{ ...gap, ...next, error }] : [gap];
    }

    // The page reached this interval from below, or covered a run strictly inside it. Keep a line
    // on the upper portion the page did not prove, as well as the page's continuation.
    const upper = requested ? { ...gap, ...next, error, older: last } : { ...gap, older: last };
    return reachesLowerEdge ? [upper] : [gapBetween(older, first, next), upper];
  });
}

export function acceptHistoryPage(
  { conversation, history }: HistoryTranscript,
  read: HistoryPageRead,
  frames: readonly unknown[],
  earlier: EarlierCursor,
  replay: number
): HistoryTranscript {
  const merged = mergeHistory(conversation, frames);
  const addedTurns = merged.messages !== conversation.messages;
  // A live turn can position this cursor after the read captured it, including a pending read
  // whose gap is now inline. The replay's cursor retains the position of all its aliases.
  const replayCursor = history.replayEarlier?.cursor;
  const cursor =
    read.cursor.beforeTurnId === undefined &&
    read.cursor.recordsBefore !== undefined &&
    replayCursor?.recordsBefore === read.cursor.recordsBefore &&
    replayCursor.beforeTurnId !== undefined
      ? { ...read.cursor, beforeTurnId: replayCursor.beforeTurnId }
      : read.cursor;
  const { before } = cursor;
  // The run `beginHistoryPage` began for this read, or the one it would have.
  const begun = history.run;
  const run =
    begun !== undefined && begun.next === undefined && begun.read.has(before)
      ? begun
      : runOf(begun, read, undefined);
  // A cursor this run has already read, the one just read among them, is a dead cursor: the place
  // shows its error and the run stops, so a session whose cursors go round is asked no more.
  const nextBefore = typeof earlier === "string" && !run.read.has(earlier) ? earlier : undefined;
  const exhausted = typeof earlier !== "string";
  const { gaps, pendingGap } = history;
  const records = recordCoverage(frames, history.predecessors, history.recordAfterCursor?.[before]);
  const { messages: coverage } = records;
  const olderThroughResults =
    records.first !== undefined && readTranscriptKey(records.first)?.kind === "tool-result"
      ? turnBefore(records.links, records.first)
      : undefined;
  const next =
    nextBefore === undefined
      ? undefined
      : {
          before: nextBefore,
          beforeTurnId: coverage?.first.id ?? cursor.beforeTurnId,
          // A page of records advances the wire cursor, not its first following turn.
          recordsBefore: coverage === undefined ? cursor.recordsBefore : undefined,
        };
  const firstHeld = conversation.messages[0];
  const reachesFirst =
    firstHeld !== undefined && coverage !== undefined && reachesOlder(coverage, firstHeld);
  const failed = next === undefined;
  let remaining = pendingGap;
  if (pendingGap?.before === before) {
    remaining =
      (coverage !== undefined && reachesOlder(coverage, pendingGap.older)) ||
      ((coverage !== undefined || cursor.recordsBefore !== undefined) &&
        olderThroughResults === pendingGap.older.id)
        ? undefined
        : { ...pendingGap, ...next, error: failed };
  }
  let filled =
    gaps.length === 0
      ? gaps
      : fillGaps(gaps, cursor, coverage, next, olderThroughResults, read.kind !== "top");
  const lastHeld = conversation.messages.at(-1);
  if (
    addedTurns &&
    coverage !== undefined &&
    lastHeld !== undefined &&
    !reachesOlder(coverage, lastHeld) &&
    olderThroughResults !== lastHeld.id
  ) {
    // A page can supply the first turn after the retained tail just as a stream frame can.
    // Keep its continuation regardless of which control started the read.
    filled = [...filled, gapBetween(lastHeld, coverage.first, next ?? cursor, before, failed)];
    if (remaining?.older.id === lastHeld.id) remaining = undefined;
  }
  filled = withoutProvenGaps(filled, records.links);
  let { top } = history;
  const direct = directTop(top);
  if (reachesFirst && exhausted) {
    top = { kind: "start" };
  } else if (read.kind === "top") {
    // A top read the session answered shows no error. Only a dead cursor does.
    top = exhausted
      ? { kind: "start" }
      : next === undefined
        ? topAt("error", cursor, replay)
        : topAt("page", next, replay);
  } else if (direct?.before === before) {
    top =
      next !== undefined || (addedTurns && exhausted && firstHeld === undefined)
        ? topAt("page", next ?? null, replay)
        : topAt("error", next ?? cursor, replay);
  } else if (next !== undefined && direct === undefined && top.kind !== "start") {
    const { older } = read.cursor;
    const joinsHeldRun =
      (coverage !== undefined && reachesOlder(coverage, older)) ||
      (olderThroughResults === older.id &&
        (read.kind === "gap"
          ? cursor.beforeTurnId === read.cursor.newer.id
          : remaining === undefined));
    if (
      reachesFirst ||
      (joinsHeldRun &&
        !filled.some((gap) => gap.kind === "gap" && compareMessages(gap.older, older) <= 0))
    ) {
      top = topAt("page", next, replay);
    }
  }
  const carried = carriedTurns(frames);
  const { replacedBelow } = history;
  return withoutReplaced(
    {
      conversation: merged,
      history: {
        ...history,
        // A press of the top control can read the top, a line or the pending line
        // (`historyTopControl`).
        earlierPages: run.top ? history.earlierPages + 1 : history.earlierPages,
        gaps: filled,
        loadingGap: undefined,
        pages: history.pages + 1,
        pendingGap: remaining,
        // The host's cursors only move older, so a press of the top control reads on until a page
        // adds a turn, the host has nothing older, or a read fails (`dueTopRead`).
        run:
          nextBefore === undefined
            ? undefined
            : { ...run, next: nextBefore, top: run.top && !addedTurns },
        top,
        ...(records.links !== undefined && { predecessors: records.links }),
        recordAfterCursor: withRecordAfter(history.recordAfterCursor, nextBefore, records.first),
      },
    },
    carried === undefined || replacedBelow === undefined
      ? undefined
      : replacedTurns(conversation, carried, replacedBelow, carried.to)
  );
}

/**
 * A retry press of a line that already shows an error reads the same dead page again when the
 * session gives back a cursor the press has already read, the unchanged one among them, or when
 * its first read gets no older cursor: no page can prove more there, so the press asks for one
 * fresh replay. An automatic read never reads a line that shows an error, and the resubscribe ends
 * the run, so each press asks for at most one replay. `history` is the one the read began on
 * (`beginHistoryPage`).
 */
export function pageNeedsReplay(
  history: AgentHistory,
  read: HistoryPageRead,
  earlier: EarlierCursor
): boolean {
  const { run } = history;
  if (read.kind === "top" || run?.retry !== true) return false;
  return typeof earlier === "string" ? run.read.has(earlier) : read.cursor.error;
}

/** Failure uses the state at the start of the read, before the loading state. A failed read stops
 *  its run. */
export function rejectHistoryPage(
  history: AgentHistory,
  read: HistoryPageRead,
  noAnswer: boolean,
  replay: number
): { history: AgentHistory; resubscribe: boolean } {
  const { before } = read.cursor;
  const { run: _stopped, ...settled } = history;
  const { gaps, pendingGap } = settled;
  const sharedGap =
    read.kind !== "top"
      ? read.cursor
      : (gaps.find((gap): gap is PageableGap => gap.kind === "gap" && gap.before === before) ??
        (pendingGap?.before === before ? pendingGap : undefined));
  const failed =
    sharedGap === undefined
      ? settled
      : {
          ...settled,
          gaps: gaps.map((gap) =>
            gap.kind === "gap" && gap.before === before ? { ...gap, error: true } : gap
          ),
          pendingGap: pendingGap?.before === before ? { ...pendingGap, error: true } : pendingGap,
        };
  const retryGap = noAnswer && sharedGap?.error === true;
  const direct = read.kind === "top" ? read.cursor : directTop(history.top);
  if (direct === undefined || direct.before !== before) {
    return { history: failed, resubscribe: retryGap };
  }
  const replacement = history.replayEarlier;
  const fresh =
    noAnswer &&
    replacement !== undefined &&
    replacement.replay > direct.replay &&
    replacement.cursor?.before !== before
      ? replacement.cursor
      : undefined;
  const awaitingReplay = noAnswer && fresh === undefined;
  const resubscribe = retryGap || (awaitingReplay && read.kind === "top");
  // A replay can arrive before the viewer tries the alternate, which may be expired too.
  const retry = fresh === undefined ? direct : fresh;
  const top: HistoryTop =
    retry === null
      ? { kind: "start" }
      : {
          ...cursorPosition(retry),
          kind: "error",
          replay,
          ...(noAnswer && { awaitingReplay: true }),
        };
  return { history: { ...failed, top }, resubscribe };
}
