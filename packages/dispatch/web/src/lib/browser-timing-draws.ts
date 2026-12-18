import { thePageLeftItThere } from "../features/doc/readers-offset";
import { type ColumnMove, columnMoves } from "../features/inbox/pane-placement";
import { takesText } from "../features/shell/text-entry";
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
  type ElementTimingSupport,
  INBOX_AMBIGUOUS_SCROLL,
  INBOX_ENTRY_CHECK,
  INBOX_OPEN_BODY_ATTRIBUTE,
  INBOX_OPEN_HELD_ATTRIBUTE,
  INBOX_OPEN_INCOMPLETE,
  INBOX_OPEN_NAMING_ATTRIBUTE,
  INBOX_OPEN_RECORD_LIMIT,
  type InboxAmbiguousScrollLimit,
  type InboxEntryCheck,
  type InboxOpenIncomplete,
  type InboxOpenMissedPaint,
  type InboxTargetChange,
  inboxOpenRecordId,
  PRESS_LIMIT_MS,
  RENDER_SOURCE,
  type RenderTiming,
} from "./timing-contract";

export interface ElementPaint extends PerformanceEntry {
  readonly element: Element | null;
  readonly identifier: string;
  readonly renderTime: number;
  /** When the paint phase of the entry's frame started on the main thread (Chrome 145 on, as
   *  MDN's browser-compat-data gives it), where `renderTime` is when that frame was presented,
   *  which can come after later tasks. */
  readonly paintTime?: number;
  /** The element's painted area in the viewport, taken when it was painted: empty for a paint
   *  made out of view, however the element stands when the entry arrives. */
  readonly intersectionRect?: DOMRectReadOnly;
}

/** What an Inbox press records from the press, before its result watch can arm: every element
 *  entry, when each node was last put into the page, the latest of the reader's own scrolls of
 *  each scroller, each reading column's latest scroll the watch could not tell from the page's,
 *  and the reader's latest resize of the window. `sampleColumns` takes again what each reading
 *  column shows, at the result watch's arming and at each of its frames (`watchReaderActs`). From
 *  the press to that arming nothing samples a column, since a sample there costs every open a
 *  layout: a scroll in that window is read against what the column showed at the press, so it can
 *  read as ambiguous where the page drew into the column since the press. A first scroll behind
 *  the reader's input aimed at that column is still the reader's. `stop` ends the recording. */
export interface InboxPaintHold {
  readonly entries: ElementPaint[];
  readonly insertions: WeakMap<Node, number>;
  readonly readerScrolls: Map<EventTarget, number>;
  readonly ambiguousScrolls: Map<EventTarget, AmbiguousScroll>;
  readonly readerResize: { at?: number };
  readonly sampleColumns: () => void;
  readonly stop: () => void;
}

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

export interface Draw {
  readonly at: number;
  readonly context: RenderTiming;
}

export type DrawVisibility = "visible" | "allow-hidden";

const FIRST_SCREEN_ELEMENT_WAIT_MS = 1_000;

export function elementTimingSupport(): ElementTimingSupport {
  const types =
    typeof PerformanceObserver === "undefined"
      ? undefined
      : PerformanceObserver.supportedEntryTypes;
  if (!Array.isArray(types) || !types.every((type) => typeof type === "string")) return "unknown";
  return types.includes("element") ? "supported" : "unsupported";
}

export const DRAW_ATTRIBUTES = [
  "aria-hidden",
  "class",
  "data-markdown-pending",
  "elementtiming",
  "hidden",
];
// An inline style can hide, show or move a holder without any other counted change, and the names
// a result waits on and what it holds back settle by an attribute alone.
const INBOX_OPEN_ATTRIBUTES = [
  ...DRAW_ATTRIBUTES,
  INBOX_OPEN_BODY_ATTRIBUTE,
  INBOX_OPEN_HELD_ATTRIBUTE,
  INBOX_OPEN_NAMING_ATTRIBUTE,
  "style",
];
const INBOX_OPEN_BODIES = `[${INBOX_OPEN_BODY_ATTRIBUTE}]`;
// The live view's targets sit in its front view (`data-front`). No other screen's target reads it,
// so there a change of it only queues a sample like any other change of the page.
const FIRST_SCREEN_ATTRIBUTES = [...DRAW_ATTRIBUTES, "data-front"];

/** Whether a pass stopped at each completion check keeps that part of the result from being shown,
 *  rather than only delaying the mark: a body still formatting, a picture still loading, a box held
 *  back and a stand-in in view show less than the result will; a byline its registry may still
 *  rename, a body with no timed element in view and no body in view show, as far as the watch can
 *  tell, what the result will. */
const KEPT_VIEW: Readonly<Record<InboxOpenIncomplete, boolean>> = {
  [INBOX_OPEN_INCOMPLETE.pendingMarkdown]: true,
  [INBOX_OPEN_INCOMPLETE.pictureLoading]: true,
  [INBOX_OPEN_INCOMPLETE.heldBack]: true,
  [INBOX_OPEN_INCOMPLETE.laterShown]: true,
  [INBOX_OPEN_INCOMPLETE.namesPending]: false,
  [INBOX_OPEN_INCOMPLETE.bodyWithoutTarget]: false,
  [INBOX_OPEN_INCOMPLETE.noBody]: false,
  [INBOX_OPEN_INCOMPLETE.targetUnpainted]: false,
  [INBOX_OPEN_INCOMPLETE.nothingInView]: false,
};

/** The keys that scroll the scroller holding the focus where the page does not take them. */
const SCROLL_KEYS: Readonly<Record<string, true>> = {
  " ": true,
  ArrowDown: true,
  ArrowLeft: true,
  ArrowRight: true,
  ArrowUp: true,
  End: true,
  Home: true,
  PageDown: true,
  PageUp: true,
};
/** How long a smooth scroll the reader started runs on after the input that started it, at most. */
const READER_SCROLL_MS = 1_000;
/** The Inbox's reading column, each of whose scrolls the page writes through one record
 *  (`columnMoves`). */
