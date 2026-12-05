import type { AgentStreamMessage } from "@legion/contracts";

import {
  type AgentConversation,
  compareMessages,
  isRenderableFrame,
  mergeHistory,
  mergeReplay,
  resetStreamedTurns,
  transcriptKey,
} from "./conversation";

interface GapBounds {
  readonly older: AgentStreamMessage;
  readonly newer: AgentStreamMessage;
}

interface CursorTurn {
  /** The first turn after the cursor and any intervening tool results. */
  readonly beforeTurnId: string | undefined;
  /** The records-only replay that supplies this turn, even after a page advances the cursor. */
  readonly recordsBefore?: string | undefined;
}

interface HistoryCursor extends CursorTurn {
  readonly before: string;
}

export interface PageableGap extends GapBounds, HistoryCursor {
  readonly kind: "gap";
  readonly error: boolean;
  /** The replay that started this walk, distinct from the next page in it. */
  readonly replayBefore: string;
}

type HistoryGap =
  | PageableGap
  | (GapBounds & { readonly kind: "unavailable" })
  | (GapBounds & { readonly kind: "waiting" });

interface PendingGap extends CursorTurn {
  readonly older: AgentStreamMessage;
  readonly before: string | undefined;
  readonly error: boolean;
  /** An update of a retained turn is not the first turn after the gap. */
  readonly keptIds: ReadonlySet<string>;
  readonly replayBefore: string | undefined;
}

type PageablePendingGap = PendingGap & { readonly before: string };

type UnpagedTop = "unknown" | "unsupported";
type EarlierCursor = string | null | undefined;

interface TopCursor extends HistoryCursor {
  readonly replay: number;
}

type TopPage = TopCursor & { readonly kind: "page" };
type PageableTop =
  | TopPage
  | (TopCursor & { readonly kind: "error"; readonly awaitingReplay?: true });

type SettledTop =
  | { readonly kind: UnpagedTop | "start" }
  | { readonly kind: "probe"; readonly previous: UnpagedTop }
  | PageableTop;

/** `readOn`: a press's page added no turn and gave an older cursor, so the press reads it next. */
type HistoryTop =
  | SettledTop
  | { readonly kind: "loading"; readonly page: TopPage; readonly readOn?: true };

