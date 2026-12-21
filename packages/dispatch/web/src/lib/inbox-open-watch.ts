import {
  type BrowserDraws,
  DRAW_ATTRIBUTES,
  type Draw,
  type ElementPaint,
  FIRST_SCREEN_ELEMENT_WAIT_MS,
  type FrameSamples,
  failuresCollected,
  firstVisibleTarget,
  type InboxPaintHold,
  twoFrameBound,
  untilBound,
} from "./browser-timing-draws";
import {
  INBOX_OPEN_LATER_ATTRIBUTE,
  INBOX_OPEN_MISSING,
  inboxOpenDemanded,
  inboxOpenEnd,
  inboxOpenInView,
  inboxOpenLatestInsertion,
  inboxOpenPaintedAt,
  isInboxOpenIdentifier,
} from "./inbox-open-end";
import {
  type AmbiguousScroll,
  noteInsertions,
  type ReaderActs,
  watchReaderActs,
} from "./inbox-open-reader-watch";
import {
  type ElementTimingSupport,
  INBOX_ENTRY_CHECK,
  INBOX_OPEN_BODY_ATTRIBUTE,
  INBOX_OPEN_INCOMPLETE,
  INBOX_OPEN_NAMING_ATTRIBUTE,
  INBOX_OPEN_RECORD_LIMIT,
  type InboxEntryCheck,
  type InboxOpenIncomplete,
  type InboxOpenWatchRecord,
  type InboxTargetChange,
  inboxOpenRecordId,
  PRESS_LIMIT_MS,
  RENDER_SOURCE,
} from "./timing-contract";

/** At most `INBOX_OPEN_RECORD_LIMIT` of `items`, in their order, taken by rank, lowest first: the
 *  rank that does not fit whole gives its first and its latest. */
function keepRecords<T>(
  items: readonly T[],
  rank: (item: T) => number
): { kept: T[]; more: number } {
  const ranked = new Map<number, number[]>();
  items.forEach((item, index) => {
    const level = rank(item);
    const indices = ranked.get(level) ?? [];
    ranked.set(level, indices);
    indices.push(index);
  });
  const chosen: number[] = [];
  for (const level of [...ranked.keys()].sort((a, b) => a - b)) {
    const indices = ranked.get(level) ?? [];
    const room = INBOX_OPEN_RECORD_LIMIT - chosen.length;
    if (indices.length <= room) {
      chosen.push(...indices);
      continue;
    }
    const latest = Math.floor(room / 2);
    chosen.push(...indices.slice(0, room - latest), ...indices.slice(indices.length - latest));
    break;
  }
  chosen.sort((a, b) => a - b);
  return { kept: chosen.map((index) => items[index] as T), more: items.length - chosen.length };
}

// An inline style can hide, show or move a holder without any other counted change, and the names
// a result waits on settle by an attribute alone.
const INBOX_OPEN_ATTRIBUTES = [
  ...DRAW_ATTRIBUTES,
  INBOX_OPEN_BODY_ATTRIBUTE,
  INBOX_OPEN_NAMING_ATTRIBUTE,
  "style",
];
const INBOX_OPEN_BODIES = `[${INBOX_OPEN_BODY_ATTRIBUTE}]`;

/** Whether a pass stopped at each completion check keeps that part of the result from being shown,
 *  rather than only delaying the mark: a body still formatting, a picture still loading and a
 *  stand-in in view show less than the result will; a byline its registry may still rename, a
 *  body with no timed element in view and no body in view show, as far as the watch can tell,
 *  what the result will. */
const KEPT_VIEW: Readonly<Record<InboxOpenIncomplete, boolean>> = {
  [INBOX_OPEN_INCOMPLETE.pendingMarkdown]: true,
  [INBOX_OPEN_INCOMPLETE.pictureLoading]: true,
  [INBOX_OPEN_INCOMPLETE.laterShown]: true,
  [INBOX_OPEN_INCOMPLETE.namesPending]: false,
  [INBOX_OPEN_INCOMPLETE.bodyWithoutTarget]: false,
  [INBOX_OPEN_INCOMPLETE.noBody]: false,
  [INBOX_OPEN_INCOMPLETE.targetUnpainted]: false,
  [INBOX_OPEN_INCOMPLETE.nothingInView]: false,
};

/** Whether Chromium painted the entry's element out of view. Chromium makes no later entry for
 *  the same box, so such a paint never stands for the element coming into view. */
function paintedOutOfView(entry: ElementPaint): boolean {
  const rect = entry.intersectionRect;
  return rect !== undefined && (rect.width <= 0 || rect.height <= 0);
}

/** When anything came that could move the page's layout: a mutation or another change the watch
 *  noted, a scroll of any scroller (`scroller`), the page's own among them, or a resize of the
 *  window. */
interface Shift {
  readonly at: number;
  readonly scroller?: EventTarget;
}

/** An element of the open whose own entry Chromium painted out of view, observed from that
 *  entry's arrival: whether its latest intersection record showed it, and when each record that
 *  showed it after one that did not came, where it showed as recorded. Its first record never
 *  counts as entering: the element may have come into view before it was observed. */