const READING_COLUMN = "[data-inbox-pane-scroller]";

/** How far down `column`'s content the top of `element` stands. */
function offsetIn(column: HTMLElement, element: Element): number {
  const port = column.getBoundingClientRect().top + column.clientTop;
  return element.getBoundingClientRect().top - port + column.scrollTop;
}

/** An element of what a column shows, how far down the column's content it stood, and how tall
 *  it stood; `beside` where it is the next box in view after the one a chain took at its level,
 *  which the browser takes in that one's place once it may no longer anchor to it, and which is
 *  read for its move alone. */
interface ShownAt {
  readonly element: Element;
  readonly offset: number;
  readonly height: number;
  readonly beside?: true;
}

/** What a column shows that the browser may anchor its scroll to (`shownIn`): chains of boxes, each
 *  from the outer box down to the deepest, with the box beside each. */
type Shown = readonly (readonly ShownAt[])[];

/**
 * What `column` shows that the browser may anchor its scroll to, each box where it stands down the
 * column's content, found as CSS Scroll Anchoring finds the anchor (css-scroll-anchoring-1 §2.1)
 * and as Chromium measures a box for it (`ScrollAnchor::Examine`). One chain starts at the
 * focused element, where that is an anchor priority candidate: a field that takes typed text
 * (`takesText`), in view, with no box from it up to the column that the browser passes over. The
 * other starts at the column. Down from a box, each takes the first box in the page's order that
 * stands in the view, and looks into it while the view shows it only in part; beside it, each
 * holds the next box in view at that level. The browser anchors to that next box in place of the
 * one taken once the one taken has left the page or had its `overflow-anchor` turned to `none`: it
 * finds its new anchor where the last layout left the boxes, before the change it then scrolls
 * through (`ScrollAnchor::NotifyBeforeLayout`). A box stands in the view by its border box, down to
 * the foot of its scrollable overflow where it lets its overflow show. A box whose `display` is
 * `contents` draws no box of its own, and the browser takes the boxes inside it in its place. The
 * browser passes over a box with no height, one whose `overflow-anchor` is `none`, a fixed or
 * sticky one, and an absolutely positioned one whose containing block (`offsetParent`) stands
 * outside the column.
 *
 * Unlike the browser, the walk takes no run of text, takes a box whose `display` is `inline` as a
 * box, looks for an absolutely positioned box only under its DOM parent, and takes no
 * `scroll-padding` off the view. Where the browser anchors to text, or to a box inside one the
 * walk took, the box the walk took changes height with its top still (`text_anchor`).
 */
function shownIn(column: HTMLElement): ShownAt[][] {
  const top = column.getBoundingClientRect().top + column.clientTop;
  const bottom = top + column.clientHeight;
  const placed = (element: Element, rect: DOMRect): ShownAt => ({
    element,
    height: rect.height,
    offset: rect.top - top + column.scrollTop,
  });
  const passedOver = (element: Element, style: CSSStyleDeclaration): boolean =>
    style.overflowAnchor === "none" ||
    style.position === "fixed" ||
    style.position === "sticky" ||
    (style.position === "absolute" &&
      !(
        element instanceof HTMLElement &&
        element.offsetParent !== null &&
        column.contains(element.offsetParent)
      ));
  /** Where the view shows `element` at all, its border box and whether the view shows it whole;
   *  `contents` where it draws no box of its own, and `below` where it stands below the view. */
  const inView = (
    element: Element
  ): { rect: DOMRect; whole: boolean } | "contents" | "below" | undefined => {
    const rect = element.getBoundingClientRect();
    if (rect.width === 0 && rect.height === 0 && getComputedStyle(element).display === "contents") {
      return "contents";
    }
    if (rect.top >= bottom) return "below";
    let foot = rect.bottom;
    let style: CSSStyleDeclaration | undefined;
    const overflowFoot = rect.top + element.clientTop + element.scrollHeight;
    if (overflowFoot > foot) {
      style = getComputedStyle(element);
      if (style.overflowX === "visible" && style.overflowY === "visible") foot = overflowFoot;
    }
    if (foot <= rect.top || foot <= top) return;
    if (passedOver(element, style ?? getComputedStyle(element))) return;
    return { rect, whole: rect.top >= top && foot <= bottom };
  };
  type Seen = { element: Element; rect: DOMRect; whole: boolean };
  /** The first two boxes under `inside`, in the page's order, that the view shows and the browser
   *  may anchor to, looked for inside a box that draws none of its own as if its boxes stood in its
   *  place. The second is looked for no further than the first box in flow below the view, since
   *  what follows that box in flow stands lower still. */
  const shownUnder = (inside: Element, found: Seen[] = []): Seen[] => {
    for (const child of inside.children) {
      const seen = inView(child);
      if (seen === "contents") shownUnder(child, found);
      else if (seen === "below") {
        if (found.length > 0 && ["static", "relative"].includes(getComputedStyle(child).position)) {
          break;
        }
      } else if (seen !== undefined) found.push({ element: child, ...seen });
      if (found.length === 2) break;
    }
    return found;
  };
  const chain = (from: Element, shown: ShownAt[]): ShownAt[] => {
    for (let box: Element | undefined = from; box !== undefined; ) {
      const [taken, next] = shownUnder(box);
      box = undefined;
      if (taken === undefined) break;
      shown.push(placed(taken.element, taken.rect));
      if (next !== undefined) shown.push({ ...placed(next.element, next.rect), beside: true });
      if (!taken.whole) box = taken.element;
    }
    return shown;
  };
  const chains: ShownAt[][] = [];
  const field = document.activeElement;
  if (field !== null && field !== column && column.contains(field) && takesText(field)) {
    let viable = true;
    for (let box = field.parentElement; box !== null && box !== column; box = box.parentElement) {
      if (passedOver(box, getComputedStyle(box))) {
        viable = false;
        break;
      }
    }
    const seen = viable ? inView(field) : undefined;
    if (typeof seen === "object") {
      const first = [placed(field, seen.rect)];
      chains.push(seen.whole ? first : chain(field, first));
    }
  }
  chains.push(chain(column, []));
  return chains;
}