export interface AgentHistory {
  /** The turns held when a replay was requested, or undefined when not waiting for one. */
  readonly beforeReplay: readonly AgentStreamMessage[] | undefined;
  readonly gaps: readonly HistoryGap[];
  readonly loadingGap: PageableGap | PageablePendingGap | undefined;
  readonly pages: number;
  /** An empty replay can leave a gap before the next new streamed or fetched turn. */
  readonly pendingGap: PendingGap | undefined;
  /**
   * Proven host order: the key of the record just before each record. Only two records one replay
   * or one page gave side by side, or a page's last record and the record after the cursor it
   * read, prove an edge. Live arrival proves none.
   */
  readonly predecessors?: Readonly<Record<string, string>>;
  /** The first record after each cursor a replay or page gave with its records. */
  readonly recordAfterCursor?: Readonly<Record<string, string>>;
  /** A replay's replacement for an expired top cursor. It does not move a working top or gap. */
  readonly replayEarlier:
    | {
        readonly cursor: HistoryCursor | null;
        readonly replay: number;
        readonly awaitingTurn?: { readonly after: number; readonly keptIds: ReadonlySet<string> };
      }
    | undefined;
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

export function pauseHistory(
  { conversation, history }: HistoryTranscript,
  newSubscription = false
): AgentHistory {
  // An empty replay proves no earlier turns only until a fresh subscription is needed.
  const top =
    newSubscription && conversation.messages.length === 0 && history.top.kind === "start"
      ? EMPTY_HISTORY.top
      : history.top;
  // A new connection has a new retained edge, even if the last connection never replayed.
  // Repeated responder events on one connection keep its edge unless it held nothing.
  const beforeReplay =
    newSubscription || history.beforeReplay === undefined || history.beforeReplay.length === 0
      ? conversation.messages
      : history.beforeReplay;
  const { replayEarlier } = history;
  if (
    history.beforeReplay === beforeReplay &&
    top === history.top &&
    top.kind !== "loading" &&
    top.kind !== "probe" &&
    history.loadingGap === undefined &&
    replayEarlier?.awaitingTurn === undefined
  ) {
    return history;
  }
  return {
    ...history,
    beforeReplay,
    loadingGap: undefined,
    // A later subscription may have missed the first turn after a records-only replay.
    replayEarlier:
      replayEarlier?.awaitingTurn === undefined
        ? replayEarlier
        : { cursor: replayEarlier.cursor, replay: replayEarlier.replay },
    top: top.kind === "loading" ? top.page : top.kind === "probe" ? { kind: top.previous } : top,
  };
}

interface MessageCoverage {
  readonly first: AgentStreamMessage;
  readonly last: AgentStreamMessage;
  readonly ids: ReadonlySet<string>;
}

type RecordEdges = NonNullable<AgentHistory["predecessors"]>;

interface RecordCoverage {
  readonly messages: MessageCoverage | undefined;
  readonly lastResultAt: number | undefined;
  /** The run's first record, unless an unreadable record makes its position unknown. */
  readonly first: string | undefined;
  readonly links: RecordEdges | undefined;
}

/**
 * A replay or page is a run of journal records in host order: each record follows the one before
 * it, and a page's last record precedes the record after its cursor (`following`). State frames
 * hold no journal position.
 */
function recordCoverage(
  frames: readonly unknown[],
  held: RecordEdges | undefined,
  following?: string
): RecordCoverage {
  let first: string | undefined;
  let previous: string | undefined;
  let links: Record<string, string> | undefined;
  let complete = true;
  let oldest: AgentStreamMessage | undefined;
  let newest: AgentStreamMessage | undefined;
  let ids: Set<string> | undefined;
  let lastResultAt: number | undefined;
  for (const frame of frames) {
    if (!isRenderableFrame(frame)) {
      // Do not infer an edge across an unreadable record.
      complete = false;
      previous = undefined;
      continue;
    }
    if (frame.kind !== "message" && frame.kind !== "tool-result") continue;
    if (frame.seq <= 0) {
      complete = false;
      previous = undefined;
      continue;
    }
    const key = transcriptKey(frame);
    first ??= key;
    if (frame.kind === "message") {
      const { message } = frame;
      if (oldest === undefined || compareMessages(message, oldest) < 0) oldest = message;
      if (newest === undefined || compareMessages(message, newest) > 0) newest = message;
      ids ??= new Set();
      ids.add(message.id);
    } else {
      const { at } = frame.result;
      lastResultAt = lastResultAt === undefined ? at : Math.max(lastResultAt, at);
    }
    if (previous !== undefined && previous !== key && (links ?? held)?.[key] !== previous) {
      links ??= { ...held };
      links[key] = previous;
    }
    previous = key;
  }
  if (
    complete &&
    following !== undefined &&
    previous !== undefined &&
    following !== previous &&
    (links ?? held)?.[following] !== previous
  ) {
    links ??= { ...held };
    links[following] = previous;
  }
  return {
    first: complete ? first : undefined,
    lastResultAt,
    links: links ?? held,
    messages: oldest && newest && ids ? { first: oldest, ids, last: newest } : undefined,
  };
}

/** The ID of the turn before a record in proven host order, through any tool results between. */
function turnBefore(links: RecordEdges | undefined, key: string): string | undefined {
  let previous = links?.[key];
  let seen: Set<string> | undefined;
  while (previous?.startsWith("t:")) {
    seen ??= new Set();
    if (seen.has(previous)) return undefined;
    seen.add(previous);
    previous = links?.[previous];
  }
  return previous?.startsWith("m:") ? previous.slice(2) : undefined;
}

/** A line closes once proven host order joins its turns, whichever read proved the last edge. */
function withoutProvenGaps(
  gaps: readonly HistoryGap[],
  links: RecordEdges | undefined
): readonly HistoryGap[] {
  if (links === undefined) return gaps;
  const open = gaps.filter(({ older, newer }) => turnBefore(links, `m:${newer.id}`) !== older.id);
  return open.length === gaps.length ? gaps : open;
}

function withRecordAfter(
  known: AgentHistory["recordAfterCursor"],
  cursor: string | undefined,
  record: string | undefined
): AgentHistory["recordAfterCursor"] {
  if (cursor === undefined || record === undefined || known?.[cursor] === record) return known;
  return { ...known, [cursor]: record };
}

function pendingCursor(gap: PendingGap | undefined): gap is PageablePendingGap {
  return gap?.before !== undefined;
}

function cursorPosition({ before, beforeTurnId, recordsBefore }: HistoryCursor): HistoryCursor {
  return { before, beforeTurnId, ...(recordsBefore !== undefined && { recordsBefore }) };
}

function gapBetween(
  older: AgentStreamMessage,
  newer: AgentStreamMessage,
  cursor: HistoryCursor | undefined,
  replayBefore = cursor?.before,
  error = false
): HistoryGap {
  return cursor === undefined
    ? { kind: "unavailable", newer, older }
    : {
        ...cursorPosition(cursor),
        error,
        kind: "gap",
        newer,
        older,
        replayBefore: replayBefore ?? cursor.before,
      };
}

/** The replay can give a retained turn a different position. Its ID still proves overlap. */
function reachesOlder(coverage: MessageCoverage, older: AgentStreamMessage): boolean {
  return coverage.ids.has(older.id) || compareMessages(coverage.first, older) <= 0;
}

function reachesNewer(coverage: MessageCoverage, newer: AgentStreamMessage): boolean {
  return coverage.ids.has(newer.id) || compareMessages(coverage.last, newer) >= 0;
}

function anchorReplayCursor(history: AgentHistory, beforeTurnId: string): AgentHistory {
  const { replayEarlier, top } = history;
  const cursor = replayEarlier?.cursor;
  const origin = cursor?.recordsBefore;
  if (replayEarlier === undefined || cursor == null || origin === undefined) return history;

  const anchor = <T extends CursorTurn | undefined>(position: T): T =>
    position?.recordsBefore === origin ? { ...position, beforeTurnId } : position;
  return {
    ...history,
    gaps: history.gaps.some((gap) => gap.kind === "gap" && gap.recordsBefore === origin)
      ? history.gaps.map((gap) => (gap.kind === "gap" ? anchor(gap) : gap))
      : history.gaps,
    loadingGap: anchor(history.loadingGap),
    pendingGap: anchor(history.pendingGap),
    replayEarlier: { cursor: anchor(cursor), replay: replayEarlier.replay },
    top:
      top.kind === "loading" && top.page.recordsBefore === origin
        ? { ...top, page: anchor(top.page) }
        : top.kind === "page" || top.kind === "error"
          ? anchor(top)
          : top,
  };
}

/** Anchor on a streamed turn; a fetched page supplies its own coverage and cursor. */
export function anchorPendingGap(
  history: AgentHistory,
  conversation: AgentConversation
): AgentHistory {
  const awaiting = history.replayEarlier?.awaitingTurn;
  const { applied, messages } = conversation;
  if (awaiting !== undefined) {
    const newer = messages.find(
      (message) =>
        message.at >= awaiting.after &&
        !awaiting.keptIds.has(message.id) &&
        Object.hasOwn(applied, `m:${message.id}`)
    );
    if (newer !== undefined) history = anchorReplayCursor(history, newer.id);
  }
  const { beforeReplay, pendingGap } = history;
  if (pendingGap === undefined) {
    const older = beforeReplay?.at(-1);
    if (older === undefined || history.gaps.some((gap) => gap.older.id === older.id))
      return history;
    const newer = messages.find(
      (message) => compareMessages(message, older) > 0 && Object.hasOwn(applied, `m:${message.id}`)
    );
    if (newer === undefined) return history;
    // A live frame after a replay timeout does not prove continuity with the retained turns.
    return { ...history, gaps: [...history.gaps, { kind: "waiting", newer, older }] };
  }
  const { error, keptIds, older, replayBefore } = pendingGap;
  const newer = messages.find(
    (message) =>
      !keptIds.has(message.id) &&
      compareMessages(message, older) > 0 &&
      Object.hasOwn(applied, `m:${message.id}`)
  );
  if (newer === undefined) return history;
  return {
    ...history,
    gaps: [
      ...history.gaps,
      gapBetween(
        older,
        newer,
        pendingCursor(pendingGap) ? pendingGap : undefined,
        replayBefore,
        error
      ),
    ],
    pendingGap: undefined,
  };
}

function gapAfterReplay(
  gap: HistoryGap,
  coverage: MessageCoverage | undefined,
  cursor: HistoryCursor | undefined
): HistoryGap | undefined {
  const { older, newer } = gap;
  if (
    coverage !== undefined &&
    !reachesNewer(coverage, newer) &&
    (gap.kind !== "waiting" || compareMessages(coverage.last, older) <= 0)
  ) {
    return gap;
  }
  const first =
    coverage !== undefined &&
    (coverage.ids.has(newer.id) || compareMessages(coverage.first, newer) <= 0)
      ? coverage.first
      : undefined;
  if (first !== undefined && coverage !== undefined && reachesOlder(coverage, older)) {
    return undefined;
  }
  if (gap.kind === "waiting") return gapBetween(older, first ?? newer, cursor);
  if (gap.kind === "unavailable") {
    return first === undefined ? gap : gapBetween(older, first, cursor);
  }
  // A fresh cursor can restart a failed walk even if the replay has no turns near the gap.
  if (
    cursor === undefined ||
    cursor.before === gap.replayBefore ||
    cursor.before === gap.before ||
    (first === undefined && !gap.error)
  ) {
    return gap;
  }
  return gapBetween(older, first ?? newer, cursor);
}

function topAt(
  kind: PageableTop["kind"],
  cursor: HistoryCursor | null,
  replay: number
): SettledTop {
  return cursor === null
    ? { kind: "start" }
    : {
        ...cursorPosition(cursor),
        kind,
        replay,
      };
}

function topAfterReplay(
  top: SettledTop,
  earlier: HistoryCursor | null | undefined,
  keptTurns: boolean,
  shouldProbe: boolean,
  replay: number
): SettledTop {
  if (top.kind === "page" || top.kind === "error") {
    if (keptTurns || earlier === undefined) return top;
  } else if (top.kind === "start" && keptTurns) {
    return top;
  }
  if (earlier !== undefined) return topAt("page", earlier, replay);
  const previous =
    top.kind === "probe" ? top.previous : top.kind === "unsupported" ? "unsupported" : "unknown";
  return shouldProbe ? { kind: "probe", previous } : { kind: previous };
}

export function acceptHistoryReplay(
  previous: HistoryTranscript,
  frames: readonly unknown[],
  earlier: EarlierCursor,
  replay: number,
  responding: boolean | undefined,
  boundary: number | undefined
): HistoryTranscript {
  let history =
    boundary === undefined
      ? anchorPendingGap(previous.history, previous.conversation)
      : EMPTY_HISTORY;
  const records = recordCoverage(frames, history.predecessors);
  // The first request can time out before any turns arrived. A bounded retry must account
  // for turns the view received live in the meantime, even without a new responder event.
  const retained = history.beforeReplay;
  const kept =
    boundary !== undefined ? [] : retained?.length ? retained : previous.conversation.messages;
  let { gaps, pendingGap } = history;
  // A cursorless first subscription is not a rebuild. Explicit start is not a truncated tail.
  const rebuilt = history.beforeReplay !== undefined || replay > 1;
  const older =
    pendingGap?.older ?? (rebuilt || typeof earlier === "string" ? kept.at(-1) : undefined);
  const coverage =
    typeof earlier === "string" || older !== undefined || gaps.length > 0
      ? records.messages
      : undefined;
  const afterRecords =
    typeof earlier === "string" && coverage === undefined ? records.lastResultAt : undefined;
  const priorCursor = history.replayEarlier?.cursor;
  if (
    typeof earlier === "string" &&
    priorCursor?.recordsBefore === earlier &&
    coverage !== undefined
  ) {
    history = anchorReplayCursor(history, coverage.first.id);
    ({ gaps, pendingGap } = history);
  }
  const issued =
    typeof earlier === "string"
      ? {
          before: earlier,
          beforeTurnId:
            coverage?.first.id ??
            (afterRecords !== undefined && priorCursor?.before === earlier
              ? priorCursor.beforeTurnId
              : undefined),
          ...(afterRecords !== undefined && { recordsBefore: earlier }),
        }
      : earlier;
  const awaitingTurn =
    afterRecords !== undefined && issued?.beforeTurnId === undefined
      ? { after: afterRecords, keptIds: new Set(kept.map(({ id }) => id)) }
      : undefined;
  if (gaps.length > 0) {
    gaps = gaps.flatMap((gap) => gapAfterReplay(gap, coverage, issued ?? undefined) ?? []);
  }
  let inline = false;
  if (earlier === null) {
    pendingGap = undefined;
  } else if (older !== undefined) {
    // Overlap by position or ID joins the runs, and so does proven host order through records.
    const covered =
      coverage !== undefined &&
      (reachesOlder(coverage, older) ||
        kept.some(({ id }) => coverage.ids.has(id) && (pendingGap?.keptIds.has(id) ?? true)) ||
        turnBefore(records.links, `m:${coverage.first.id}`) === older.id);
    if (covered) {
      // A replay entirely before the retained turn cannot resolve an already pending gap.
      if (pendingGap !== undefined && reachesNewer(coverage, older)) pendingGap = undefined;
    } else {
      inline = true;
      if (gaps.at(-1)?.older.id === older.id) {
        pendingGap = undefined;
      } else if (coverage !== undefined) {
        gaps = [
          ...gaps,
          gapBetween(
            older,
            coverage.first,
            issued ?? (pendingCursor(pendingGap) ? pendingGap : undefined),
            earlier ?? pendingGap?.replayBefore,
            earlier === undefined && pendingGap?.error
          ),
        ];
        pendingGap = undefined;
      } else if (
        pendingGap === undefined &&
        // A repeat of the same tail without a new replay boundary does not start another
        // gap after turns we just fetched through that tail.
        (typeof earlier !== "string" ||
          history.beforeReplay !== undefined ||
          earlier !== history.replayEarlier?.cursor?.before)
      ) {
        pendingGap = {
          before: earlier,
          beforeTurnId: issued?.beforeTurnId,
          ...(issued?.recordsBefore !== undefined && { recordsBefore: issued.recordsBefore }),
          error: false,
          keptIds: awaitingTurn?.keptIds ?? new Set(kept.map(({ id }) => id)),
          older,
          replayBefore: earlier,
        };
      } else if (
        pendingGap !== undefined &&
        typeof earlier === "string" &&
        earlier !== pendingGap.before &&
        earlier !== pendingGap.replayBefore &&
        (pendingGap.error || pendingGap.before === pendingGap.replayBefore)
      ) {
        pendingGap = {
          ...pendingGap,
          before: earlier,
          beforeTurnId: issued?.beforeTurnId,
          recordsBefore: issued?.recordsBefore,
          error: false,
          replayBefore: earlier,
        };
      }
    }
  }
  const topEarlier =
    inline || gaps.some((gap) => gap.kind === "gap" && gap.replayBefore === earlier)
      ? undefined
      : issued;
  const firstHeld = kept[0];
  let top = history.top.kind === "loading" ? history.top.page : history.top;
  const awaitingTop = top.kind === "error" && top.awaitingReplay;
  const provesStart =
    earlier === null &&
    (firstHeld === undefined || (coverage !== undefined && reachesOlder(coverage, firstHeld)));
  // A fresh cursor can restart a dead top through a gap or from the tail. Neither cursor
  // replaces a working top just because a replay arrived.
  const replacement =
    issued && (coverage === undefined || awaitingTop)
      ? issued
      : topEarlier === null && !provesStart
        ? undefined
        : topEarlier;
  const priorReplay = history.replayEarlier;
  const replayEarlier =
    replacement !== undefined
      ? { cursor: replacement, replay, ...(awaitingTurn !== undefined && { awaitingTurn }) }
      : priorReplay?.awaitingTurn === undefined
        ? priorReplay
        : { cursor: priorReplay.cursor, replay: priorReplay.replay };
  if (firstHeld !== undefined && provesStart) {
    top = { kind: "start" };
  } else if (
    firstHeld !== undefined &&
    top.kind === "error" &&
    top.awaitingReplay &&
    replacement !== undefined &&
    replacement?.before !== top.before
  ) {
    top = topAt("error", replacement, replay);
  } else {
    top = topAfterReplay(
      top,
      topEarlier,
      firstHeld !== undefined,
      responding !== false && earlier === undefined,
      replay
    );
  }
  const conversation = mergeReplay(
    boundary === undefined
      ? previous.conversation
      : resetStreamedTurns(previous.conversation, boundary),
    frames
  );
  const anchored = anchorPendingGap(
    {
      ...history,
      beforeReplay: undefined,
      gaps,
      loadingGap: undefined,
      pendingGap,
      replayEarlier,
      top,
      ...(records.links !== undefined && { predecessors: records.links }),
      recordAfterCursor: withRecordAfter(
        history.recordAfterCursor,
        typeof earlier === "string" ? earlier : undefined,
        records.first
      ),
    },
    boundary === undefined ? previous.conversation : conversation
  );
  const open = withoutProvenGaps(anchored.gaps, records.links);
  return { conversation, history: open === anchored.gaps ? anchored : { ...anchored, gaps: open } };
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

/** The read a top press still owes after a page that gave an older cursor and no turn. */
export function dueTopRead(history: AgentHistory): HistoryPageRead | undefined {
  const { top } = history;
  return top.kind === "loading" && top.readOn ? { cursor: top.page, kind: "top" } : undefined;
}

export function beginHistoryPage(history: AgentHistory, read: HistoryPageRead): AgentHistory {
  return read.kind === "top"
    ? {
        ...history,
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
    : { ...history, loadingGap: read.cursor };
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
  const nextBefore = typeof earlier === "string" && earlier !== before ? earlier : undefined;
  const exhausted = typeof earlier !== "string";
  const { gaps, pendingGap } = history;
  const records = recordCoverage(frames, history.predecessors, history.recordAfterCursor?.[before]);
  const { messages: coverage } = records;
  const olderThroughResults = records.first?.startsWith("t:")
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
    // The host's cursors only move older, so a press reads on until a page adds a turn or the
    // host has nothing older. Only a dead cursor, the one just read, shows an error.
    top = exhausted
      ? { kind: "start" }
      : next === undefined
        ? topAt("error", cursor, replay)
        : addedTurns
          ? topAt("page", next, replay)
          : {
              kind: "loading",
              page: { ...cursorPosition(next), kind: "page", replay },
              readOn: true,
            };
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
  return {
    conversation: merged,
    history: {
      ...history,
      gaps: filled,
      loadingGap: undefined,
      pages: history.pages + 1,
      pendingGap: remaining,
      top,
      ...(records.links !== undefined && { predecessors: records.links }),
      recordAfterCursor: withRecordAfter(history.recordAfterCursor, nextBefore, records.first),
    },
  };
}

/**
 * A retry of a line whose read already failed, answered again with no older cursor, reads the same
 * dead page: no page can prove more there, so the retry asks for a fresh replay. An automatic read
 * never reads a line that shows an error, so each press asks for at most one replay.
 */
export function pageNeedsReplay(read: HistoryPageRead, earlier: EarlierCursor): boolean {
  return (
    read.kind !== "top" &&
    read.cursor.error &&
    (typeof earlier !== "string" || earlier === read.cursor.before)
  );
}

/** Failure uses the state at the start of the read, before the loading state. */
export function rejectHistoryPage(
  history: AgentHistory,
  read: HistoryPageRead,
  noAnswer: boolean,
  replay: number
): { history: AgentHistory; resubscribe: boolean } {
  const { before } = read.cursor;
  const { gaps, pendingGap } = history;
  const sharedGap =
    read.kind !== "top"
      ? read.cursor
      : (gaps.find((gap): gap is PageableGap => gap.kind === "gap" && gap.before === before) ??
        (pendingGap?.before === before ? pendingGap : undefined));
  const failed =
    sharedGap === undefined
      ? history
      : {
          ...history,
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
