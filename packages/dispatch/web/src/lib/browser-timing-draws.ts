import {
  type AmbiguousScroll,
  noteInsertions,
  type ReaderAct,
  type ReaderActs,
  watchReaderActs,
} from "./inbox-open-reader-watch";
import {
  type ElementTimingSupport,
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
 *  the reader's latest resize of the window, and every one of those acts in the order it came
 *  (`readerActLog`). `sampleColumns` takes again what each reading column shows, at the result
 *  watch's arming and at each of its frames (`watchReaderActs`). From the press to that arming
 *  nothing samples a column, since a sample there costs every open a layout: a scroll in that
 *  window is read against what the column showed at the press, so it can read as ambiguous where
 *  the page drew into the column since the press. A first scroll behind the reader's input aimed
 *  at that column is still the reader's. `stop` ends the recording. */
export interface InboxPaintHold {
  readonly entries: ElementPaint[];
  readonly insertions: WeakMap<Node, number>;
  readonly readerScrolls: Map<EventTarget, number>;
  readonly ambiguousScrolls: Map<EventTarget, AmbiguousScroll>;
  readonly readerResize: { at?: number };
  readonly readerActLog: ReaderAct[];
  readonly sampleColumns: () => void;
  readonly stop: () => void;
}

export interface Draw {
  readonly at: number;
  readonly context: RenderTiming;
}

/** The times a watch's frame callbacks ran (`at`), and whether it wants a callback in every frame
 *  (`every`), not only in one a change queued. */
export interface FrameSamples {
  readonly at: number[];
  readonly every: () => boolean;
}

/** What `watchFrames` watches under `root`, and what it calls: `drawn` with each element entry,
 *  `settled` once a batch of entries has passed, `onMutation` with each batch of mutation records
 *  before it queues a sample, and `sample` in a frame a change queued. A change of an attribute
 *  outside `attributeFilter` queues nothing, and a scroll queues a sample only with `watchScroll`. */
export interface FrameWatch {
  readonly root: Node;
  readonly drawn: (entry: ElementPaint) => void;
  readonly sample: () => void;
  readonly watchScroll: boolean;
  readonly attributeFilter?: string[];
  readonly onMutation?: (records: readonly MutationRecord[]) => void;
  readonly settled?: () => void;
  readonly frames?: FrameSamples;
}

export type DrawVisibility = "visible" | "allow-hidden";

export const FIRST_SCREEN_ELEMENT_WAIT_MS = 1_000;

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
// The live view's targets sit in its front view (`data-front`). No other screen's target reads it,
// so there a change of it only queues a sample like any other change of the page.
const FIRST_SCREEN_ATTRIBUTES = [...DRAW_ATTRIBUTES, "data-front"];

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

export function twoFrameBound(since: number) {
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
export function failuresCollected(message: string) {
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
  /** Page changes any Inbox result watch saw (`waitForInboxOpen`): mutations, armings, image
   *  loads and ended opacity or visibility changes. */
  #layoutChanges = 0;

  get layoutChanges(): number {
    return this.#layoutChanges;
  }

  noteLayoutChange(): void {
    this.#layoutChanges++;
  }

  /** Starts recording an Inbox press's entries, the elements put into `root` and the reader's own
   *  scrolls and resizes, until `releaseInboxPaints`. */
  holdInboxPaints(root: ParentNode & Node): InboxPaintHold {
    const insertions = new WeakMap<Node, number>();
    const acts: ReaderActs = { ambiguous: new Map(), log: [], resize: {}, scrolls: new Map() };
    const readerActs = watchReaderActs(root, acts);
    const observer = new MutationObserver((records) => noteInsertions(records, insertions));
    observer.observe(root, { childList: true, subtree: true });
    const hold: InboxPaintHold = {
      ambiguousScrolls: acts.ambiguous,
      entries: [],
      insertions,
      readerActLog: acts.log,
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

  /** A mutation or scroll queues a sample, not a timer that polls an unchanged page. Each frame
   *  callback's time goes into `frames.at`, and while `frames.every` answers true the watch takes a
   *  callback in every frame, sampling only those a change queued. */
  watchFrames({
    root,
    drawn,
    sample,
    watchScroll,
    attributeFilter = DRAW_ATTRIBUTES,
    onMutation,
    settled,
    frames,
  }: FrameWatch) {
    let frame = 0;
    let queued = false;
    let watching = true;
    const nextFrame = () => {
      if (!watching || frame !== 0) return;
      frame = requestAnimationFrame(() => {
        frame = 0;
        frames?.at.push(performance.now());
        const changed = queued;
        queued = false;
        // A watcher that fails while the queued entries are drained must not cost this frame's
        // sample.
        const { attempt, rethrow } = failuresCollected("A frame's draw watch failed");
        if (changed) {
          attempt(() => this.flush());
          if (watching) attempt(sample);
        }
        if (frames?.every() === true) nextFrame();
        rethrow();
      });
    };
    const queue = () => {
      queued = true;
      nextFrame();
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
      /** Takes the next frame's callback, sampling it only where a change queued it. */
      nextFrame,
      pause,
      queue,
      stop: () => {
        pause();
        return this.#drawings.delete(drawn);
      },
    };
  }

  /** The watch ends when the step that waits for the draw reaches `PRESS_LIMIT_MS` from `since`. */
  waitForDraw(
    isCurrent: () => boolean,
    since: number,
    root: ParentNode & Node,
    selector: string,
    done: (draw: Draw) => void,
    { stopped }: { stopped: () => void }
  ): () => void {
    const finish = (): boolean => {
      if (!watch.stop()) return false;
      clearTimeout(timeout);
      stopped();
      return true;
    };
    const output = (draw: Draw) => {
      if (finish()) done(draw);
    };
    const drawn = (entry: ElementPaint) => {
      const { element, renderTime } = entry;
      if (
        isCurrent() &&
        Number.isFinite(renderTime) &&
        renderTime > since &&
        element?.isConnected &&
        root.contains(element) &&
        element.matches(selector) &&
        visible(element)
      ) {
        output(elementDraw(entry));
      }
    };
    const bound = twoFrameBound(since);
    const sample = () => {
      if (!isCurrent()) {
        finish();
        return;
      }
      const target = firstVisibleTarget(root, selector);
      const draw = bound(target, performance.now(), watch.queue);
      if (draw !== undefined) output(draw);
    };
    const watch = this.watchFrames({ drawn, root, sample, watchScroll: false });
    const timeout = setTimeout(finish, untilBound(since));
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
    const watch = this.watchFrames({
      attributeFilter: FIRST_SCREEN_ATTRIBUTES,
      drawn,
      onMutation,
      root,
      sample,
      watchScroll: false,
    });
    let timeout = setTimeout(reachBound, untilBound(since));
    document.addEventListener("visibilitychange", onVisibilityChange);
    return finish;
  }
}