/** A reading column as the reader's record reads it at each of its scrolls: what moved it other
 *  than the page, where it stood at its last scroll heard, and what it showed when last sampled
 *  while it stood there. */
interface WatchedColumn {
  readonly moved: () => ColumnMove | undefined;
  top: number;
  shown: Shown;
}

/** A scroll of the reading column the watch could not tell from the page's own or the reader's,
 *  and the limit it hit. */
export interface AmbiguousScroll {
  readonly at: number;
  readonly limit: InboxAmbiguousScrollLimit;
}

/** What the reader's record holds: the latest of the reader's scrolls of each scroller (the
 *  document, for the window), the latest scroll of each reading column the watch could not tell
 *  from the page's, and the reader's latest resize of the window. */
interface ReaderActs {
  readonly scrolls: Map<EventTarget, number>;
  readonly ambiguous: Map<EventTarget, AmbiguousScroll>;
  readonly resize: { at?: number };
}

/** Whether the browser may no longer anchor to `element`: it has left the page, or its
 *  `overflow-anchor` is `none`. */
function leftTheChoice(element: Element): boolean {
  return !element.isConnected || getComputedStyle(element).overflowAnchor === "none";
}

/** What moved `column` by `by` where the page did not write it, read against `was`, what it showed
 *  before the change this scroll answers: the browser's anchoring, where something it showed moved
 *  down its content by as far as the column moved, so it stands where it stood in the view;
 *  somebody else, where nothing it showed moved at all; else one of the limits of
 *  `INBOX_AMBIGUOUS_SCROLL`. A box beside one a chain took counts only where the browser may no
 *  longer anchor to that one but may still anchor to it, and only for a move by as far as the
 *  column moved. A box that has left the page says nothing; the deepest box of a chain still in it
 *  changing height with its top still is `text_anchor`, since the browser may have anchored to text
 *  inside it, or to a box put in it in place of one that left. */
function columnScrollCause(
  column: HTMLElement,
  was: Shown,
  by: number
): "anchoring" | "other" | InboxAmbiguousScrollLimit {
  const kept: ShownAt[] = [];
  for (const chain of was) {
    for (const [at, shown] of chain.entries()) {
      const taken = shown.beside ? chain[at - 1] : undefined;
      if (taken === undefined) {
        if (shown.element.isConnected) kept.push(shown);
      } else if (leftTheChoice(taken.element) && !leftTheChoice(shown.element)) {
        kept.push(shown);
      }
    }
  }
  let shifted = false;
  for (const { element, offset, beside } of kept) {
    const moved = offsetIn(column, element) - offset;
    if (Math.abs(moved - by) < 1) return "anchoring";
    if (Math.abs(moved) >= 1 && !beside) shifted = true;
  }
  if (kept.every(({ beside }) => beside)) return INBOX_AMBIGUOUS_SCROLL.firstScroll;
  if (shifted) return INBOX_AMBIGUOUS_SCROLL.mixedFrame;
  for (const chain of was) {
    let deepest: ShownAt | undefined;
    for (const shown of chain) if (shown.element.isConnected && !shown.beside) deepest = shown;
    if (
      deepest !== undefined &&
      Math.abs(deepest.element.getBoundingClientRect().height - deepest.height) >= 1
    ) {
      return INBOX_AMBIGUOUS_SCROLL.textAnchor;
    }
  }
  return "other";
}

/** The reader's record as `watchReaderActs` keeps it: what takes again what each reading column
 *  shows, and what stops the recording. */
interface ReaderWatch {
  readonly sampleColumns: () => void;
  readonly stop: () => void;
}

/**
 * Records in `acts` when the reader last scrolled each scroller and resized the window, and each
 * reading column's latest scroll the watch could not tell from the page's.
 *
 * A scroll of the reading column is the reader's where the page did not write it (`columnMoves`),
 * whatever moved it: their wheel, touch, keys or scrollbar, or find-in-page, a link to a block, an
 * assistive tool or another script. Two scrolls the browser makes for the page are the page's: its
 * clamp of a column whose content got shorter, and its scroll anchoring (`columnScrollCause`). A
 * scroll it cannot tell from anchoring is ambiguous, except a first one behind the reader's input
 * aimed at that column: their wheel or touch inside it, scroll key the page did not take with the
 * focus inside it, or with nothing focused after their last press inside it, or press on its
 * scrollbar. A scroll of any other scroller is the reader's where it follows their wheel, touch,
 * scroll key the page did not take, or press on a scrollbar, by less than a smooth scroll lasts.
 *
 * A column's scroll is read against what it showed just before the change that scroll answers,
 * which the open's watch keeps current by sampling the columns (`sampleColumns`) as it arms and at
 * each of its frames; from the press to that arming the sample is the one taken at the press.
 */
