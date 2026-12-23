import { type ColumnMove, columnMoves } from "./column-moves";
import { thePageLeftItAtThisTop } from "./readers-offset";
import { takesText } from "./text-entry";
import { INBOX_AMBIGUOUS_SCROLL, type InboxAmbiguousScrollLimit } from "./timing-contract";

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

/** One act of the reader's record: a scroll of `scroller` that the record read as the reader's or
 *  could not tell from the page's, or, with no scroller, the reader's resize of the window. */
export interface ReaderAct {
  readonly at: number;
  readonly scroller?: EventTarget;
}

/** What the reader's record holds: the latest of the reader's scrolls of each scroller (the
 *  document, for the window), the latest scroll of each reading column the watch could not tell
 *  from the page's, the reader's latest resize of the window, and every one of those acts in the
 *  order it came (`log`). */
export interface ReaderActs {
  readonly scrolls: Map<EventTarget, number>;
  readonly ambiguous: Map<EventTarget, AmbiguousScroll>;
  readonly resize: { at?: number };
  readonly log: ReaderAct[];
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
 * reading column's latest scroll the watch could not tell from the page's, and logs each such act.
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
export function watchReaderActs(root: ParentNode, acts: ReaderActs): ReaderWatch {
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
    acts.log.push({ at, scroller: column });
  };
  const scrolled = (event: Event) => {
    const at = performance.now();
    const { target } = event;
    if (target instanceof HTMLElement && target.matches(READING_COLUMN)) {
      columnScrolled(target, at);
    } else if (target !== null && (pressedOn !== undefined || at - inputAt <= READER_SCROLL_MS)) {
      acts.scrolls.set(target, at);
      acts.log.push({ at, scroller: target });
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
      if (top !== watched.top && !thePageLeftItAtThisTop(column)) continue;
      watched.shown = shownIn(column);
      watched.top = top;
    }
  };
  const resized = () => {
    acts.resize.at = performance.now();
    acts.log.push({ at: acts.resize.at });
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
export function noteInsertions(
  records: readonly MutationRecord[],
  insertions: WeakMap<Node, number>
) {
  let at: number | undefined;
  for (const record of records) {
    for (const node of record.addedNodes) {
      if (node.nodeType !== Node.ELEMENT_NODE) continue;
      at ??= performance.now();
      insertions.set(node, at);
    }
  }
}