interface Sighting {
  shown?: boolean;
  readonly entered: number[];
}

/** What an estimate's missed-paint record names: every entry from the press (`received`, the
 *  first `held` of them recorded by the press before the watch armed) with the check it stopped
 *  at, the target changes the watch saw, and the check its last pass stopped at, with the demanded
 *  elements in view that pass found once its first checks passed. */
interface Journal {
  readonly checks: Map<ElementPaint, InboxEntryCheck>;
  readonly received: ElementPaint[];
  readonly held: number;
  readonly changes: { at: number; change: InboxTargetChange; identifier: string }[];
  layoutFrom: number;
  last: { at: number; check: InboxOpenIncomplete; inView: readonly Element[] } | undefined;
}

/** What an Inbox open's watch reads and keeps from its arming to its end: the open it watches,
 *  the records its passes read, and where its last passes left the result. */
interface OpenWatch {
  readonly draws: BrowserDraws;
  readonly isCurrent: () => boolean;
  readonly since: number;
  readonly started: number;
  readonly root: ParentNode & Node;
  readonly selector: string;
  readonly prefix: string;
  readonly insertions: WeakMap<Node, number>;
  readonly acts: ReaderActs;
  /** The entries offered to the end rule, and those of them that are the open's own. */
  readonly offered: ElementPaint[];
  readonly offeredOwn: WeakSet<ElementPaint>;
  readonly shifts: Shift[];
  readonly sightings: Map<Element, Sighting>;
  readonly crossings: IntersectionObserver;
  readonly frames: FrameSamples;
  /** The end rule's reads of `insertions` and `frames`, made once for the watch: every pass hands
   *  them on. */
  readonly latestInsertion: (element: Element, moment: number) => number | undefined;
  readonly frameSampledAt: (time: number) => number | undefined;
  readonly journal: Journal;
  /** Whether the last completion pass found the result still drawing: a visible body's Markdown
   *  pending, a visible picture still loading, a stand-in for replies still to draw in view, or a
   *  byline in view whose session the agent registry has not settled. No frame bound is taken
   *  then, so the one-second wait for a native paint starts only once the result is drawn. */
  drawing: boolean;
  /** When a pass last found the result drawn after one that found it drawing: the one-second wait
   *  for its native paint counts from then. */
  drawnAt: number | undefined;
  /** The hold the last pass stopped at, until a pass gets past every hold; and the last hold so
   *  released with when, or, before any pass stopped at a hold, when a pass first got past them. */
  holding: InboxOpenIncomplete | undefined;
  released: { readonly at: number; readonly hold: InboxOpenIncomplete } | undefined;
}

function isOwn(prefix: string, identifier: string | null | undefined): identifier is string {
  return identifier?.startsWith(prefix) === true && identifier.length > prefix.length;
}

function recordId(open: OpenWatch, identifier: string): string {
  return inboxOpenRecordId(open.prefix, identifier);
}

function msFromPress(open: OpenWatch, at: number): number {
  return Math.round((at - open.started) * 10) / 10;
}

function noteLayoutChange(open: OpenWatch): void {
  open.draws.noteLayoutChange();
  open.shifts.push({ at: performance.now() });
}

/** Whether the element of `record`, which says it intersects, showed in the frame the record
 *  was made in. Its box can reach into the view while its words lie outside it, so its words
 *  are read as the record arrives, which says what that frame showed only where nothing that
 *  could move the layout came since the record and the box stands where the record found it:
 *  a scroll's own event comes only at a later frame, so a scroll since shows as a moved box. */
function shownAsRecorded(open: OpenWatch, record: IntersectionObserverEntry): boolean {
  const { target } = record;
  const moved = open.shifts.some(
    ({ at, scroller }) =>
      at > record.time && (!(scroller instanceof Node) || scroller.contains(target))
  );
  if (moved) return false;
  const box = target.getBoundingClientRect();
  const was = record.boundingClientRect;
  return (
    box.left === was.left &&
    box.top === was.top &&
    box.width === was.width &&
    box.height === was.height &&
    inboxOpenInView(target)
  );
}

function noteCrossings(open: OpenWatch, records: readonly IntersectionObserverEntry[]): void {
  for (const record of records) {
    const sighting = open.sightings.get(record.target);
    if (sighting === undefined) continue;
    // A box that touches the view's edge intersects with no area, and shows nothing.
    const { height, width } = record.intersectionRect;
    const shown = record.isIntersecting && width > 0 && height > 0;
    if (shown && sighting.shown === false && shownAsRecorded(open, record)) {
      sighting.entered.push(record.time);
    }
    sighting.shown = shown;
  }
}

/** When the frame holding `time` was sampled: the latest time at or before it at which the watch's
 *  frame callback ran. */
function frameAt(frames: FrameSamples, time: number): number | undefined {
  for (let index = frames.at.length - 1; index >= 0; index--) {
    const at = frames.at[index] as number;
    if (at <= time) return at;
  }
}