function watchReaderActs(root: ParentNode, acts: ReaderActs): ReaderWatch {
  let inputAt = Number.NEGATIVE_INFINITY;
  let pressedOn: Element | undefined;
  let lastPressed: EventTarget | null = null;
  const aimedAt = new WeakMap<Element, number>();
  // A column put into the page since the watch began stood at its top before its first scroll.
  const columns = new Map<HTMLElement, WatchedColumn>();
  for (const column of root.querySelectorAll<HTMLElement>(READING_COLUMN)) {
    columns.set(column, {
      moved: columnMoves(column),
      shown: shownIn(column),
      top: column.scrollTop,
    });
  }
  const input = (from: EventTarget | null) => {
    inputAt = performance.now();
    const column = from instanceof Element ? from.closest(READING_COLUMN) : null;
    if (column !== null) aimedAt.set(column, inputAt);
  };
  const moved = (event: Event) => input(event.target);
  // A key goes to the element that holds the focus. With none, Chromium scrolls from the node of
  // the last press (`ScrollManager::LogicalScroll`).
  const key = (event: KeyboardEvent) => {
    if (event.defaultPrevented || SCROLL_KEYS[event.key] !== true) return;
    const unfocused = event.target === document.body || event.target === document.documentElement;
    input(unfocused ? lastPressed : event.target);
  };
  const pressed = (event: PointerEvent) => {
    lastPressed = event.target;
    const box = event.target;
    if (
      !(box instanceof Element) ||
      (box.scrollHeight <= box.clientHeight && box.scrollWidth <= box.clientWidth)
    ) {
      return;
    }
    const rect = box.getBoundingClientRect();
    const x = event.clientX - rect.left - box.clientLeft;
    const y = event.clientY - rect.top - box.clientTop;
    // Inside the scroller's border box and outside its client area: on its scrollbar.
    if (x < box.clientWidth && y < box.clientHeight) return;
    pressedOn = box;
    inputAt = performance.now();
    if (box.matches(READING_COLUMN)) aimedAt.set(box, inputAt);
  };
  const released = () => {
    pressedOn = undefined;
  };
  const columnScrolled = (column: HTMLElement, at: number) => {
    let watched = columns.get(column);
    if (watched === undefined) {
      watched = { moved: columnMoves(column, 0), shown: [], top: 0 };
      columns.set(column, watched);
    }
    const move = watched.moved();
    const was = watched.shown;
    const sampledAt = watched.top;
    watched.shown = shownIn(column);
    watched.top = column.scrollTop;
    if (move === undefined || move.clamped) return;
    // What the column showed was sampled where it stood then. A move that began elsewhere, where
    // the page put the column with no sample taken there, is read against nothing it showed.
    const cause =
      Math.abs(watched.top - move.by - sampledAt) >= 1
        ? INBOX_AMBIGUOUS_SCROLL.firstScroll
        : columnScrollCause(column, was, move.by);
    if (cause === "anchoring") return;
    const aimed =
      pressedOn === column ||
      at - (aimedAt.get(column) ?? Number.NEGATIVE_INFINITY) <= READER_SCROLL_MS;
    if (cause === "other" || (cause === INBOX_AMBIGUOUS_SCROLL.firstScroll && aimed)) {
      acts.scrolls.set(column, at);
    } else {
      acts.ambiguous.set(column, { at, limit: cause });
    }
  };
  const scrolled = (event: Event) => {
    const at = performance.now();
    const { target } = event;
    if (target instanceof HTMLElement && target.matches(READING_COLUMN)) {
      columnScrolled(target, at);
    } else if (target !== null && (pressedOn !== undefined || at - inputAt <= READER_SCROLL_MS)) {
      acts.scrolls.set(target, at);
    }
  };
  // Chromium makes a change's scroll anchoring, and any clamp of the column, in the first layout
  // after that change, a script's read of the layout among them (`Document::UpdateStyleAndLayout`),
  // and dispatches that scroll no sooner than the next animation frame's scroll steps
  // (`PaintLayerScrollableArea::UpdateScrollOffset`). Reading where a column stands lays the page
  // out first, so a column found where its last scroll left it, or where the page's own last write
  // left it, has no such scroll still to come, and what it shows now is what the next one answers;
  // one found elsewhere keeps what it showed before it moved, for that scroll to be read against.
  const sampleColumns = () => {
    for (const [column, watched] of columns) {
      if (!column.isConnected) continue;
      const top = column.scrollTop;
      if (top !== watched.top && !thePageLeftItThere(column)) continue;
      watched.shown = shownIn(column);
      watched.top = top;
    }
  };
  const resized = () => {
    acts.resize.at = performance.now();
  };
  const captured = [
    ["wheel", moved],
    ["touchmove", moved],
    ["pointerdown", pressed],
    ["pointerup", released],
    ["pointercancel", released],
    ["scroll", scrolled],
    ["resize", resized],
  ] as const;
  for (const [type, listener] of captured) {
    window.addEventListener(type, listener as EventListener, { capture: true, passive: true });
  }
  // Heard as it bubbles out, once the page has taken the key or let it scroll.
  window.addEventListener("keydown", key);
  return {
    sampleColumns,
    stop: () => {
      for (const [type, listener] of captured) {
        window.removeEventListener(type, listener as EventListener, true);
      }
      window.removeEventListener("keydown", key);
    },
  };
}

/** Records when each element `records` put into the page was put in. An observer gets its records
 *  at the end of the task that made them, before any frame paints what they put in. */
function noteInsertions(records: readonly MutationRecord[], insertions: WeakMap<Node, number>) {
  let at: number | undefined;
  for (const record of records) {
    for (const node of record.addedNodes) {
      if (node.nodeType !== Node.ELEMENT_NODE) continue;
      at ??= performance.now();
      insertions.set(node, at);
    }
  }
}

export function visible(element: Element, allowPendingMarkdown = false): boolean {
  const hidden = allowPendingMarkdown
    ? "[hidden], [aria-hidden=true]"
    : "[hidden], [aria-hidden=true], [data-markdown-pending]";
  if (element.closest(hidden) !== null) return false;
  if (
    element.checkVisibility?.({
      opacityProperty: true,
      visibilityProperty: true,
    }) === false
  ) {
    return false;
  }
  return boxInView(element);
}

/** Whether the element's box overlaps the window, and its nearest scrollport, by some area. */
function boxInView(element: Element): boolean {
  const rect = element.getBoundingClientRect();
  if (
    rect.width <= 0 ||
    rect.height <= 0 ||
    rect.bottom <= 0 ||
    rect.right <= 0 ||
    rect.top >= window.innerHeight ||
    rect.left >= window.innerWidth
  ) {
    return false;
  }
  const scrollport = element.closest(
    "[data-live-thread], [data-inbox-pane-scroller], [data-margin-sheet]"
  );
  if (scrollport === null) return true;
  const clip = scrollport.getBoundingClientRect();
  return rect.bottom > clip.top && rect.top < clip.bottom;
}

/** Whether Chromium painted the entry's element out of view. Chromium makes no later entry for
 *  the same box, so such a paint never stands for the element coming into view. */
