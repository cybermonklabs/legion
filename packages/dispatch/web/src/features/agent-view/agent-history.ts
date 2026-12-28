import type { AgentStreamMessage } from "@legion/contracts";
import { AGENT_STREAM_STATE_FRAMES } from "@legion/contracts/agent-stream-tools";

import {
  type AgentConversation,
  compareMessages,
  isTruncatedBackgroundNotice,
  mergeReplay,
  messageRecordKey,
  readTranscriptKey,
  resetStreamedTurns,
  transcriptKey,
} from "./conversation";
import { readRenderableFrame } from "./renderable-frame";
import { appliedBelow, type CarriedTurns, replacedTurns, withoutReplaced } from "./replaced-turns";

interface GapBounds {
  readonly older: AgentStreamMessage;
  readonly newer: AgentStreamMessage;
}

interface CursorTurn {
  readonly beforeTurnId: string | undefined;
  readonly recordsBefore?: string | undefined;
}

export interface HistoryCursor extends CursorTurn {
  readonly before: string;
}

export interface PageableGap extends GapBounds, HistoryCursor {
  readonly kind: "gap";
  readonly error: boolean;
  readonly replayBefore: string;
  readonly walkedBeforeEnd?: true;
}

export type HistoryGap =
  | PageableGap
  | (GapBounds & { readonly kind: "unavailable" })
  | (GapBounds & { readonly kind: "waiting" });

interface PendingGap extends CursorTurn {
  readonly older: AgentStreamMessage;
  readonly before: string | undefined;
  readonly error: boolean;
  readonly keptIds: ReadonlySet<string>;
  readonly replayBefore: string | undefined;
  readonly walkedBeforeEnd?: true;
}

export type PageablePendingGap = PendingGap & { readonly before: string };

type UnpagedTop = "unknown" | "unsupported";
export type EarlierCursor = string | null | undefined;

interface TopCursor extends HistoryCursor {
  readonly replay: number;
}

type TopPage = TopCursor & { readonly kind: "page" };
export type PageableTop =
  | TopPage
  | (TopCursor & { readonly kind: "error"; readonly awaitingReplay?: true });

type SettledTop =
  | { readonly kind: UnpagedTop | "start" }
  | { readonly kind: "probe"; readonly previous: UnpagedTop }
  | PageableTop;

export type HistoryTop = SettledTop | { readonly kind: "loading"; readonly page: TopPage };

export type HistoryPress = "top" | "line";

export interface HistoryRun {
  readonly read: ReadonlySet<string>;
  readonly next?: string;
  readonly top: boolean;
  readonly retry: boolean;
}

export interface AgentHistory {
  readonly beforeReplay: readonly AgentStreamMessage[] | undefined;
  readonly gaps: readonly HistoryGap[];
  readonly loadingGap: PageableGap | PageablePendingGap | undefined;
  readonly pages: number;
  readonly pendingGap: PendingGap | undefined;
  readonly predecessors?: Readonly<Record<string, string>>;
  readonly recordAfterCursor?: Readonly<Record<string, string>>;
  readonly replacedBelow?: number;
  readonly replayEarlier:
    | {
        readonly cursor: HistoryCursor | null;
        readonly replay: number;
        readonly awaitingTurn?: { readonly after: number; readonly keptIds: ReadonlySet<string> };
      }
    | undefined;
  readonly run?: HistoryRun;
  readonly top: HistoryTop;
}

export interface HistoryTranscript {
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
  const held =
    newSubscription && conversation.messages.length === 0 && history.top.kind === "start"
      ? EMPTY_HISTORY.top
      : history.top;
  const settled =
    held.kind === "loading" ? held.page : held.kind === "probe" ? { kind: held.previous } : held;
  const top = settled.kind === "page" || settled.kind === "error" ? unproved(settled) : settled;
  const beforeReplay =
    newSubscription || history.beforeReplay === undefined || history.beforeReplay.length === 0
      ? conversation.messages
      : history.beforeReplay;
  const marked = history.gaps.map((gap) => (gap.kind === "gap" ? walkedBefore(gap) : gap));
  const gaps = marked.every((gap, index) => gap === history.gaps[index]) ? history.gaps : marked;
  const pendingGap = history.pendingGap && walkedBefore(history.pendingGap);
  const replayEarlier = unprovedReplay(history.replayEarlier);
  const { predecessors: _proofs, run: _stopped, ...kept } = history;
  if (
    history.beforeReplay === beforeReplay &&
    top === history.top &&
    gaps === history.gaps &&
    pendingGap === history.pendingGap &&
    replayEarlier === history.replayEarlier &&
    history.loadingGap === undefined &&
    history.predecessors === undefined &&
    history.run === undefined
  ) {
    return history;
  }
  return { ...kept, beforeReplay, gaps, loadingGap: undefined, pendingGap, replayEarlier, top };
}