function endAt(open: OpenWatch, moment: number, inView: readonly Element[]) {
  noteCrossings(open, open.crossings.takeRecords());
  return inboxOpenEnd({
    enteredView: (element, after, until) =>
      open.sightings.get(element)?.entered.find((at) => at > after && at <= until),
    entries: open.offered,
    frameSampledAt: open.frameSampledAt,
    inView,
    latestInsertion: open.latestInsertion,
    moment,
    prefix: open.prefix,
    // A scroll the watch could not tell from the page's may be the reader's.
    readerActed: (element, from, to) =>
      open.acts.log.some(
        ({ at, scroller }) =>
          at > from && at <= to && (!(scroller instanceof Node) || scroller.contains(element))
      ),
  });
}

function targetsIn(prefix: string, node: Node): string[] {
  if (!(node instanceof Element)) return [];
  const found: string[] = [];
  const identifier = node.getAttribute("elementtiming");
  if (isOwn(prefix, identifier)) found.push(identifier);
  if (node.childElementCount === 0) return found;
  for (const element of node.querySelectorAll("[elementtiming]")) {
    const inside = element.getAttribute("elementtiming");
    if (isOwn(prefix, inside)) found.push(inside);
  }
  return found;
}

function noteChanges(open: OpenWatch, records: readonly MutationRecord[]): void {
  const { prefix } = open;
  const at = performance.now();
  const note = (change: InboxTargetChange, identifier: string) =>
    open.journal.changes.push({ at, change, identifier });
  // An identifier's value after one record is its value before the next record of the same
  // element, and its current value after the last.
  const after = new Map<MutationRecord, string | null>();
  const before = new Map<Node, string | null>();
  for (let index = records.length - 1; index >= 0; index--) {
    const record = records[index];
    if (record?.attributeName !== "elementtiming" || !(record.target instanceof Element)) {
      continue;
    }
    const value = before.has(record.target)
      ? (before.get(record.target) ?? null)
      : record.target.getAttribute("elementtiming");
    after.set(record, value);
    before.set(record.target, record.oldValue);
  }
  for (const record of records) {
    if (record.type === "childList") {
      for (const node of record.addedNodes) {
        for (const id of targetsIn(prefix, node)) note("added", id);
      }
      for (const node of record.removedNodes) {
        for (const id of targetsIn(prefix, node)) note("removed", id);
      }
      continue;
    }
    if (!after.has(record)) continue;
    const was = isOwn(prefix, record.oldValue) ? record.oldValue : undefined;
    const value = after.get(record);
    const now = isOwn(prefix, value) ? value : undefined;
    if (was === now) continue;
    if (was !== undefined) note("untagged", was);
    if (now !== undefined) note("tagged", now);
  }
}

function laterInView(open: OpenWatch): boolean {
  for (const later of open.root.querySelectorAll(`[${INBOX_OPEN_LATER_ATTRIBUTE}]`)) {
    if (later.closest(open.selector) !== null && inboxOpenInView(later)) return true;
  }
  return false;
}

function namesPending(open: OpenWatch): boolean {
  for (const byline of open.root.querySelectorAll(`[${INBOX_OPEN_NAMING_ATTRIBUTE}]`)) {
    if (byline.closest(open.selector) !== null && inboxOpenInView(byline)) return true;
  }
  return false;
}

function stopAt(open: OpenWatch, check: InboxOpenIncomplete, inView: readonly Element[]): false {
  const at = performance.now();
  open.journal.last = { at, check, inView };
  // A pass that stops at a body before it reaches the stand-ins or the bylines still finds the
  // result drawing while a stand-in, or a byline the registry has not settled, is in view: that
  // is the hold that keeps the result from being complete.
  const body =
    check === INBOX_OPEN_INCOMPLETE.bodyWithoutTarget || check === INBOX_OPEN_INCOMPLETE.noBody;
  const hold =
    body && laterInView(open)
      ? INBOX_OPEN_INCOMPLETE.laterShown
      : body && namesPending(open)
        ? INBOX_OPEN_INCOMPLETE.namesPending
        : check;
  if (
    hold !== INBOX_OPEN_INCOMPLETE.targetUnpainted &&
    hold !== INBOX_OPEN_INCOMPLETE.nothingInView
  ) {
    open.holding = hold;
  }
  const wasDrawing = open.drawing;
  open.drawing =
    hold === INBOX_OPEN_INCOMPLETE.pendingMarkdown ||
    hold === INBOX_OPEN_INCOMPLETE.pictureLoading ||
    hold === INBOX_OPEN_INCOMPLETE.laterShown ||
    hold === INBOX_OPEN_INCOMPLETE.namesPending;
  if (wasDrawing && !open.drawing) open.drawnAt = at;
  return false;
}

/** The end of a pass that found the result complete and painted, with the record of the
 *  elements the end rule credited with the frame that moved them into view; false where the pass
 *  stopped at a check (`stopAt`). */