function paintedOutOfView(entry: ElementPaint): boolean {
  const rect = entry.intersectionRect;
  return rect !== undefined && (rect.width <= 0 || rect.height <= 0);
}

export function elementDraw(entry: ElementPaint): Draw {
  return { at: entry.renderTime, context: { render_source: RENDER_SOURCE.element } };
}

// The second sample estimates when the draw appeared. The interval is not a paint bound.
export function boundedDraw(lower: number, at: number): Draw {
  return { at, context: { render_bound_ms: at - lower, render_source: RENDER_SOURCE.frameBound } };
}

export function firstVisibleTarget(
  root: ParentNode,
  selector: string,
  allowPendingMarkdown = false
) {
  for (const element of root.querySelectorAll(selector)) {
    if (visible(element, allowPendingMarkdown)) return element;
  }
}

function twoFrameBound(since: number) {
  let target: Element | undefined;
  let lower = 0;
  return (element: Element | undefined, at: number, queue: () => void): Draw | undefined => {
    if (element === undefined) {
      target = undefined;
      return;
    }
    if (at <= since) {
      queue();
      return;
    }
    if (element === target) return boundedDraw(lower, at);
    target = element;
    lower = at;
    queue();
  };
}

/** The time left, on the performance clock, until a step that started at `started` reaches
 *  `PRESS_LIMIT_MS`, in whole milliseconds rounded up: none once it has. A timer drops its delay's
 *  fraction of a millisecond, so a fractional wait would fire it just before the bound. */
export function untilBound(started: number): number {
  return Math.max(0, Math.ceil(started + PRESS_LIMIT_MS - performance.now()));
}

/** Runs each step, keeping every failure, and throws them together once all have run: a watch's
 *  steps serve several opens, so one that throws must not cost the others theirs. */
function failuresCollected(message: string) {
  const failures: unknown[] = [];
  return {
    attempt(step: () => void): void {
      try {
        step();
      } catch (error) {
        failures.push(error);
      }
    },
    rethrow(): void {
      if (failures.length === 1) throw failures[0];
      if (failures.length > 1) throw new AggregateError(failures, message);
    },
  };
}

export class BrowserDraws {
  #observer: PerformanceObserver | undefined;
  /** Each watcher's per-entry callback, and what it runs once a batch of entries has passed. */
  readonly #drawings = new Map<(entry: ElementPaint) => void, (() => void) | undefined>();
  readonly #inboxHolds = new Set<InboxPaintHold>();
  /** Page changes any Inbox result watch saw: mutations, armings, image loads and ended opacity
   *  or visibility changes. */
  #layoutChanges = 0;

  /** Starts recording an Inbox press's entries, the elements put into `root` and the reader's own
   *  scrolls and resizes, until `releaseInboxPaints`. */
  holdInboxPaints(root: ParentNode & Node): InboxPaintHold {
    const insertions = new WeakMap<Node, number>();
    const acts: ReaderActs = { ambiguous: new Map(), resize: {}, scrolls: new Map() };
    const readerActs = watchReaderActs(root, acts);
    const observer = new MutationObserver((records) => noteInsertions(records, insertions));
    observer.observe(root, { childList: true, subtree: true });
    const hold: InboxPaintHold = {
      ambiguousScrolls: acts.ambiguous,
      entries: [],
      insertions,
      readerResize: acts.resize,
      readerScrolls: acts.scrolls,
      sampleColumns: readerActs.sampleColumns,
      stop: () => {
        observer.disconnect();
        readerActs.stop();
      },
    };
    this.#inboxHolds.add(hold);
    return hold;
  }

  releaseInboxPaints(hold: InboxPaintHold): void {
    this.#inboxHolds.delete(hold);
    hold.stop();
    hold.entries.length = 0;
  }

  observe(): void {
    this.#observer = new PerformanceObserver((list) => this.#accept(list.getEntries()));
    this.#observer.observe({ buffered: true, type: "element" });
  }

