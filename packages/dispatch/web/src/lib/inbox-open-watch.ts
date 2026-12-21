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

/** Chromium can deliver the Inbox's body paints after the frames that estimated its draw.
 *  An Inbox open ends at a native paint only while the Inbox keeps three premises this code
 *  cannot check: each box of the result that holds words of its own carries its owner's tag,
 *  no result fades in from opacity 0, and the Inbox loads no web font. Break one and the watch
 *  awaits no entry for those words, or Chromium makes none in time (it records nothing painted
 *  at opacity 0 or before its font), so the open ends early or at a frame estimate. The cancel it
 *  returns stops a watch still running, and says whether it did. */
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
): () => boolean {
  let frameBound: Draw | undefined;
  let painted = false;
  const own = (identifier: string | null | undefined): identifier is string =>
    identifier?.startsWith(inboxOpen.identifierPrefix) === true &&
    identifier.length > inboxOpen.identifierPrefix.length;
  const id = (identifier: string) => inboxOpenRecordId(inboxOpen.identifierPrefix, identifier);
  const ms = (at: number) => Math.round((at - started) * 10) / 10;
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
  const offered: ElementPaint[] = [];
  const offeredOwn = new WeakSet<ElementPaint>();
  const latestInsertion = (element: Element, moment: number) =>
    inboxOpenLatestInsertion(element, (node) => insertions.get(node), moment);
  // When anything came that could move the page's layout: a mutation or another change the watch
  // noted, a scroll of any scroller (`scroller`), the page's own among them, or a resize of the
  // window.
  const shifts: { readonly at: number; readonly scroller?: EventTarget }[] = [];
  const noteLayoutChange = () => {
    draws.noteLayoutChange();
    shifts.push({ at: performance.now() });
  };
  const scrollShifted = (event: Event) => {
    if (event.target !== null) shifts.push({ at: performance.now(), scroller: event.target });
  };
  const resizeShifted = () => {
    shifts.push({ at: performance.now() });
  };
  /** Whether the element of `record`, which says it intersects, showed in the frame the record
   *  was made in. Its box can reach into the view while its words lie outside it, so its words
   *  are read as the record arrives, which says what that frame showed only where nothing that
   *  could move the layout came since the record and the box stands where the record found it:
   *  a scroll's own event comes only at a later frame, so a scroll since shows as a moved box. */
  const shownAsRecorded = (record: IntersectionObserverEntry): boolean => {
    const { target } = record;
    const moved = shifts.some(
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
  };
  // Each element of the open whose own entry Chromium painted out of view, observed from that
  // entry's arrival: whether its latest intersection record showed it, and when each record that
  // showed it after one that did not came, where it showed as recorded. Its first record never
  // counts as entering: the element may have come into view before it was observed.
  const sightings = new Map<Element, { shown?: boolean; readonly entered: number[] }>();
  const noteCrossings = (records: readonly IntersectionObserverEntry[]) => {
    for (const record of records) {
      const sighting = sightings.get(record.target);
      if (sighting === undefined) continue;
      // A box that touches the view's edge intersects with no area, and shows nothing.
      const { height, width } = record.intersectionRect;
      const shown = record.isIntersecting && width > 0 && height > 0;
      if (shown && sighting.shown === false && shownAsRecorded(record)) {
        sighting.entered.push(record.time);
      }
      sighting.shown = shown;
    }
  };
  const crossings = new IntersectionObserver((records) => {
    noteCrossings(records);
    watch.queue();
  });
  // While an element is observed the watch takes a callback in every frame, so the frame of its
  // entering-view record is one whose callback time the watch holds.
  const frames: FrameSamples = { at: [], every: () => sightings.size > 0 };
  const frameSampledAt = (time: number): number | undefined => {
    for (let index = frames.at.length - 1; index >= 0; index--) {
      const at = frames.at[index] as number;
      if (at <= time) return at;
    }
  };
  const endAt = (moment: number, inView: readonly Element[]) => {
    noteCrossings(crossings.takeRecords());
    return inboxOpenEnd({
      enteredView: (element, after, until) =>
        sightings.get(element)?.entered.find((at) => at > after && at <= until),
      entries: offered,
      frameSampledAt,
      inView,
      latestInsertion,
      moment,
      prefix: inboxOpen.identifierPrefix,
      // A scroll the watch could not tell from the page's may be the reader's.
      readerActed: (element, from, to) =>
        acts.log.some(
          ({ at, scroller }) =>
            at > from && at <= to && (!(scroller instanceof Node) || scroller.contains(element))
        ),
    });
  };
  // What an estimate's missed-paint record names: every entry from the press with the check it
  // stopped at, the target changes the watch saw, and the check its last pass stopped at, with the
  // demanded elements in view that pass found once its first checks passed.
  const journal = {
    checks: new Map<ElementPaint, InboxEntryCheck>(),
    received: [...(inboxOpen.held?.entries ?? [])],
    held: inboxOpen.held?.entries.length ?? 0,
    changes: [] as { at: number; change: InboxTargetChange; identifier: string }[],
    layoutFrom: 0,
    last: undefined as
      | { at: number; check: InboxOpenIncomplete; inView: readonly Element[] }
      | undefined,
  };
  const targetsIn = (node: Node): string[] => {
    if (!(node instanceof Element)) return [];
    const found: string[] = [];
    const identifier = node.getAttribute("elementtiming");
    if (own(identifier)) found.push(identifier);
    if (node.childElementCount === 0) return found;
    for (const element of node.querySelectorAll("[elementtiming]")) {
      const inside = element.getAttribute("elementtiming");
      if (own(inside)) found.push(inside);
    }
    return found;
  };
  const noteChanges = (records: readonly MutationRecord[]) => {
    const at = performance.now();
    const note = (change: InboxTargetChange, identifier: string) =>
      journal.changes.push({ at, change, identifier });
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
        for (const node of record.addedNodes) for (const id of targetsIn(node)) note("added", id);
        for (const node of record.removedNodes) {
          for (const id of targetsIn(node)) note("removed", id);
        }
        continue;
      }
      if (!after.has(record)) continue;
      const was = own(record.oldValue) ? record.oldValue : undefined;
      const value = after.get(record);
      const now = own(value) ? value : undefined;
      if (was === now) continue;
      if (was !== undefined) note("untagged", was);
      if (now !== undefined) note("tagged", now);
    }
  };
  const pageChanged = () => {
    noteLayoutChange();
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
  // Whether the last completion pass found the result still drawing: a visible body's Markdown
  // pending, a visible picture still loading, a stand-in for replies still to draw in view, or a
  // byline in view whose session the agent registry has not settled. No frame bound is taken then,
  // so the one-second wait for a native paint starts only once the result is drawn.
  let drawing = false;
  const laterInView = (): boolean => {
    for (const later of root.querySelectorAll(`[${INBOX_OPEN_LATER_ATTRIBUTE}]`)) {
      if (later.closest(selector) !== null && inboxOpenInView(later)) return true;
    }
    return false;
  };
  const namesPending = (): boolean => {
    for (const byline of root.querySelectorAll(`[${INBOX_OPEN_NAMING_ATTRIBUTE}]`)) {
      if (byline.closest(selector) !== null && inboxOpenInView(byline)) return true;
    }
    return false;
  };
  // When a pass last found the result drawn after one that found it drawing: the one-second wait
  // for its native paint counts from then.
  let drawnAt: number | undefined;
  // The hold the last pass stopped at, until a pass gets past every hold; and the last hold so
  // released with when, or, before any pass stopped at a hold, when a pass first got past them.
  let holding: InboxOpenIncomplete | undefined;
  let released: { readonly at: number; readonly hold: InboxOpenIncomplete } | undefined;
  const stopAt = (check: InboxOpenIncomplete, inView: readonly Element[]): false => {
    const at = performance.now();
    journal.last = { at, check, inView };
    if (
      check !== INBOX_OPEN_INCOMPLETE.targetUnpainted &&
      check !== INBOX_OPEN_INCOMPLETE.nothingInView
    ) {
      holding = check;
    }
    const wasDrawing = drawing;
    // A pass that stops at a body before it reaches the stand-ins or the bylines still finds the
    // result drawing while a stand-in, or a byline the registry has not settled, is in view.
    drawing =
      check === INBOX_OPEN_INCOMPLETE.pendingMarkdown ||
      check === INBOX_OPEN_INCOMPLETE.pictureLoading ||
      check === INBOX_OPEN_INCOMPLETE.laterShown ||
      check === INBOX_OPEN_INCOMPLETE.namesPending ||
      ((check === INBOX_OPEN_INCOMPLETE.bodyWithoutTarget ||
        check === INBOX_OPEN_INCOMPLETE.noBody) &&
        (laterInView() || namesPending()));
    if (wasDrawing && !drawing) drawnAt = at;
    return false;
  };
  const completeContent = (): boolean => {
    const at = performance.now();
    // Each visibility read lays the page out, so a body's answer is kept for this pass and an
    // element in a body that is not shown takes none of its own: a long thread holds thousands
    // of tagged elements, nearly all of them below the fold.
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
      // one does.
      const loading = element instanceof HTMLImageElement && !element.complete;
      const body = element.closest(INBOX_OPEN_BODIES);
      if (
        loading
          ? !inboxOpenInView(element, "placed")
          : (body !== null && !bodyShown(body)) || !inboxOpenInView(element)
      ) {
        continue;
      }
      if (element.closest("[data-markdown-pending]") !== null) {
        return stopAt(INBOX_OPEN_INCOMPLETE.pendingMarkdown, []);
      }
      if (loading) return stopAt(INBOX_OPEN_INCOMPLETE.pictureLoading, []);
      if (own(identifier)) witnesses.push(element);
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
      if (!bodyShown(body)) continue;
      if (body.closest("[data-markdown-pending]") !== null) {
        return stopAt(INBOX_OPEN_INCOMPLETE.pendingMarkdown, inView);
      }
      for (const pending of body.querySelectorAll("[data-markdown-pending]")) {
        if (inboxOpenInView(pending)) return stopAt(INBOX_OPEN_INCOMPLETE.pendingMarkdown, inView);
      }
      if (witnesses.some((witness) => body.contains(witness))) {
        bodies++;
      } else if (showsContent(body)) {
        bodies++;
        unwitnessed = true;
      }
    }
    if (unwitnessed) return stopAt(INBOX_OPEN_INCOMPLETE.bodyWithoutTarget, inView);
    if (bodies === 0) return stopAt(INBOX_OPEN_INCOMPLETE.noBody, inView);
    if (laterInView()) return stopAt(INBOX_OPEN_INCOMPLETE.laterShown, inView);
    // The bodies may all have painted, and a byline in view beside them still change its name or
    // its state mark once the registry settles; their paints are kept meanwhile.
    if (namesPending()) return stopAt(INBOX_OPEN_INCOMPLETE.namesPending, inView);
    if (holding !== undefined) {
      released = { at, hold: holding };
      holding = undefined;
    }
    released ??= { at, hold: INBOX_OPEN_INCOMPLETE.targetUnpainted };
    const answer = endAt(at, inView);
    if ("reason" in answer) return stopAt(INBOX_OPEN_INCOMPLETE.nothingInView, inView);
    if (!("end" in answer)) return stopAt(INBOX_OPEN_INCOMPLETE.targetUnpainted, inView);
    const moved = keepRecords(answer.credited, () => 0);
    output(
      { at: answer.end, context: { render_source: RENDER_SOURCE.element } },
      moved.kept.length === 0
        ? undefined
        : {
            moved_into_view: moved.kept.map(({ element, enteredAt, entry }) => ({
              entered_ms: ms(enteredAt),
              id: id(element.getAttribute("elementtiming") ?? ""),
              paint_id: id(entry.identifier),
              render_ms: ms(entry.renderTime),
            })),
            ...(moved.more > 0 ? { moved_into_view_more: moved.more } : {}),
          }
    );
    return true;
  };
  /** The first check `entry` fails, in the order the watch makes them; none for a paint of the
   *  result that the end rule may take. */
  const rejection = (entry: ElementPaint): InboxEntryCheck | undefined => {
    const { element, renderTime } = entry;
    if (!isCurrent()) return INBOX_ENTRY_CHECK.notCurrent;
    if (!Number.isFinite(renderTime)) return INBOX_ENTRY_CHECK.noRenderTime;
    // An Inbox open's prefix names its selection, minted at its press, so its result's paint can
    // come between the press and the commit that armed this watch.
    if (renderTime <= started) return INBOX_ENTRY_CHECK.beforeCommit;
    if (!element?.isConnected) {
      return element ? INBOX_ENTRY_CHECK.disconnected : INBOX_ENTRY_CHECK.noElement;
    }
    if (!root.contains(element)) return INBOX_ENTRY_CHECK.outsideRoot;
    if (element.closest(selector) === null) return INBOX_ENTRY_CHECK.outsideResult;
    if (!own(entry.identifier)) return INBOX_ENTRY_CHECK.otherIdentifier;
    if (entry.identifier !== element.getAttribute("elementtiming")) {
      return INBOX_ENTRY_CHECK.identifierChanged;
    }
    if (renderTime > performance.now()) return INBOX_ENTRY_CHECK.afterNow;
    if (renderTime - started >= PRESS_LIMIT_MS) return INBOX_ENTRY_CHECK.pastBound;
  };
  const drawn = (entry: ElementPaint) => {
    const check = rejection(entry);
    if (check !== undefined) journal.checks.set(entry, check);
    // Another selection's entry goes to the end rule too, which never counts it and names it as
    // the reason an element of that selection in view has no valid entry.
    if (check !== undefined && check !== INBOX_ENTRY_CHECK.otherIdentifier) return;
    offered.push(entry);
    // The content is checked once the batch has passed, not per entry: Chromium hands over a
    // long thread's paints in batches of thousands.
    painted = true;
    if (check !== undefined) return;
    offeredOwn.add(entry);
    const { element } = entry;
    if (element !== null && paintedOutOfView(entry) && !sightings.has(element)) {
      sightings.set(element, { entered: [] });
      crossings.observe(element);
      watch.nextFrame();
    }
  };
  /** What the end rule made of an entry of the open's own, judged at the last pass. */
  const judged = (entry: ElementPaint, held: boolean, moment: number): InboxEntryCheck => {
    if (!offeredOwn.has(entry)) return INBOX_ENTRY_CHECK.unjudged;
    const inserted = entry.element === null ? undefined : latestInsertion(entry.element, moment);
    if (inserted !== undefined && (entry.paintTime ?? entry.renderTime) <= inserted) {
      return INBOX_ENTRY_CHECK.beforeInsertion;
    }
    if (paintedOutOfView(entry)) {
      return held ? INBOX_ENTRY_CHECK.clippedEarlier : INBOX_ENTRY_CHECK.notVisible;
    }
    return INBOX_ENTRY_CHECK.accepted;
  };
  const missedPaint = (): InboxOpenWatchRecord | undefined => {
    const last = journal.last;
    if (last === undefined) return;
    const now = performance.now();
    const checks: Partial<Record<InboxEntryCheck, number>> = {};
    const received = journal.received.map((entry, index) => {
      const held = index < journal.held;
      const check = journal.checks.get(entry) ?? judged(entry, held, last.at);
      checks[check] = (checks[check] ?? 0) + 1;
      return { check, entry, held };
    });
    const entries = keepRecords(received, ({ check, entry }) =>
      !own(entry.identifier) ? 2 : check === INBOX_ENTRY_CHECK.accepted ? 1 : 0
    );
    const answer = endAt(last.at, last.inView);
    const missing = "end" in answer ? [] : answer.missing;
    const unpainted = keepRecords(
      missing.map(({ element }) => id(element.getAttribute("elementtiming") ?? "")),
      () => 0
    );
    const movedUnpainted = keepRecords(
      missing.flatMap(({ element, reason }) =>
        reason === INBOX_OPEN_MISSING.movedUnpainted
          ? [id(element.getAttribute("elementtiming") ?? "")]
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
    for (const entry of offered) {
      const { element } = entry;
      if (element === null || !offeredOwn.has(entry) || !paintedOutOfView(entry)) continue;
      const at = paintedOut.get(element);
      if (at === undefined) continue;
      const inserted = latestInsertion(element, last.at);
      if (inserted !== undefined && (entry.paintTime ?? entry.renderTime) <= inserted) continue;
      if (entry.renderTime > at) paintedOut.set(element, entry.renderTime);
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
      at_ms: ms(act.at),
      ...(beforePaint ? { before_paint: true as const } : {}),
    });
    const bound =
      holding !== undefined
        ? { at: now, hold: holding }
        : (released ?? { at: now, hold: INBOX_OPEN_INCOMPLETE.targetUnpainted });
    const changes = keepRecords(journal.changes, () => 0);
    const record = {
      changes: changes.kept.map(({ at, change, identifier }) => ({
        at_ms: ms(at),
        change,
        id: id(identifier),
      })),
      ...(changes.more > 0 ? { changes_more: changes.more } : {}),
      checked_ms: ms(last.at),
      checks,
      commit_ms: ms(since),
      entries: entries.kept.map(({ check, entry, held }) => ({
        ...(held ? { before_watch: true as const } : {}),
        check,
        id: id(entry.identifier),
        ...(Number.isFinite(entry.renderTime) ? { render_ms: ms(entry.renderTime) } : {}),
      })),
      ...(entries.more > 0 ? { entries_more: entries.more } : {}),
      incomplete: last.check,
      layout_changes: draws.layoutChanges - journal.layoutFrom,
      lower_bound: { hold: bound.hold, kept_view: KEPT_VIEW[bound.hold], ms: ms(bound.at) },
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
  };
  const bound = twoFrameBound(since);
  const sample = () => {
    if (!isCurrent()) {
      // A frame can come before the bound's timer: past the bound, the open ends over it.
      if (finish() && untilBound(started) === 0) inboxOpen.overBound();
      return;
    }
    sampleColumns?.();
    if (completeContent() || frameBound !== undefined || drawing) return;
    const target = firstVisibleTarget(root, selector);
    const draw = bound(target, performance.now(), watch.queue);
    if (draw === undefined) return;
    if (inboxOpen.support !== "supported") {
      // An estimate where support is unknown is a missing observation, which carries its lower
      // bound; one where Element Timing is unsupported is unknown time.
      output(draw, inboxOpen.support === "unknown" ? missedPaint() : undefined);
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
            finish();
            return;
          }
          decided = false;
          // A change no watch counted can have completed the result, or set it drawing again,
          // since the last pass, so this pass decides. A result still drawing, or drawn again
          // less than the wait ago, waits until a whole wait has passed since it was drawn, up
          // to the open's bound.
          if (completeContent()) {
            decided = true;
            return;
          }
          const left = untilBound(started);
          const since = drawing ? performance.now() : (drawnAt ?? Number.NEGATIVE_INFINITY);
          const more = since + FIRST_SCREEN_ELEMENT_WAIT_MS - performance.now();
          if (more > 0 && left > 0) {
            waitNative(Math.min(more, left));
            watch.queue();
          } else if (drawing) {
            // A result still incomplete at the open's bound (a body pending, a picture loading,
            // a stand-in in view, names unsettled) is a late-content run, never an estimate: an
            // estimate stands for a completed result whose native paint went unobserved.
            finish();
            inboxOpen.overBound();
          } else {
            output(draw, missedPaint());
          }
          decided = true;
        });
        // An open whose decision failed still ends: a completed result at its estimate, with its
        // missed paint where that record can still be made, one still drawing at the open's bound.
        if (!decided && isCurrent()) {
          let missed: InboxOpenWatchRecord | undefined;
          if (!drawing) {
            attempt(() => {
              missed = missedPaint();
            });
          }
          attempt(() => {
            const left = untilBound(started);
            if (!drawing) {
              output(draw, missed);
            } else if (left > 0) {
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
  const watch = draws.watchFrames({
    attributeFilter: INBOX_OPEN_ATTRIBUTES,
    drawn: (entry) => {
      journal.received.push(entry);
      drawn(entry);
    },
    frames,
    onMutation: (records) => {
      noteLayoutChange();
      noteChanges(records);
      noteInsertions(records, insertions);
    },
    root,
    sample,
    settled: () => {
      if (!painted) return;
      painted = false;
      completeContent();
    },
    watchScroll,
  });
  // At the open's bound a watch with no answer yet ends the open over its bound: an earlier
  // watch's estimate can have cancelled the press's own bound, so this watch sends that mark.
  let timeout = setTimeout(() => {
    if (finish()) inboxOpen.overBound();
  }, untilBound(started));
  // The page may have changed while no watch observed it.
  noteLayoutChange();
  journal.layoutFrom = draws.layoutChanges;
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
  return finish;
}