function completeContent(
  open: OpenWatch
): { draw: Draw; record: InboxOpenWatchRecord | undefined } | false {
  const { root, selector } = open;
  const at = performance.now();
  // Each visibility read lays the page out, so a body's answer is kept for this pass and an
  // element in a body that is not shown takes none of its own, but for a picture still loading
  // or words still formatting, which a body's box does not show: a long thread holds thousands of
  // tagged elements, nearly all of them below the fold.
  const shown = new Map<Element, boolean>();
  const bodyShown = (body: Element): boolean => {
    let answer = shown.get(body);
    if (answer === undefined) {
      answer = body.closest(selector) !== null && inboxOpenInView(body);
      shown.set(body, answer);
    }
    return answer;
  };
  const witnesses: Element[] = [];
  const inView: Element[] = [];
  for (const element of root.querySelectorAll("[elementtiming]")) {
    const identifier = element.getAttribute("elementtiming");
    if (
      identifier === null ||
      !isInboxOpenIdentifier(identifier) ||
      element.closest(selector) === null
    ) {
      continue;
    }
    // Chromium makes no entry for an image until it has fully loaded, though its box can
    // stand on the page from its first byte, at no size where nothing sizes it, so a picture
    // still loading holds where its box lies in view; a failed load ends the wait as a loaded
    // one does. Words still formatting are no different: a body or a part of one waiting for
    // its engine stands empty, at no size, until it is drawn.
    const loading = element instanceof HTMLImageElement && !element.complete;
    const pending = element.closest("[data-markdown-pending]") !== null;
    const body = element.closest(INBOX_OPEN_BODIES);
    if (
      loading || pending
        ? !inboxOpenInView(element, "placed")
        : (body !== null && !bodyShown(body)) || !inboxOpenInView(element)
    ) {
      continue;
    }
    if (pending) return stopAt(open, INBOX_OPEN_INCOMPLETE.pendingMarkdown, []);
    if (loading) return stopAt(open, INBOX_OPEN_INCOMPLETE.pictureLoading, []);
    if (isOwn(open.prefix, identifier)) witnesses.push(element);
    if (inboxOpenDemanded(element)) inView.push(element);
  }
  // A visible body can precede the final text that Chromium is allowed to time. A body's box
  // can reach into view above its first line, where Chromium paints nothing of it, so a body
  // with no element carrying the open's identifier in view counts only where any of its words
  // or pictures is in view.
  const showsContent = (body: Element): boolean => {
    for (const element of [body, ...body.querySelectorAll("*")]) {
      if (inboxOpenInView(element) && inboxOpenDemanded(element)) return true;
    }
    return false;
  };
  let bodies = 0;
  let unwitnessed = false;
  for (const body of root.querySelectorAll(INBOX_OPEN_BODIES)) {
    if (body.closest(selector) === null) continue;
    // A body still formatting, or a part of one, holds where it is placed in view, whatever its
    // size: one waiting for its engine stands empty, at no size, until it is drawn.
    if (body.closest("[data-markdown-pending]") !== null && inboxOpenInView(body, "placed")) {
      return stopAt(open, INBOX_OPEN_INCOMPLETE.pendingMarkdown, inView);
    }
    for (const pending of body.querySelectorAll("[data-markdown-pending]")) {
      if (inboxOpenInView(pending, "placed")) {
        return stopAt(open, INBOX_OPEN_INCOMPLETE.pendingMarkdown, inView);
      }
    }
    if (!bodyShown(body)) continue;
    if (witnesses.some((witness) => body.contains(witness))) {
      bodies++;
    } else if (showsContent(body)) {
      bodies++;
      unwitnessed = true;
    }
  }
  if (unwitnessed) return stopAt(open, INBOX_OPEN_INCOMPLETE.bodyWithoutTarget, inView);
  if (bodies === 0) return stopAt(open, INBOX_OPEN_INCOMPLETE.noBody, inView);
  if (laterInView(open)) return stopAt(open, INBOX_OPEN_INCOMPLETE.laterShown, inView);
  // The bodies may all have painted, and a byline in view beside them still change its name or
  // its state mark once the registry settles; their paints are kept meanwhile.
  if (namesPending(open)) return stopAt(open, INBOX_OPEN_INCOMPLETE.namesPending, inView);
  if (open.holding !== undefined) {
    open.released = { at, hold: open.holding };
    open.holding = undefined;
  }
  open.released ??= { at, hold: INBOX_OPEN_INCOMPLETE.targetUnpainted };
  const answer = endAt(open, at, inView);
  if ("reason" in answer) return stopAt(open, INBOX_OPEN_INCOMPLETE.nothingInView, inView);
  if (!("end" in answer)) return stopAt(open, INBOX_OPEN_INCOMPLETE.targetUnpainted, inView);
  const moved = keepRecords(answer.credited, () => 0);
  return {
    draw: { at: answer.end, context: { render_source: RENDER_SOURCE.element } },
    record:
      moved.kept.length === 0
        ? undefined
        : {
            moved_into_view: moved.kept.map(({ element, enteredAt, entry }) => ({
              entered_ms: msFromPress(open, enteredAt),
              id: recordId(open, element.getAttribute("elementtiming") ?? ""),
              paint_id: recordId(open, entry.identifier),
              render_ms: msFromPress(open, entry.renderTime),
            })),
            ...(moved.more > 0 ? { moved_into_view_more: moved.more } : {}),
          },
  };
}

/** The first check `entry` fails, in the order the watch makes them; none for a paint of the
 *  result that the end rule may take. */
