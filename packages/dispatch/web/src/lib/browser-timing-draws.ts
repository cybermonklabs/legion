import { PRESS_LIMIT_MS, RENDER_SOURCE, type RenderTiming } from "./timing-contract";

export interface ElementPaint extends PerformanceEntry {
  readonly element: Element | null;
  readonly renderTime: number;
}

export interface Draw {
  readonly at: number;
  readonly context: RenderTiming;
}

export type DrawVisibility = "visible" | "allow-hidden";

const FIRST_SCREEN_ELEMENT_WAIT_MS = 1_000;
export const DRAW_ATTRIBUTES = [
  "aria-hidden",
  "class",
  "data-markdown-pending",
  "elementtiming",
  "hidden",
];

export function visible(element: Element): boolean {
  if (element.closest("[hidden], [aria-hidden=true], [data-markdown-pending]") !== null)
    return false;
  if (element.checkVisibility?.({ opacityProperty: true, visibilityProperty: true }) === false) {
    return false;
  }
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

export function boundedDraw(lower: number, at: number): Draw {
  return { at, context: { render_bound_ms: at - lower, render_source: RENDER_SOURCE.frameBound } };
}

export class BrowserDraws {
  #observer: PerformanceObserver | undefined;
  readonly #drawings = new Set<(entry: ElementPaint) => void>();

  observe(): void {
    this.#observer = new PerformanceObserver((list) => this.#accept(list.getEntries()));
    this.#observer.observe({ buffered: true, type: "element" });
  }

  #accept(entries: PerformanceEntry[]): void {
    for (const entry of entries as ElementPaint[]) {
      for (const draw of this.#drawings) draw(entry);
    }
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
    attributeFilter = DRAW_ATTRIBUTES
  ) {
    let frame = 0;
    let watching = true;
    const queue = () => {
      if (!watching || frame !== 0) return;
      frame = requestAnimationFrame(() => {
        frame = 0;
        this.flush();
        if (watching) sample();
      });
    };
    const observer = new MutationObserver(queue);
    const pause = () => {
      if (!watching) return;
      watching = false;
      observer.disconnect();
      if (watchScroll) window.removeEventListener("scroll", queue, true);
      if (frame !== 0) cancelAnimationFrame(frame);
    };
    this.#drawings.add(drawn);
    observer.observe(root, {
      attributeFilter,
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

  /** Prefer an Element Timing paint. Otherwise report the measured two-frame upper bound, not
   * an exact paint. Only first screens hold that bound for a delayed Element Timing entry. */
  waitForDraw(
    isCurrent: (visibility?: DrawVisibility) => boolean,
    since: number,
    root: ParentNode & Node,
    selector: string,
    done: (draw: Draw) => void,
    {
      firstScreen = false,
      stopped,
      timeoutMs = PRESS_LIMIT_MS,
      watchScroll = false,
    }: { firstScreen?: boolean; stopped: () => void; timeoutMs?: number; watchScroll?: boolean }
  ): () => void {
    let lower: number | undefined;
    let target: Element | undefined;
    let frameBound: Draw | undefined;
    const finish = (): boolean => {
      if (!watch.stop()) return false;
      if (firstScreen) document.removeEventListener("visibilitychange", onVisibilityChange);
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
    const onVisibilityChange = () => {
      if (document.hidden) reportFrameBound();
    };
    // For a first screen, the entry records what painted, not what is visible at delivery.
    const drawn = (entry: ElementPaint) => {
      if (
        !isCurrent() ||
        !Number.isFinite(entry.renderTime) ||
        entry.renderTime <= since ||
        entry.element === null ||
        !root.contains(entry.element) ||
        !entry.element.matches(selector) ||
        (!firstScreen && !visible(entry.element))
      )
        return;
      if (
        frameBound !== undefined &&
        performance.now() - frameBound.at >= FIRST_SCREEN_ELEMENT_WAIT_MS
      ) {
        reportFrameBound();
        return;
      }
      output(elementDraw(entry));
    };
    const bound = () => {
      if (!isCurrent()) {
        finish();
        return;
      }
      let result: Element | undefined;
      for (const found of root.querySelectorAll(selector)) {
        if (!visible(found)) continue;
        result = found;
        break;
      }
      if (result === undefined) {
        target = undefined;
        lower = undefined;
        return;
      }
      const at = performance.now();
      if (at <= since) {
        watch.queue();
        return;
      }
      if (target !== result || lower === undefined) {
        target = result;
        lower = at;
        watch.queue();
        return;
      }
      const draw = boundedDraw(lower, at);
      if (!firstScreen) {
        output(draw);
        return;
      }
      frameBound = draw;
      watch.pause();
      clearTimeout(timeout);
      timeout = setTimeout(reportFrameBound, FIRST_SCREEN_ELEMENT_WAIT_MS);
    };
    const watch = this.watchFrames(root, drawn, bound, watchScroll);
    let timeout = setTimeout(finish, timeoutMs);
    if (firstScreen) document.addEventListener("visibilitychange", onVisibilityChange);
    return finish;
  }
}