  #accept(entries: PerformanceEntry[]): void {
    if (entries.length === 0) return;
    // Every watcher gets every entry and its pass, whichever of them throws.
    const { attempt, rethrow } = failuresCollected("Element Timing watchers failed");
    for (const entry of entries as ElementPaint[]) {
      for (const hold of this.#inboxHolds) hold.entries.push(entry);
      for (const draw of this.#drawings.keys()) attempt(() => draw(entry));
    }
    for (const settled of this.#drawings.values()) {
      if (settled !== undefined) attempt(settled);
    }
    rethrow();
  }

  flush(): void {
    if (this.#observer !== undefined) this.#accept(this.#observer.takeRecords());
  }

  isWatching(drawn: (entry: ElementPaint) => void): boolean {
    return this.#drawings.has(drawn);
  }

  /** A mutation or scroll queues a sample, not a timer that polls an unchanged page. */
  watchFrames(
    root: Node,
    drawn: (entry: ElementPaint) => void,
    sample: () => void,
    watchScroll: boolean,
    attributeFilter = DRAW_ATTRIBUTES,
    onMutation?: (records: readonly MutationRecord[]) => void,
    settled?: () => void
  ) {
    let frame = 0;
    let watching = true;
    const queue = () => {
      if (!watching || frame !== 0) return;
      frame = requestAnimationFrame(() => {
        frame = 0;
        // A watcher that fails while the queued entries are drained must not cost this frame's
        // sample.
        const { attempt, rethrow } = failuresCollected("A frame's draw watch failed");
        attempt(() => this.flush());
        if (watching) attempt(sample);
        rethrow();
      });
    };
    const observer = new MutationObserver(
      onMutation === undefined
        ? queue
        : (records) => {
            onMutation(records);
            queue();
          }
    );
    const pause = () => {
      if (!watching) return;
      watching = false;
      observer.disconnect();
      if (watchScroll) window.removeEventListener("scroll", queue, true);
      if (frame !== 0) cancelAnimationFrame(frame);
    };
    this.#drawings.set(drawn, settled);
    observer.observe(root, {
      attributeFilter,
      attributeOldValue: onMutation !== undefined,
      attributes: true,
      characterData: true,
      childList: true,
      subtree: true,
    });
    if (watchScroll) window.addEventListener("scroll", queue, { capture: true, passive: true });
    queue();
    return {
      pause,
      queue,
      stop: () => {
        pause();
        return this.#drawings.delete(drawn);
      },
    };
  }

  /** Chromium can deliver the Inbox's body paints after the frames that estimated its draw.
   *  An Inbox open ends at a native paint only while the Inbox keeps three premises this code
   *  cannot check: each box of the result that holds words of its own carries its owner's tag,
   *  no result fades in from opacity 0, and the Inbox loads no web font. Break one and the watch
   *  awaits no entry for those words, or Chromium makes none in time (it records nothing painted
   *  at opacity 0 or before its font), so the open ends early or at a frame estimate. */
  waitForDraw(
    isCurrent: () => boolean,
    since: number,
    root: ParentNode & Node,
    selector: string,
    done: (draw: Draw, estimateAt?: number, missed?: InboxOpenMissedPaint) => void,
    {
      started = since,
      stopped,
      watchScroll = false,
      inboxOpen,
    }: {
      started?: number;
      stopped: () => void;
      watchScroll?: boolean;
      inboxOpen?: {
        readonly support: ElementTimingSupport;
        readonly identifierPrefix: string;
        readonly estimated: () => void;
        /** Ends the open as over its bound: its result was still incomplete there. */
        readonly overBound: () => void;
        /** What the open's press has recorded since the press. */
        readonly held?: InboxPaintHold;
      };
    }
  ): () => void {
    let frameBound: Draw | undefined;
    let painted = false;
    const own = (identifier: string | null | undefined): identifier is string =>
      inboxOpen !== undefined &&
      identifier?.startsWith(inboxOpen.identifierPrefix) === true &&
      identifier.length > inboxOpen.identifierPrefix.length;
    // The end rule reads when each element was put into the page and the entries this watch was
    // offered, from the press where the press holds the page, else from this arming; a missed
    // paint's record reads the reader's own scrolls and resizes, and the scrolls it could not
    // tell from the page's.
    const insertions = inboxOpen?.held?.insertions ?? new WeakMap<Node, number>();
    const held = inboxOpen?.held;
    const acts: ReaderActs =
      held === undefined
        ? { ambiguous: new Map(), resize: {}, scrolls: new Map() }
        : {
            ambiguous: held.ambiguousScrolls,
            resize: held.readerResize,
            scrolls: held.readerScrolls,
          };
    const readerActs =
      inboxOpen === undefined || held !== undefined ? undefined : watchReaderActs(root, acts);
    const sampleColumns = held?.sampleColumns ?? readerActs?.sampleColumns;
    const offered: ElementPaint[] = [];
    const offeredOwn = new WeakSet<ElementPaint>();
    const latestInsertion = (element: Element, moment: number) =>
      inboxOpenLatestInsertion(element, (node) => insertions.get(node), moment);
    // The demanded elements in view the last pass found once its first checks passed.
    let demanded: Element[] = [];
    const endAt = (moment: number) =>
      inboxOpenEnd({
        entries: offered,
        inView: demanded,
        latestInsertion,
        moment,
        prefix: inboxOpen?.identifierPrefix ?? "",
      });
    // What an estimate's missed-paint record names, kept only for an Inbox open: every entry from
    // the press with the check it stopped at, the target changes the watch saw, and the check its
    // last pass stopped at.
    const journal =
      inboxOpen === undefined
        ? undefined
        : {
            checks: new Map<ElementPaint, InboxEntryCheck>(),
            received: [...(inboxOpen.held?.entries ?? [])],
            held: inboxOpen.held?.entries.length ?? 0,
            changes: [] as { at: number; change: InboxTargetChange; identifier: string }[],
            layoutFrom: 0,
            last: undefined as { at: number; check: InboxOpenIncomplete } | undefined,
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
      if (journal === undefined) return;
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
    const relayout = () => {
      this.#layoutChanges++;
    };
    const pageChanged = () => {
      relayout();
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
      if (inboxOpen !== undefined) {
        root.removeEventListener("load", loaded, true);
        root.removeEventListener("error", loaded, true);
        root.removeEventListener("transitionend", restyled, true);
        root.removeEventListener("animationend", restyled, true);
        readerActs?.stop();
      }
      stopped();
      return true;
    };
    const output = (draw: Draw, missed?: InboxOpenMissedPaint) => {
      if (finish()) done(draw, frameBound?.at, missed);
    };
    // Whether the last completion pass found the result still drawing: a visible body's Markdown
    // pending, a visible picture still loading, a box held back unpainted in view, a stand-in for
    // replies still to draw in view, or a byline in view whose session the agent registry has not
    // settled. No frame bound is taken then, so the one-second wait for a native paint starts only
    // once the result is drawn.
    let drawing = false;
    const laterInView = (): boolean => {
      for (const later of root.querySelectorAll(`[${INBOX_OPEN_LATER_ATTRIBUTE}]`)) {
        if (later.closest(selector) !== null && inboxOpenInView(later)) return true;
      }
      return false;
    };
    // A box held back is laid out where it will show once the hold lets it go, and its paint
    // comes only then, so it holds by where its box lies rather than by what is painted.
    const heldInView = (): boolean => {
      for (const held of root.querySelectorAll(`[${INBOX_OPEN_HELD_ATTRIBUTE}]`)) {
        if (held.closest(selector) !== null && inboxOpenInView(held, "held")) return true;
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
    const stopAt = (check: InboxOpenIncomplete): false => {
      const at = performance.now();
      if (journal !== undefined) journal.last = { at, check };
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
        check === INBOX_OPEN_INCOMPLETE.heldBack ||
        check === INBOX_OPEN_INCOMPLETE.laterShown ||
        check === INBOX_OPEN_INCOMPLETE.namesPending ||
        ((check === INBOX_OPEN_INCOMPLETE.bodyWithoutTarget ||
          check === INBOX_OPEN_INCOMPLETE.noBody) &&
          (laterInView() || namesPending()));
      if (wasDrawing && !drawing) drawnAt = at;
      return false;
    };
    const completeContent = (): boolean => {
      if (inboxOpen === undefined) return false;
      const at = performance.now();
      demanded = [];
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
          return stopAt(INBOX_OPEN_INCOMPLETE.pendingMarkdown);
        }
        if (loading) return stopAt(INBOX_OPEN_INCOMPLETE.pictureLoading);
        if (own(identifier)) witnesses.push(element);
        if (inboxOpenDemanded(element)) inView.push(element);
      }
      demanded = inView.slice(0, 1);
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
          return stopAt(INBOX_OPEN_INCOMPLETE.pendingMarkdown);
        }
        for (const pending of body.querySelectorAll("[data-markdown-pending]")) {
          if (inboxOpenInView(pending)) return stopAt(INBOX_OPEN_INCOMPLETE.pendingMarkdown);
        }
        if (witnesses.some((witness) => body.contains(witness))) {
          bodies++;
        } else if (showsContent(body)) {
          bodies++;
          unwitnessed = true;
        }
      }
      // The checks above pass over what is held back as unpainted, bodies and bylines among it,
      // so a body missing from view can be held back: the hold is named first.
      if (heldInView()) return stopAt(INBOX_OPEN_INCOMPLETE.heldBack);
      if (unwitnessed) return stopAt(INBOX_OPEN_INCOMPLETE.bodyWithoutTarget);
      if (bodies === 0) return stopAt(INBOX_OPEN_INCOMPLETE.noBody);
      if (laterInView()) return stopAt(INBOX_OPEN_INCOMPLETE.laterShown);
      // The bodies may all have painted, and a byline in view beside them still change its name or
      // its state mark once the registry settles; their paints are kept meanwhile.
      if (namesPending()) return stopAt(INBOX_OPEN_INCOMPLETE.namesPending);
      if (holding !== undefined) {
        released = { at, hold: holding };
        holding = undefined;
      }
      released ??= { at, hold: INBOX_OPEN_INCOMPLETE.targetUnpainted };
      const answer = endAt(at);
      if ("reason" in answer) return stopAt(INBOX_OPEN_INCOMPLETE.nothingInView);
      if (!("end" in answer)) return stopAt(INBOX_OPEN_INCOMPLETE.targetUnpainted);
      output({ at: answer.end, context: { render_source: RENDER_SOURCE.element } });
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
      if (renderTime <= (inboxOpen === undefined ? since : started)) {
        return INBOX_ENTRY_CHECK.beforeCommit;
      }
      if (!element?.isConnected) {
        return element ? INBOX_ENTRY_CHECK.disconnected : INBOX_ENTRY_CHECK.noElement;
      }
      if (!root.contains(element)) return INBOX_ENTRY_CHECK.outsideRoot;
      if (inboxOpen === undefined) {
        return element.matches(selector) ? undefined : INBOX_ENTRY_CHECK.outsideResult;
      }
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
      if (inboxOpen === undefined) {
        if (check === undefined && entry.element !== null && visible(entry.element)) {
          output(elementDraw(entry));
        }
        return;
      }
      if (check !== undefined) journal?.checks.set(entry, check);
      // Another selection's entry goes to the end rule too, which never counts it and names it as
      // the reason an element of that selection in view has no valid entry.
      if (check !== undefined && check !== INBOX_ENTRY_CHECK.otherIdentifier) return;
      offered.push(entry);
      if (check === undefined) offeredOwn.add(entry);
      // The content is checked once the batch has passed, not per entry: Chromium hands over a
      // long thread's paints in batches of thousands.
      painted = true;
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
    const missedPaint = (): InboxOpenMissedPaint | undefined => {
      const last = journal?.last;
      if (journal === undefined || last === undefined || inboxOpen === undefined) return;
      const now = performance.now();
      const id = (identifier: string) => inboxOpenRecordId(inboxOpen.identifierPrefix, identifier);
      const ms = (at: number) => Math.round((at - started) * 10) / 10;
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
      const answer = endAt(last.at);
      const missing = "end" in answer ? [] : answer.missing;
      const unpainted = keepRecords(
        missing.map(({ element }) => id(element.getAttribute("elementtiming") ?? "")),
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
        return kept.beforePaint === beforePaint && act.at > kept.act.at
          ? { act, beforePaint }
          : kept;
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
      return {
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
        layout_changes: this.#layoutChanges - journal.layoutFrom,
        lower_bound: { hold: bound.hold, kept_view: KEPT_VIEW[bound.hold], ms: ms(bound.at) },
        ...(ambiguous === undefined
          ? {}
          : { ambiguous_scroll: { ...actRecord(ambiguous), limit: ambiguous.act.limit } }),
        ...(resized === undefined ? {} : { reader_resize: actRecord(resized) }),
        ...(scrolled === undefined ? {} : { reader_scroll: actRecord(scrolled) }),
        targets: demanded.length,
        unpainted: unpainted.kept,
        ...(unpainted.more > 0 ? { unpainted_more: unpainted.more } : {}),
      };
    };
    const bound = twoFrameBound(since);
    const sample = () => {
      if (!isCurrent()) {
        // A frame can come before the bound's timer: past the bound, the open ends over it.
        if (finish() && untilBound(started) === 0) inboxOpen?.overBound();
        return;
      }
      sampleColumns?.();
      if (completeContent() || frameBound !== undefined || drawing) return;
      const target = firstVisibleTarget(root, selector);
      const draw = bound(target, performance.now(), watch.queue);
      if (draw === undefined) return;
      if (inboxOpen?.support !== "supported") {
        output(draw);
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
          attempt(() => this.flush());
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
              // a box held back or a stand-in in view, names unsettled) is a late-content run,
              // never an estimate: an estimate stands for a completed result whose native paint
              // went unobserved.
              finish();
              inboxOpen.overBound();
            } else {
              output(draw, missedPaint());
            }
            decided = true;
          });
          // An open whose decision failed still ends: a completed result at its estimate, one
          // still drawing at the open's bound.
          if (!decided && isCurrent()) {
            attempt(() => {
              const left = untilBound(started);
              if (!drawing) {
                output(draw);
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
    const watch = this.watchFrames(
      root,
      journal === undefined
        ? drawn
        : (entry) => {
            journal.received.push(entry);
            drawn(entry);
          },
      sample,
      watchScroll,
      inboxOpen === undefined ? DRAW_ATTRIBUTES : INBOX_OPEN_ATTRIBUTES,
      inboxOpen === undefined
        ? undefined
        : (records) => {
            relayout();
            noteChanges(records);
            noteInsertions(records, insertions);
          },
      () => {
        if (!painted) return;
        painted = false;
        completeContent();
      }
    );
    // At the open's bound a watch with no answer yet ends the open over its bound: an earlier
    // watch's estimate can have cancelled the press's own bound, so this watch sends that mark.
    let timeout = setTimeout(() => {
      if (finish()) inboxOpen?.overBound();
    }, untilBound(started));
    if (inboxOpen !== undefined) {
      // The page may have changed while no watch observed it.
      relayout();
      if (journal !== undefined) journal.layoutFrom = this.#layoutChanges;
      root.addEventListener("load", loaded, true);
      root.addEventListener("error", loaded, true);
      root.addEventListener("transitionend", restyled, true);
      root.addEventListener("animationend", restyled, true);
      // A scroll heard before this watch's first frame answers what the commit that armed it drew,
      // and where that commit's own effects then put the column: they run after this one.
      sampleColumns?.();
      queueMicrotask(() => sampleColumns?.());
    }
    // No completion runs synchronously from replay: the first sample judges completeness, once
    // the caller has the watch's cancel handle. All live checks apply.
    for (const entry of inboxOpen?.held?.entries ?? []) drawn(entry);
    return finish;
  }

  /** A first-screen entry records a past paint, not what is visible at delivery. The mark keeps
   *  the paint of the visit's first eligible element, also when that element is removed and drawn
   *  again before Chromium reports it: a mark of the redraw would overstate the first screen.
   *  `allowPendingMarkdown` counts a Markdown body's raw text, shown while its formatting is owed,
   *  as drawn.
   *  The watch ends `PRESS_LIMIT_MS` after `since`. If no draw was sent by then and the visit is
   *  still current and shown, it gives `overBound`. A frame bound saved before then still waits
   *  for its element paint and is sent as the measured draw. */
  waitForFirstScreen(
    isCurrent: (visibility?: DrawVisibility) => boolean,
    since: number,
    root: ParentNode & Node,
    selector: string,
    done: (draw: Draw) => void,
    {
      allowPendingMarkdown,
      overBound,
      stopped,
    }: { allowPendingMarkdown: boolean; overBound: () => void; stopped: () => void }
  ): () => void {
    let first: { element: Element; identifier: string; eligibleAt: number } | undefined;
    let detachedBy: number | undefined;
    let frameBound: Draw | undefined;
    const finish = (): boolean => {
      if (!watch.stop()) return false;
      document.removeEventListener("visibilitychange", onVisibilityChange);
      clearTimeout(timeout);
      stopped();
      return true;
    };
    const output = (draw: Draw) => {
      if (finish()) done(draw);
    };
    const reportFrameBound = () => {
      if (frameBound !== undefined && isCurrent("allow-hidden")) output(frameBound);
      else finish();
    };
    const reachBound = () => {
      const shown = isCurrent();
      if (finish() && shown) overBound();
    };
    const onVisibilityChange = () => {
      if (document.hidden) reportFrameBound();
    };
    const drawn = (entry: ElementPaint) => {
      const { element, renderTime } = entry;
      const at = performance.now();
      if (!isCurrent() || !Number.isFinite(renderTime) || renderTime <= since || renderTime > at) {
        return;
      }
      if (frameBound !== undefined && at - frameBound.at >= FIRST_SCREEN_ELEMENT_WAIT_MS) {
        reportFrameBound();
        return;
      }
      // Chromium withholds detached nodes. Only the visit's first eligible match can stand in.
      if (element !== null) {
        if (!element.isConnected || !root.contains(element) || !element.matches(selector)) return;
      } else if (
        first === undefined ||
        first.element.isConnected ||
        entry.identifier !== first.identifier ||
        renderTime < first.eligibleAt ||
        (detachedBy !== undefined && renderTime > detachedBy)
      ) {
        return;
      }
      output(elementDraw(entry));
    };
    const rememberFirst = (element: Element | undefined, at: number) => {
      if (first !== undefined || element === undefined) return;
      const identifier = element.getAttribute("elementtiming");
      if (identifier) first = { element, eligibleAt: at, identifier };
    };
    const bound = twoFrameBound(since);
    const sample = () => {
      if (!isCurrent()) {
        finish();
        return;
      }
      const at = performance.now();
      const target = firstVisibleTarget(root, selector, allowPendingMarkdown);
      rememberFirst(target, at);
      if (first !== undefined && !first.element.isConnected) detachedBy ??= at;
      const draw = bound(target, at, watch.queue);
      if (draw === undefined) return;
      frameBound = draw;
      watch.pause();
      clearTimeout(timeout);
      timeout = setTimeout(reportFrameBound, FIRST_SCREEN_ELEMENT_WAIT_MS);
    };
    // A target added after our frame callback may paint before the next one.
    const onMutation = () => {
      if (first !== undefined || !isCurrent()) return;
      const at = performance.now();
      rememberFirst(firstVisibleTarget(root, selector, allowPendingMarkdown), at);
    };
    const watch = this.watchFrames(root, drawn, sample, false, FIRST_SCREEN_ATTRIBUTES, onMutation);
    let timeout = setTimeout(reachBound, untilBound(since));
    document.addEventListener("visibilitychange", onVisibilityChange);
    return finish;
  }
}