function rejection(open: OpenWatch, entry: ElementPaint): InboxEntryCheck | undefined {
  const { element, renderTime } = entry;
  if (!open.isCurrent()) return INBOX_ENTRY_CHECK.notCurrent;
  if (!Number.isFinite(renderTime)) return INBOX_ENTRY_CHECK.noRenderTime;
  // An Inbox open's prefix names its selection, minted at its press, so its result's paint can
  // come between the press and the commit that armed this watch.
  if (renderTime <= open.started) return INBOX_ENTRY_CHECK.beforeCommit;
  if (!element?.isConnected) {
    return element ? INBOX_ENTRY_CHECK.disconnected : INBOX_ENTRY_CHECK.noElement;
  }
  if (!open.root.contains(element)) return INBOX_ENTRY_CHECK.outsideRoot;
  if (element.closest(open.selector) === null) return INBOX_ENTRY_CHECK.outsideResult;
  if (!isOwn(open.prefix, entry.identifier)) return INBOX_ENTRY_CHECK.otherIdentifier;
  if (entry.identifier !== element.getAttribute("elementtiming")) {
    return INBOX_ENTRY_CHECK.identifierChanged;
  }
  if (renderTime > performance.now()) return INBOX_ENTRY_CHECK.afterNow;
  if (renderTime - open.started >= PRESS_LIMIT_MS) return INBOX_ENTRY_CHECK.pastBound;
}

/** What the end rule made of an entry of the open's own, judged at the last pass. */
function judged(
  open: OpenWatch,
  entry: ElementPaint,
  held: boolean,
  moment: number
): InboxEntryCheck {
  if (!open.offeredOwn.has(entry)) return INBOX_ENTRY_CHECK.unjudged;
  const inserted = entry.element === null ? undefined : open.latestInsertion(entry.element, moment);
  if (inserted !== undefined && inboxOpenPaintedAt(entry) <= inserted) {
    return INBOX_ENTRY_CHECK.beforeInsertion;
  }
  if (paintedOutOfView(entry)) {
    return held ? INBOX_ENTRY_CHECK.clippedEarlier : INBOX_ENTRY_CHECK.notVisible;
  }
  return INBOX_ENTRY_CHECK.accepted;
}