function walkedBefore<T extends PageableGap | PendingGap>(line: T): T {
  const position = unproved(line);
  return position === line && line.walkedBeforeEnd
    ? line
    : { ...position, walkedBeforeEnd: true as const };
}

function unproved<T extends CursorTurn & { readonly before: string | undefined }>(position: T): T {
  const { before, beforeTurnId, recordsBefore } = position;
  const derived = recordsBefore !== undefined && recordsBefore !== before;
  if (beforeTurnId === undefined && !derived) return position;
  return { ...position, beforeTurnId: undefined, ...(derived && { recordsBefore: before }) };
}

function unprovedReplay(replay: AgentHistory["replayEarlier"]): AgentHistory["replayEarlier"] {
  if (replay === undefined) return replay;
  const cursor = replay.cursor === null ? null : unproved(replay.cursor);
  return cursor === replay.cursor && replay.awaitingTurn === undefined
    ? replay
    : { cursor, replay: replay.replay };
}

export interface MessageCoverage {
  readonly first: AgentStreamMessage;
  readonly last: AgentStreamMessage;
  readonly ids: ReadonlySet<string>;
}

type RecordEdges = NonNullable<AgentHistory["predecessors"]>;

interface RecordCoverage {
  readonly messages: MessageCoverage | undefined;
  readonly lastResultAt: number | undefined;
  readonly first: string | undefined;
  readonly links: RecordEdges | undefined;
  readonly carried: CarriedTurns | undefined;
}

export function recordCoverage(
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
  let carriedIds: Set<string> | undefined;
  let from = Number.POSITIVE_INFINITY;
  let to = Number.NEGATIVE_INFINITY;
  let lowest = Number.POSITIVE_INFINITY;
  for (const value of frames) {
    const frame = readRenderableFrame(value);
    if (frame === undefined) {
      const kind = typeof value === "object" && value !== null && "kind" in value && value.kind;
      if (AGENT_STREAM_STATE_FRAMES.some((state) => state === kind)) continue;
      complete = false;
      previous = undefined;
      continue;
    }
    if (frame.kind !== "message" && frame.kind !== "tool-result") continue;
    lowest = Math.min(lowest, frame.seq);
    if (frame.kind === "message") {
      const { at, id } = frame.message;
      carriedIds ??= new Set();
      carriedIds.add(id);
      from = Math.min(from, at);
      to = Math.max(to, at);
    }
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
    carried: carriedIds === undefined ? undefined : { from, ids: carriedIds, lowest, to },
    first: complete ? first : undefined,
    lastResultAt,
    links: links ?? held,
    messages: oldest && newest && ids ? { first: oldest, ids, last: newest } : undefined,
  };
}

export function turnBefore(links: RecordEdges | undefined, key: string): string | undefined {
  let previous = links?.[key];
  let seen: Set<string> | undefined;
  while (previous !== undefined) {
    const record = readTranscriptKey(previous);
    if (record?.kind !== "tool-result") return record?.kind === "message" ? record.id : undefined;
    seen ??= new Set();
    if (seen.has(previous)) return undefined;
    seen.add(previous);
    previous = links?.[previous];
  }
  return undefined;
}

export function withoutProvenGaps(
  gaps: readonly HistoryGap[],
  links: RecordEdges | undefined
): readonly HistoryGap[] {
  if (links === undefined) return gaps;
  const open = gaps.filter(
    ({ older, newer }) => turnBefore(links, messageRecordKey(newer.id)) !== older.id
  );
  return open.length === gaps.length ? gaps : open;
}

export function withRecordAfter(
  known: AgentHistory["recordAfterCursor"],
  cursor: string | undefined,
  record: string | undefined
): AgentHistory["recordAfterCursor"] {
  if (cursor === undefined || record === undefined || known?.[cursor] === record) return known;
  return { ...known, [cursor]: record };
}

export function pendingCursor(gap: PendingGap | undefined): gap is PageablePendingGap {
  return gap?.before !== undefined;
}

