import type { AgentStreamMessage } from "@legion/contracts";

import type { PageFailure } from "../../api/continued-read";
import {
  type AgentConversation,
  compareMessages,
  isTruncatedBackgroundNotice,
  mergeHistory,
  mergeReplay,
  resetStreamedTurns,
  transcriptKey,
} from "./conversation";
import { readRenderableFrame } from "./renderable-frame";

interface GapBounds {
  readonly older: AgentStreamMessage;
  readonly newer: AgentStreamMessage;
}

interface CursorTurn {
  readonly beforeTurnId: string | undefined;
  readonly recordsBefore?: string | undefined;
}

interface HistoryCursor extends CursorTurn {
  readonly before: string;
}

type GapError = false | PageFailure;

export interface PageableGap extends GapBounds, HistoryCursor {
  readonly kind: "gap";
  readonly error: GapError;
  readonly replayBefore: string;
  readonly walkedBeforeEnd?: true;
}

type HistoryGap =
  | PageableGap
  | (GapBounds & { readonly kind: "unavailable" })
  | (GapBounds & { readonly kind: "waiting" });

interface PendingGap extends CursorTurn {
  readonly older: AgentStreamMessage;
  readonly before: string | undefined;
  readonly error: GapError;
  readonly keptIds: ReadonlySet<string>;
  readonly replayBefore: string | undefined;
  readonly walkedBeforeEnd?: true;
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

type HistoryTop = SettledTop | { readonly kind: "loading"; readonly page: TopPage };

export type HistoryPress = "top" | "line";

interface HistoryRun {
  readonly read: ReadonlySet<string>;
  readonly next?: string;
  readonly pressed: boolean;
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
  readonly replayAsked?: true;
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

interface MessageCoverage {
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
}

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
  for (const value of frames) {
    const frame = readRenderableFrame(value);
    if (frame === undefined) {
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
  error: GapError = false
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
    return { ...history, gaps: [...history.gaps, { kind: "waiting", newer, older }] };
  }
  const { error, keptIds, older, replayBefore, walkedBeforeEnd } = pendingGap;
  const newer = messages.find(
    (message) =>
      !keptIds.has(message.id) &&
      compareMessages(message, older) > 0 &&
      Object.hasOwn(applied, `m:${message.id}`)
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
        turnBefore(records.links, `m:${coverage.first.id}`) === older.id);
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
      replayAsked: undefined,
      replayEarlier,
      run:
        history.replayAsked && typeof earlier === "string"
          ? { next: earlier, pressed: true, read: new Set(), retry: false, top: false }
          : undefined,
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

export function isLauncherLog(conversation: string | undefined): boolean {
  return conversation?.startsWith("log:") === true;
}

export function rowsSince(
  history: AgentHistory,
  messages: readonly AgentStreamMessage[],
  conversation: string | undefined,
  sessionID: string
): number | undefined {
  if (history.beforeReplay !== undefined || history.pendingGap !== undefined) return undefined;
  const first = conversation === `session:${sessionID}`;
  if (!first && !isLauncherLog(conversation) && conversation?.startsWith("reset:") !== true) {
    return undefined;
  }
  let since: number | undefined =
    first && history.top.kind === "start" ? Number.NEGATIVE_INFINITY : undefined;
  if (since === undefined) {
    for (const { at } of messages) since = since === undefined ? at : Math.min(since, at);
  }
  if (since === undefined) return undefined;
  for (const gap of history.gaps) since = Math.max(since, gap.newer.at);
  return since;
}

export function historyTopControl(history: AgentHistory, hasTurns = false): HistoryTopControl {
  const { top, gaps, pendingGap } = history;
  if (top.kind === "start") return undefined;
  const direct = directTop(top);
  if (direct !== undefined) {
    return { error: direct.kind === "error", kind: "page", read: { cursor: direct, kind: "top" } };
  }
  const gap = gaps.find((candidate) => candidate.kind === "gap");
  if (gap?.kind === "gap") {
    return { error: gap.error !== false, kind: "page", read: { cursor: gap, kind: "gap" } };
  }
  if (pendingCursor(pendingGap)) {
    return {
      error: pendingGap.error !== false,
      kind: "page",
      read: { cursor: pendingGap, kind: "pending" },
    };
  }
  if (top.kind === "unsupported" || (top.kind === "probe" && top.previous === "unsupported")) {
    return { kind: "unavailable" };
  }
  return hasTurns ? { disabled: true, kind: "waiting" } : undefined;
}

export function historyReadOut(
  { loadingGap, top }: AgentHistory,
  { cursor, kind }: HistoryPageRead
): boolean {
  return kind === "top" ? top.kind === "loading" : loadingGap?.before === cursor.before;
}

export function dueTopRead(history: AgentHistory): HistoryPageRead | undefined {
  const { run } = history;
  if (run?.top !== true || run.next === undefined) return undefined;
  const control = historyTopControl(history);
  return control?.kind === "page" && control.read.cursor.before === run.next
    ? control.read
    : undefined;
}

function runOf(
  run: HistoryRun | undefined,
  read: HistoryPageRead,
  press: HistoryPress | undefined
): HistoryRun {
  const { before } = read.cursor;
  if (press === undefined && run?.next === before) {
    const { pressed, retry, top } = run;
    return { pressed, read: new Set(run.read).add(before), retry, top };
  }
  return {
    pressed: press !== undefined,
    read: new Set([before]),
    retry: press !== undefined && read.kind !== "top" && read.cursor.error !== false,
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

function fillGaps(
  gaps: readonly HistoryGap[],
  { before, beforeTurnId, recordsBefore }: HistoryCursor,
  coverage: MessageCoverage | undefined,
  next: HistoryCursor | undefined,
  olderThroughResults: string | undefined,
  ownRead: boolean
): readonly HistoryGap[] {
  const error: GapError = ownRead && next === undefined ? "failed" : false;
  return gaps.flatMap<HistoryGap>((gap) => {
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
      return requested ? [{ ...gap, ...next, error }] : [gap];
    }

    const reachesUpperEdge =
      coveredUpper ||
      (requested &&
        beforeTurnId === undefined &&
        recordsBefore === undefined &&
        compareMessages(last, older) > 0);
    if (reachesUpperEdge && reachesLowerEdge) return [];
    if (reachesUpperEdge) {
      const edge = first.id === newer.id ? newer : first;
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
            : next === undefined
              ? "failed"
              : sameUnrequestedEdge && gap.kind === "gap" && next.before === gap.before && gap.error
        ),
      ];
    }
    if (compareMessages(last, older) <= 0) {
      return requested ? [{ ...gap, ...next, error }] : [gap];
    }

    const upper = requested ? { ...gap, ...next, error, older: last } : { ...gap, older: last };
    return reachesLowerEdge ? [upper] : [gapBetween(older, first, next), upper];
  });
}

export function acceptHistoryPage(
  { conversation, history }: HistoryTranscript,
  read: HistoryPageRead,
  frames: readonly unknown[],
  earlier: EarlierCursor,
  replay: number,
  supported?: boolean
): HistoryTranscript {
  const merged = mergeHistory(conversation, frames);
  const addedTurns = merged.messages !== conversation.messages;
  const replayCursor = history.replayEarlier?.cursor;
  const cursor =
    read.cursor.beforeTurnId === undefined &&
    read.cursor.recordsBefore !== undefined &&
    replayCursor?.recordsBefore === read.cursor.recordsBefore &&
    replayCursor.beforeTurnId !== undefined
      ? { ...read.cursor, beforeTurnId: replayCursor.beforeTurnId }
      : read.cursor;
  const { before } = cursor;
  const begun = history.run;
  const run =
    begun !== undefined && begun.next === undefined && begun.read.has(before)
      ? begun
      : runOf(begun, read, undefined);
  const nextBefore = typeof earlier === "string" && !run.read.has(earlier) ? earlier : undefined;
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
          recordsBefore: coverage === undefined ? cursor.recordsBefore : undefined,
        };
  const firstHeld = conversation.messages[0];
  const reachesFirst =
    firstHeld !== undefined && coverage !== undefined && reachesOlder(coverage, firstHeld);
  const failed: GapError = next === undefined ? "failed" : false;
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
    filled = [...filled, gapBetween(lastHeld, coverage.first, next ?? cursor, before, failed)];
    if (remaining?.older.id === lastHeld.id) remaining = undefined;
  }
  filled = withoutProvenGaps(filled, records.links);
  let { top } = history;
  const direct = directTop(top);
  const end = { kind: supported === false ? "unsupported" : "start" } as const;
  if (reachesFirst && exhausted) {
    top = end;
  } else if (read.kind === "top") {
    top = exhausted
      ? end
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
  return {
    conversation: merged,
    history: {
      ...history,
      gaps: filled,
      loadingGap: undefined,
      pages: history.pages + 1,
      pendingGap: remaining,
      run:
        nextBefore === undefined
          ? undefined
          : { ...run, next: nextBefore, top: run.top && !addedTurns },
      top,
      ...(records.links !== undefined && { predecessors: records.links }),
      recordAfterCursor: withRecordAfter(history.recordAfterCursor, nextBefore, records.first),
    },
  };
}

export function pageNeedsReplay(
  history: AgentHistory,
  read: HistoryPageRead,
  earlier: EarlierCursor
): boolean {
  const { run } = history;
  if (read.kind === "top" || run?.retry !== true) return false;
  return typeof earlier === "string" ? run.read.has(earlier) : read.cursor.error !== false;
}

export function rejectHistoryPage(
  history: AgentHistory,
  read: HistoryPageRead,
  noAnswer: boolean,
  replay: number,
  error: PageFailure = "failed"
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
            gap.kind === "gap" && gap.before === before ? { ...gap, error } : gap
          ),
          pendingGap: pendingGap?.before === before ? { ...pendingGap, error } : pendingGap,
        };
  const retryGap = noAnswer && (sharedGap?.error ?? false) !== false;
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