function missedPaint(open: OpenWatch): InboxOpenWatchRecord | undefined {
  const { acts, journal } = open;
  const last = journal.last;
  if (last === undefined) return;
  const now = performance.now();
  const checks: Partial<Record<InboxEntryCheck, number>> = {};
  const received = journal.received.map((entry, index) => {
    const held = index < journal.held;
    const check = journal.checks.get(entry) ?? judged(open, entry, held, last.at);
    checks[check] = (checks[check] ?? 0) + 1;
    return { check, entry, held };
  });
  const entries = keepRecords(received, ({ check, entry }) =>
    !isOwn(open.prefix, entry.identifier) ? 2 : check === INBOX_ENTRY_CHECK.accepted ? 1 : 0
  );
  const answer = endAt(open, last.at, last.inView);
  const missing = "end" in answer ? [] : answer.missing;
  const unpainted = keepRecords(
    missing.map(({ element }) => recordId(open, element.getAttribute("elementtiming") ?? "")),
    () => 0
  );
  const movedUnpainted = keepRecords(
    missing.flatMap(({ element, reason }) =>
      reason === INBOX_OPEN_MISSING.movedUnpainted
        ? [recordId(open, element.getAttribute("elementtiming") ?? "")]
        : []
    ),
    () => 0
  );
  // When Chromium last painted each element in view out of view since it was last put into
  // the page. It makes no later entry for such an element, so only an act after that paint can
  // have brought the element into view: the reader's latest own scroll before the last pass of
  // a scroller around the element, the latest such scroll the watch could not tell from the
  // page's, and the reader's latest resize of the window. Where no act of a kind came after
  // such a paint, the record keeps the latest that came before, marked as explaining nothing.
  const paintedOut = new Map<Element, number>();
  for (const { element, reason } of missing) {
    if (reason === INBOX_OPEN_MISSING.paintedOutOfView) {
      paintedOut.set(element, Number.NEGATIVE_INFINITY);
    }
  }
  for (const entry of open.offered) {
    const { element } = entry;
    if (element === null || !open.offeredOwn.has(entry) || !paintedOutOfView(entry)) continue;
    const at = paintedOut.get(element);
    if (at === undefined) continue;
    const inserted = open.latestInsertion(element, last.at);
    const paintedAt = inboxOpenPaintedAt(entry);
    if (inserted !== undefined && paintedAt <= inserted) continue;
    if (paintedAt > at) paintedOut.set(element, paintedAt);
  }
  type Kept<A> = { readonly act: A; readonly beforePaint: boolean };
  const keep = <A extends { readonly at: number }>(
    kept: Kept<A> | undefined,
    act: A,
    paintedAt: number
  ): Kept<A> | undefined => {
    if (act.at > last.at) return kept;
    const beforePaint = act.at <= paintedAt;
    if (kept === undefined || (kept.beforePaint && !beforePaint)) return { act, beforePaint };
    return kept.beforePaint === beforePaint && act.at > kept.act.at ? { act, beforePaint } : kept;
  };
  let scrolled: Kept<{ readonly at: number }> | undefined;
  let ambiguous: Kept<AmbiguousScroll> | undefined;
  let resized: Kept<{ readonly at: number }> | undefined;
  for (const [element, paintedAt] of paintedOut) {
    if (acts.resize.at !== undefined) {
      resized = keep(resized, { at: acts.resize.at }, paintedAt);
    }
    for (const [scroller, at] of acts.scrolls) {
      if (scroller instanceof Node && !scroller.contains(element)) continue;
      scrolled = keep(scrolled, { at }, paintedAt);
    }
    for (const [scroller, scroll] of acts.ambiguous) {
      if (scroller instanceof Node && !scroller.contains(element)) continue;
      ambiguous = keep(ambiguous, scroll, paintedAt);
    }
  }
  const actRecord = ({ act, beforePaint }: Kept<{ readonly at: number }>) => ({
    at_ms: msFromPress(open, act.at),
    ...(beforePaint ? { before_paint: true as const } : {}),
  });
  const bound =
    open.holding !== undefined
      ? { at: now, hold: open.holding }
      : (open.released ?? { at: now, hold: INBOX_OPEN_INCOMPLETE.targetUnpainted });
  const changes = keepRecords(journal.changes, () => 0);
  const record = {
    changes: changes.kept.map(({ at, change, identifier }) => ({
      at_ms: msFromPress(open, at),
      change,
      id: recordId(open, identifier),
    })),
    ...(changes.more > 0 ? { changes_more: changes.more } : {}),
    checked_ms: msFromPress(open, last.at),
    checks,
    commit_ms: msFromPress(open, open.since),
    entries: entries.kept.map(({ check, entry, held }) => ({
      ...(held ? { before_watch: true as const } : {}),
      check,
      id: recordId(open, entry.identifier),
      ...(Number.isFinite(entry.renderTime)
        ? { render_ms: msFromPress(open, entry.renderTime) }
        : {}),
    })),
    ...(entries.more > 0 ? { entries_more: entries.more } : {}),
    incomplete: last.check,
    layout_changes: open.draws.layoutChanges - journal.layoutFrom,
    lower_bound: {
      hold: bound.hold,
      kept_view: KEPT_VIEW[bound.hold],
      ms: msFromPress(open, bound.at),
    },
    ...(ambiguous === undefined
      ? {}
      : { ambiguous_scroll: { ...actRecord(ambiguous), limit: ambiguous.act.limit } }),
    ...(resized === undefined ? {} : { reader_resize: actRecord(resized) }),
    ...(scrolled === undefined ? {} : { reader_scroll: actRecord(scrolled) }),
    targets: last.inView.length,
    unpainted: unpainted.kept,
    ...(unpainted.more > 0 ? { unpainted_more: unpainted.more } : {}),
    ...(movedUnpainted.kept.length > 0 ? { moved_unpainted: movedUnpainted.kept } : {}),
    ...(movedUnpainted.more > 0 ? { moved_unpainted_more: movedUnpainted.more } : {}),
  };
  return { missed_paint: record };
}

/** Chromium can deliver the Inbox's body paints after the frames that estimated its draw.
 *  An Inbox open ends at a native paint only while the Inbox keeps three premises this code
 *  cannot check: each box of the result that holds words of its own carries its owner's tag,
 *  no result fades in from opacity 0, and the Inbox loads no web font. Break one and the watch
 *  awaits no entry for those words, or Chromium makes none in time (it records nothing painted
 *  at opacity 0 or before its font), so the open ends early or at a frame estimate. A watch that
 *  took its frame estimate ends the open at that estimate when it stops, because the open is no
 *  longer current (`isCurrent`) or by the cancel it returns, whose `ends` says the open ends with
 *  the watch; `done` then gets the estimate though the open is no longer current. Only a watch
 *  whose result draws again and whose open goes on leaves the open to what comes after it. The
 *  cancel stops a watch still running, and says whether it did. */