export function cursorPosition({
  before,
  beforeTurnId,
  recordsBefore,
}: HistoryCursor): HistoryCursor {
  return { before, beforeTurnId, ...(recordsBefore !== undefined && { recordsBefore }) };
}

export function gapBetween(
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

export function reachesOlder(coverage: MessageCoverage, older: AgentStreamMessage): boolean {
  return coverage.ids.has(older.id) || compareMessages(coverage.first, older) <= 0;
}

export function reachesNewer(coverage: MessageCoverage, newer: AgentStreamMessage): boolean {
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
        Object.hasOwn(applied, messageRecordKey(message.id))
    );
    if (newer !== undefined) history = anchorReplayCursor(history, newer.id);
  }
  const { beforeReplay, pendingGap } = history;
  if (pendingGap === undefined) {
    const older = beforeReplay?.at(-1);
    if (older === undefined || history.gaps.some((gap) => gap.older.id === older.id))
      return history;
    const newer = messages.find(
      (message) =>
        compareMessages(message, older) > 0 && Object.hasOwn(applied, messageRecordKey(message.id))
    );
    if (newer === undefined) return history;
    return { ...history, gaps: [...history.gaps, { kind: "waiting", newer, older }] };
  }
  const { error, keptIds, older, replayBefore, walkedBeforeEnd } = pendingGap;
  const newer = messages.find(
    (message) =>
      !keptIds.has(message.id) &&
      compareMessages(message, older) > 0 &&
      Object.hasOwn(applied, messageRecordKey(message.id))
  );
  if (newer === undefined) return history;
  const line = gapBetween(
    older,
    newer,
    pendingCursor(pendingGap) ? pendingGap : undefined,
    replayBefore,
    error
  );
  return {
    ...history,
    gaps: [
      ...history.gaps,
      line.kind === "gap" && walkedBeforeEnd ? { ...line, walkedBeforeEnd } : line,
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
  const restarts = gap.kind === "gap" && gap.walkedBeforeEnd === true && cursor !== undefined;
  if (
    coverage !== undefined &&
    !reachesNewer(coverage, newer) &&
    ((gap.kind !== "waiting" && !restarts) || compareMessages(coverage.last, older) <= 0)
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
  if (gap.kind === "waiting" || restarts) return gapBetween(older, first ?? newer, cursor);
  if (gap.kind === "unavailable") {
    return first === undefined ? gap : gapBetween(older, first, cursor);
  }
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

export function topAt(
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
  if (history.pendingGap?.walkedBeforeEnd) history = { ...history, pendingGap: undefined };
  const records = recordCoverage(frames, history.predecessors);
  const retained = history.beforeReplay;
  const kept =
    boundary !== undefined ? [] : retained?.length ? retained : previous.conversation.messages;
  let { gaps, pendingGap } = history;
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
    const covered =
      coverage !== undefined &&
      (reachesOlder(coverage, older) ||
        kept.some(({ id }) => coverage.ids.has(id) && (pendingGap?.keptIds.has(id) ?? true)) ||
        turnBefore(records.links, messageRecordKey(coverage.first.id)) === older.id);
    if (covered) {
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
  const noticeCursor =
    issued &&
    kept.some(
      (message) =>
        isTruncatedBackgroundNotice(message) &&
        (coverage === undefined || !reachesOlder(coverage, message))
    )
      ? issued
      : undefined;
  const firstHeld = kept[0];
  let top = history.top.kind === "loading" ? history.top.page : history.top;
  const awaitingTop = top.kind === "error" && top.awaitingReplay;
  const provesStart =
    earlier === null &&
    (firstHeld === undefined || (coverage !== undefined && reachesOlder(coverage, firstHeld)));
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
  if (noticeCursor !== undefined) {
    top = topAt("page", noticeCursor, replay);
  } else if (firstHeld !== undefined && provesStart) {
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
      run: undefined,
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
  const { carried } = records;
  const replacedBelow =
    carried !== undefined && appliedBelow(previous.conversation, carried.lowest)
      ? carried.lowest
      : anchored.replacedBelow;
  const accepted =
    open === anchored.gaps && replacedBelow === anchored.replacedBelow
      ? anchored
      : { ...anchored, gaps: open, ...(replacedBelow !== undefined && { replacedBelow }) };
  return withoutReplaced(
    { conversation, history: accepted },
    carried && replacedTurns(previous.conversation, carried, carried.lowest)
  );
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
