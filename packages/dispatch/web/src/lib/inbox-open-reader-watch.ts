import { type ColumnMove, columnMoves } from "./column-moves";
import { thePageLeftItAtThisTop } from "./readers-offset";
import { takesText } from "./text-entry";
import { INBOX_AMBIGUOUS_SCROLL, type InboxAmbiguousScrollLimit } from "./timing-contract";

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
const READER_SCROLL_MS = 1_000;
const READING_COLUMN = "[data-inbox-pane-scroller]";

function offsetIn(column: HTMLElement, element: Element): number {
  const port = column.getBoundingClientRect().top + column.clientTop;
  return element.getBoundingClientRect().top - port + column.scrollTop;
}

interface ShownAt {
  readonly element: Element;
  readonly offset: number;
  readonly height: number;
  readonly beside?: true;
}

type Shown = readonly (readonly ShownAt[])[];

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

interface WatchedColumn {
  readonly moved: () => ColumnMove | undefined;
  top: number;
  shown: Shown;
}

export interface AmbiguousScroll {
  readonly at: number;
  readonly limit: InboxAmbiguousScrollLimit;
}

export interface ReaderAct {
  readonly at: number;
  readonly scroller?: EventTarget;
}

export interface ReaderActs {
  readonly scrolls: Map<EventTarget, number>;
  readonly ambiguous: Map<EventTarget, AmbiguousScroll>;
  readonly resize: { at?: number };
  readonly log: ReaderAct[];
}

function leftTheChoice(element: Element): boolean {
  return !element.isConnected || getComputedStyle(element).overflowAnchor === "none";
}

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

interface ReaderWatch {
  readonly sampleColumns: () => void;
  readonly stop: () => void;
}

export function watchReaderActs(root: ParentNode, acts: ReaderActs): ReaderWatch {
  let inputAt = Number.NEGATIVE_INFINITY;
  let pressedOn: Element | undefined;
  let lastPressed: EventTarget | null = null;
  const aimedAt = new WeakMap<Element, number>();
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