export function waitForInboxOpen(
  draws: BrowserDraws,
  isCurrent: () => boolean,
  since: number,
  root: ParentNode & Node,
  selector: string,
  done: (draw: Draw, estimateAt?: number, record?: InboxOpenWatchRecord) => void,
  {
    started = since,
    stopped,
    watchScroll = false,
    inboxOpen,
  }: {
    started?: number;
    stopped: () => void;
    watchScroll?: boolean;
    inboxOpen: {
      readonly support: ElementTimingSupport;
      readonly identifierPrefix: string;
      readonly estimated: () => void;
      /** Ends the open as over its bound: its result was still incomplete there. */
      readonly overBound: () => void;
      /** What the open's press has recorded since the press. */
      readonly held?: InboxPaintHold;
    };
  }
): (ends?: boolean) => boolean {
  let frameBound: Draw | undefined;
  let painted = false;
  // The end rule reads when each element was put into the page and the entries this watch was
  // offered, from the press where the press holds the page, else from this arming; it and a
  // missed paint's record read the reader's own scrolls and resizes, and the scrolls the watch
  // could not tell from the page's.
  const insertions = inboxOpen.held?.insertions ?? new WeakMap<Node, number>();
  const held = inboxOpen.held;
  const acts: ReaderActs =
    held === undefined
      ? { ambiguous: new Map(), log: [], resize: {}, scrolls: new Map() }
      : {
          ambiguous: held.ambiguousScrolls,
          log: held.readerActLog,
          resize: held.readerResize,
          scrolls: held.readerScrolls,
        };
  const readerActs = held !== undefined ? undefined : watchReaderActs(root, acts);
  const sampleColumns = held?.sampleColumns ?? readerActs?.sampleColumns;
  const sightings = new Map<Element, Sighting>();
  const crossings = new IntersectionObserver((records) => {
    noteCrossings(open, records);
    watch.queue();
  });
  // While an element is observed the watch takes a callback in every frame, so the frame of its
  // entering-view record is one whose callback time the watch holds.
  const frames: FrameSamples = { at: [], every: () => sightings.size > 0 };
  const open: OpenWatch = {
    acts,
    crossings,
    drawing: false,
    drawnAt: undefined,
    draws,
    frameSampledAt: (time) => frameAt(frames, time),
    frames,
    holding: undefined,
    insertions,
    isCurrent,
    journal: {
      changes: [],
      checks: new Map(),
      held: inboxOpen.held?.entries.length ?? 0,
      last: undefined,
      layoutFrom: 0,
      received: [...(inboxOpen.held?.entries ?? [])],
    },
    latestInsertion: (element, moment) =>
      inboxOpenLatestInsertion(element, (node) => insertions.get(node), moment),
    offered: [],
    offeredOwn: new WeakSet(),
    prefix: inboxOpen.identifierPrefix,
    released: undefined,
    root,
    selector,
    shifts: [],
    sightings,
    since,
    started,
  };
  const scrollShifted = (event: Event) => {
    if (event.target !== null) open.shifts.push({ at: performance.now(), scroller: event.target });
  };
  const resizeShifted = () => {
    open.shifts.push({ at: performance.now() });
  };
  const pageChanged = () => {
    noteLayoutChange(open);
    watch.queue();
  };
  const inResult = (target: EventTarget | null) =>
    target instanceof Element &&
    (target.closest(selector) !== null || target.querySelector(selector) !== null);
  // A picture ending its load either way, or an opacity or visibility that a transition or an
  // animation ends, changes what the result shows with no mutation or scroll.
  const loaded = (event: Event) => {
    if (event.target instanceof HTMLImageElement && inResult(event.target)) pageChanged();
  };
  const restyled = (event: Event) => {
    const property = "propertyName" in event ? event.propertyName : undefined;
    if (
      (property === undefined || property === "opacity" || property === "visibility") &&
      inResult(event.target)
    ) {
      pageChanged();
    }
  };
  const finish = (): boolean => {
    if (!watch.stop()) return false;
    clearTimeout(timeout);
    root.removeEventListener("load", loaded, true);
    root.removeEventListener("error", loaded, true);
    root.removeEventListener("transitionend", restyled, true);
    root.removeEventListener("animationend", restyled, true);
    window.removeEventListener("scroll", scrollShifted, true);
    window.removeEventListener("resize", resizeShifted);
    crossings.disconnect();
    readerActs?.stop();
    stopped();
    return true;
  };
  const output = (draw: Draw, record?: InboxOpenWatchRecord) => {
    if (finish()) done(draw, frameBound?.at, record);
  };
  const complete = (): boolean => {
    const end = completeContent(open);
    if (end === false) return false;
    output(end.draw, end.record);
    return true;
  };
  /** Ends the open at the watch's estimate where it took one, with the record of why no native
   *  paint ended it where that record can be made: the result was then complete but for its
   *  native paint. A result drawing again since ends there only where the open ends with the watch
   *  (`ends`, or the open no longer current), its record naming the hold still holding, which
   *  bounds it below at this moment as staying would; while the open goes on, the redrawn result's
   *  own end is still to come. Says whether it ended the open. */
  const endAtEstimate = (ends = false): boolean => {
    const draw = frameBound;
    if (draw === undefined || !draws.isWatching(receive)) return false;
    if (open.drawing && !ends && isCurrent()) return false;
    const { attempt, rethrow } = failuresCollected("An Inbox open's missed-paint record failed");
    let missed: InboxOpenWatchRecord | undefined;
    attempt(() => {
      missed = missedPaint(open);
    });
    output(draw, missed);
    rethrow();
    return true;
  };
  const drawn = (entry: ElementPaint) => {
    const check = rejection(open, entry);
    if (check !== undefined) open.journal.checks.set(entry, check);
    // Another selection's entry goes to the end rule too, which never counts it and names it as
    // the reason an element of that selection in view has no valid entry.
    if (check !== undefined && check !== INBOX_ENTRY_CHECK.otherIdentifier) return;
    open.offered.push(entry);
    // The content is checked once the batch has passed, not per entry: Chromium hands over a
    // long thread's paints in batches of thousands.
    painted = true;
    if (check !== undefined) return;
    open.offeredOwn.add(entry);
    const { element } = entry;
    if (element !== null && paintedOutOfView(entry) && !sightings.has(element)) {
      sightings.set(element, { entered: [] });
      crossings.observe(element);
      watch.nextFrame();
    }
  };
  const bound = twoFrameBound(since);
  const sample = () => {
    if (!isCurrent()) {
      if (endAtEstimate()) return;
      // A frame can come before the bound's timer: past the bound, the open ends over it.
      if (finish() && untilBound(started) === 0) inboxOpen.overBound();
      return;
    }
    sampleColumns?.();
    if (complete() || frameBound !== undefined || open.drawing) return;
    const target = firstVisibleTarget(root, selector);
    const draw = bound(target, performance.now(), watch.queue);
    if (draw === undefined) return;
    // The pass's own layout can carry the clock to the bound after its frame was read in time. An
    // estimate there is no time the reader can use, so the open ends over its bound.
    if (draw.at - started >= PRESS_LIMIT_MS) {
      finish();
      inboxOpen.overBound();
      return;
    }
    if (inboxOpen.support !== "supported") {
      // An estimate where support is unknown is a missing observation, which carries its lower
      // bound; one where Element Timing is unsupported is unknown time.
      output(draw, inboxOpen.support === "unknown" ? missedPaint(open) : undefined);
      return;
    }
    frameBound = draw;
    const waitNative = (wait: number) => {
      clearTimeout(timeout);
      timeout = setTimeout(() => {
        // A watcher's failure must not leave this open without its answer.
        const { attempt, rethrow } = failuresCollected("An Inbox open's native wait failed");
        // Entries the browser made and has not delivered yet can still complete the open:
        // nothing else drains them before the estimate ends the watch.
        attempt(() => draws.flush());
        let decided = false;
        attempt(() => {
          decided = true;
          if (!isCurrent()) {
            if (!endAtEstimate()) finish();
            return;
          }
          decided = false;
          // A change no watch counted can have completed the result, or set it drawing again,
          // since the last pass, so this pass decides. A result still drawing, or drawn again
          // less than the wait ago, waits until a whole wait has passed since it was drawn, up
          // to the open's bound.
          if (complete()) {
            decided = true;
            return;
          }
          const left = untilBound(started);
          const since = open.drawing
            ? performance.now()
            : (open.drawnAt ?? Number.NEGATIVE_INFINITY);
          const more = since + FIRST_SCREEN_ELEMENT_WAIT_MS - performance.now();
          if (more > 0 && left > 0) {
            waitNative(Math.min(more, left));
            watch.queue();
          } else if (open.drawing) {
            // A result still incomplete at the open's bound (a body pending, a picture loading,
            // a stand-in in view, names unsettled) is a late-content run, never an estimate: an
            // estimate stands for a completed result whose native paint went unobserved.
            finish();
            inboxOpen.overBound();
          } else {
            endAtEstimate();
          }
          decided = true;
        });
        // An open whose decision failed still ends: a completed result at its estimate, with its
        // missed paint where that record can still be made, one still drawing at the open's bound.
        if (!decided && isCurrent()) {
          attempt(() => {
            if (endAtEstimate()) return;
            const left = untilBound(started);
            if (left > 0) {
              waitNative(Math.min(FIRST_SCREEN_ELEMENT_WAIT_MS, left));
            } else if (finish()) {
              inboxOpen.overBound();
            }
          });
        }
        rethrow();
      }, wait);
    };
    waitNative(FIRST_SCREEN_ELEMENT_WAIT_MS);
    inboxOpen.estimated();
  };
  const receive = (entry: ElementPaint) => {
    open.journal.received.push(entry);
    drawn(entry);
  };
  const watch = draws.watchFrames({
    attributeFilter: INBOX_OPEN_ATTRIBUTES,
    drawn: receive,
    frames,
    onMutation: (records) => {
      noteLayoutChange(open);
      noteChanges(open, records);
      noteInsertions(records, insertions);
    },
    root,
    sample,
    settled: () => {
      if (!painted) return;
      painted = false;
      complete();
    },
    watchScroll,
  });
  // At the open's bound a watch with no answer yet ends the open over its bound: an earlier
  // watch's estimate can have cancelled the press's own bound, so this watch sends that mark.
  let timeout = setTimeout(() => {
    if (finish()) inboxOpen.overBound();
  }, untilBound(started));
  // The page may have changed while no watch observed it.
  noteLayoutChange(open);
  open.journal.layoutFrom = draws.layoutChanges;
  root.addEventListener("load", loaded, true);
  root.addEventListener("error", loaded, true);
  root.addEventListener("transitionend", restyled, true);
  root.addEventListener("animationend", restyled, true);
  window.addEventListener("scroll", scrollShifted, { capture: true, passive: true });
  window.addEventListener("resize", resizeShifted);
  // A scroll heard before this watch's first frame answers what the commit that armed it drew,
  // and where that commit's own effects then put the column: they run after this one.
  sampleColumns?.();
  queueMicrotask(() => sampleColumns?.());
  // No completion runs synchronously from replay: the first sample judges completeness, once
  // the caller has the watch's cancel handle. All live checks apply.
  for (const entry of inboxOpen.held?.entries ?? []) drawn(entry);
  return (ends = false) => endAtEstimate(ends) || finish();
}
