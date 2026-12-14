import {
  type ElementTimingSupport,
  INBOX_OPEN_BODY_ATTRIBUTE,
  INBOX_OPEN_LATER_ATTRIBUTE,
  PRESS_LIMIT_MS,
  RENDER_SOURCE,
  type RenderTiming,
} from "./timing-contract";

export interface ElementPaint extends PerformanceEntry {
  readonly element: Element | null;
  readonly identifier: string;
  readonly renderTime: number;
}

export interface InboxPaint {
  readonly at: number;
  readonly identifier: string;
}

/** Entries collected from an Inbox press, before its result watch can arm. A clipped paint is
 *  never replayed as a visible one: its body needs a fresh target and a new native paint. Each
 *  clipped element keeps the render time of its latest clipped paint. */
export interface InboxPaintHold {
  readonly entries: ElementPaint[];
  readonly clipped: WeakMap<Element, number>;
  watchers: number;
}

/** A shown Inbox body without a visible witness, or one whose visible target's latest paint was
 *  clipped: its renewal owner decides whether the page changed enough to renew it. */
export interface InboxOpenRecovery {
  readonly body: Element;
  readonly clipped?: { readonly target: Element; readonly renderTime: number };
}

export function latestInboxPaint(
  visibleTargets: ReadonlyMap<Element, string>,
  paints: ReadonlyMap<Element, InboxPaint>
): number | undefined {
  if (visibleTargets.size === 0) return;
  let latest = 0;
  for (const [element, identifier] of visibleTargets) {
    const paint = paints.get(element);
    if (paint === undefined || paint.identifier !== identifier) return;
    latest = Math.max(latest, paint.at);
  }
  return latest;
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
// An inline style can hide, show or move a holder without any other counted change.
const INBOX_OPEN_ATTRIBUTES = [...DRAW_ATTRIBUTES, INBOX_OPEN_BODY_ATTRIBUTE, "style"];
const INBOX_OPEN_BODIES = `[${INBOX_OPEN_BODY_ATTRIBUTE}]`;
// The live view's targets sit in its front view (`data-front`). No other screen's target reads it,
// so there a change of it only queues a sample like any other change of the page.
const FIRST_SCREEN_ATTRIBUTES = [...DRAW_ATTRIBUTES, "data-front"];
/** The ratios at which the visibility observer reports: a holder entering or leaving view, and one
 *  only touching an edge starting or stopping to overlap it, which `boxInView` tells apart. */
const VIEW_CROSSINGS = [0, 1e-6];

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
 *  `PRESS_LIMIT_MS`: none once it has. */
export function untilBound(started: number): number {
  return Math.max(0, started + PRESS_LIMIT_MS - performance.now());
}

export class BrowserDraws {
  #observer: PerformanceObserver | undefined;
  /** Each watcher's per-entry callback, and what it runs once a batch of entries has passed. */
  readonly #drawings = new Map<(entry: ElementPaint) => void, (() => void) | undefined>();
  readonly #inboxHolds = new Set<InboxPaintHold>();
  /** Page changes any Inbox result watch saw: mutations, armings, candidate holders crossing into
   *  or out of view, image loads and ended opacity or visibility changes. A watch armed again for
   *  the same body never reuses a count an earlier watch gave its renewal owner. */
  #layoutChanges = 0;

  holdInboxPaints(): InboxPaintHold {
    const hold: InboxPaintHold = { clipped: new WeakMap(), entries: [], watchers: 0 };
    this.#inboxHolds.add(hold);
    return hold;
  }

  releaseInboxPaints(hold: InboxPaintHold): void {
    this.#inboxHolds.delete(hold);
    hold.entries.length = 0;
  }

  observe(): void {
    this.#observer = new PerformanceObserver((list) => this.#accept(list.getEntries()));
    this.#observer.observe({ buffered: true, type: "element" });
  }

  #accept(entries: PerformanceEntry[]): void {
    if (entries.length === 0) return;
    for (const entry of entries as ElementPaint[]) {
      for (const hold of this.#inboxHolds) {
        // Once the result watch is armed it makes this same check, and saves its rejections in
        // the hold's map. Before then the collector must not keep a clipped paint as visible.
        if (hold.watchers === 0 && entry.element !== null && !visible(entry.element)) {
          hold.clipped.set(entry.element, entry.renderTime);
        }
        hold.entries.push(entry);
      }
      for (const draw of this.#drawings.keys()) draw(entry);
    }
    for (const settled of this.#drawings.values()) settled?.();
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
    onMutation?: () => void,
    settled?: () => void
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
    const observer = new MutationObserver(
      onMutation === undefined
        ? queue
        : () => {
            onMutation();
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

  /** Chromium can deliver the Inbox's body paints after the frames that estimated its draw. */
  waitForDraw(
    isCurrent: () => boolean,
    since: number,
    root: ParentNode & Node,
    selector: string,
    done: (draw: Draw, estimateAt?: number) => void,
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
        readonly held?: InboxPaintHold;
        /** The selector of a body's candidate holders, whose visibility the watch observes. */
        readonly candidates: string;
        readonly recover: (requests: readonly InboxOpenRecovery[], layout: number) => void;
      };
    }
  ): () => void {
    let frameBound: Draw | undefined;
    let painted = false;
    const paints = inboxOpen === undefined ? undefined : new Map<Element, InboxPaint>();
    const visibleTargets = inboxOpen === undefined ? undefined : new Map<Element, string>();
    const clipped =
      inboxOpen === undefined
        ? undefined
        : (inboxOpen.held?.clipped ?? new WeakMap<Element, number>());
    const owner = root.ownerDocument ?? document;
    // Mutations, a candidate holder crossing into or out of view, an image loading, and an opacity
    // or visibility transition or animation ending can each change which holder is usable;
    // selection and focus changes only queue a sample, whose renewal owner judges them against the
    // body itself.
    const relayout = () => {
      this.#layoutChanges++;
    };
    const pageChanged = () => {
      relayout();
      watch.queue();
    };
    const inBody = (target: EventTarget | null) =>
      target instanceof Element &&
      (target.closest(INBOX_OPEN_BODIES) !== null ||
        target.querySelector(INBOX_OPEN_BODIES) !== null);
    // The observer reports a box crossing the edge of the view; an image growing from nothing where
    // it lies, or an opacity or visibility that a transition or an animation ends, crosses none.
    const loaded = (event: Event) => {
      if (event.target instanceof HTMLImageElement && inBody(event.target)) pageChanged();
    };
    const restyled = (event: Event) => {
      const property = "propertyName" in event ? event.propertyName : undefined;
      if (
        (property === undefined || property === "opacity" || property === "visibility") &&
        inBody(event.target)
      ) {
        pageChanged();
      }
    };
    // A scroll, a resize, or a font or an image above a holder can each move it into or out of
    // view, so the watch observes the visibility itself rather than each of those causes.
    let sight: IntersectionObserver | undefined;
    let answers: WeakMap<Element, boolean> | undefined;
    const observeCandidates = (body: Element) => {
      if (inboxOpen === undefined) return;
      if (sight === undefined || answers === undefined) {
        const known = new WeakMap<Element, boolean>();
        const observer = new IntersectionObserver(
          (entries) => {
            let changed = false;
            for (const { intersectionRect, isIntersecting, target } of entries) {
              // A holder's removal is a mutation the watch already counts.
              if (!target.isConnected) {
                observer.unobserve(target);
                known.delete(target);
                continue;
              }
              const inView =
                isIntersecting && intersectionRect.width > 0 && intersectionRect.height > 0;
              if (known.get(target) === inView) continue;
              known.set(target, inView);
              changed = true;
            }
            if (changed) pageChanged();
          },
          { threshold: VIEW_CROSSINGS }
        );
        sight = observer;
        answers = known;
        root.addEventListener("load", loaded, true);
        root.addEventListener("transitionend", restyled, true);
        root.addEventListener("animationend", restyled, true);
      }
      for (const holder of body.querySelectorAll(inboxOpen.candidates)) {
        if (answers.has(holder)) continue;
        // The answer this decision's layout gives: any report that differs, the first included,
        // is a change the decision did not see.
        answers.set(holder, boxInView(holder));
        sight.observe(holder);
      }
    };
    if (inboxOpen?.held !== undefined) inboxOpen.held.watchers++;
    const finish = (): boolean => {
      if (!watch.stop()) return false;
      clearTimeout(timeout);
      if (inboxOpen !== undefined) {
        owner.removeEventListener("selectionchange", watch.queue);
        owner.removeEventListener("focusin", watch.queue, true);
        owner.removeEventListener("focusout", watch.queue, true);
      }
      if (sight !== undefined) {
        sight.disconnect();
        root.removeEventListener("load", loaded, true);
        root.removeEventListener("transitionend", restyled, true);
        root.removeEventListener("animationend", restyled, true);
      }
      if (inboxOpen?.held !== undefined) inboxOpen.held.watchers--;
      stopped();
      return true;
    };
    const output = (draw: Draw) => {
      if (finish()) done(draw, frameBound?.at);
    };
    const completeContent = (): boolean => {
      if (inboxOpen === undefined || paints === undefined || visibleTargets === undefined) {
        return false;
      }
      visibleTargets.clear();
      // Each visibility read lays the page out, so a body's answer is kept for this pass and a
      // target in a body that is not shown takes none of its own: a long thread holds thousands
      // of targets, nearly all of them below the fold.
      const shown = new Map<Element, boolean>();
      const bodyShown = (body: Element): boolean => {
        let answer = shown.get(body);
        if (answer === undefined) {
          answer = body.closest(selector) !== null && visible(body, true);
          shown.set(body, answer);
        }
        return answer;
      };
      for (const element of root.querySelectorAll("[elementtiming]")) {
        const identifier = element.getAttribute("elementtiming");
        if (
          identifier === null ||
          !identifier.startsWith(inboxOpen.identifierPrefix) ||
          identifier.length === inboxOpen.identifierPrefix.length ||
          element.closest(selector) === null
        ) {
          continue;
        }
        const body = element.closest(INBOX_OPEN_BODIES);
        if ((body !== null && !bodyShown(body)) || !visible(element, true)) continue;
        if (element.closest("[data-markdown-pending]") !== null) return false;
        visibleTargets.set(element, identifier);
      }
      // A visible body can precede the final text that Chromium is allowed to time.
      let bodies = 0;
      const unwitnessed: Element[] = [];
      for (const body of root.querySelectorAll(INBOX_OPEN_BODIES)) {
        if (!bodyShown(body)) continue;
        bodies++;
        if (body.closest("[data-markdown-pending]") !== null) return false;
        for (const pending of body.querySelectorAll("[data-markdown-pending]")) {
          if (visible(pending, true)) return false;
        }
        let witnessed = false;
        for (const element of visibleTargets.keys()) {
          if (body.contains(element)) {
            witnessed = true;
            break;
          }
        }
        if (!witnessed) unwitnessed.push(body);
      }
      if (unwitnessed.length > 0) {
        for (const body of unwitnessed) observeCandidates(body);
        inboxOpen.recover(
          unwitnessed.map((body) => ({ body })),
          this.#layoutChanges
        );
        return false;
      }
      if (bodies === 0) return false;
      for (const later of root.querySelectorAll(`[${INBOX_OPEN_LATER_ATTRIBUTE}]`)) {
        if (later.closest(selector) !== null && visible(later, true)) return false;
      }
      const at = latestInboxPaint(visibleTargets, paints);
      if (at === undefined) {
        const rejected: InboxOpenRecovery[] = [];
        for (const element of visibleTargets.keys()) {
          const renderTime = clipped?.get(element);
          const body = element.closest(INBOX_OPEN_BODIES);
          if (renderTime !== undefined && body !== null) {
            observeCandidates(body);
            rejected.push({ body, clipped: { renderTime, target: element } });
          }
        }
        if (rejected.length > 0) inboxOpen.recover(rejected, this.#layoutChanges);
        return false;
      }
      output({ at, context: { render_source: RENDER_SOURCE.element } });
      return true;
    };
    const drawn = (entry: ElementPaint) => {
      const { element, renderTime } = entry;
      if (
        isCurrent() &&
        Number.isFinite(renderTime) &&
        renderTime > since &&
        element?.isConnected &&
        root.contains(element) &&
        (inboxOpen === undefined
          ? element.matches(selector)
          : element.closest(selector) !== null &&
            entry.identifier.startsWith(inboxOpen.identifierPrefix) &&
            entry.identifier.length > inboxOpen.identifierPrefix.length &&
            entry.identifier === element.getAttribute("elementtiming") &&
            renderTime <= performance.now() &&
            renderTime - started < PRESS_LIMIT_MS)
      ) {
        if (!visible(element)) {
          clipped?.set(element, renderTime);
          return;
        }
        if (paints === undefined) {
          output(elementDraw(entry));
        } else {
          const prior = paints.get(element);
          if (
            prior === undefined ||
            prior.identifier !== entry.identifier ||
            renderTime < prior.at
          ) {
            paints.set(element, { at: renderTime, identifier: entry.identifier });
          }
          // The content is checked once the batch has passed, not per entry: Chromium hands over
          // a long thread's paints in batches of thousands.
          painted = true;
        }
      }
    };
    const bound = twoFrameBound(since);
    const sample = () => {
      if (!isCurrent()) {
        finish();
        return;
      }
      if (completeContent() || frameBound !== undefined) return;
      const target = firstVisibleTarget(root, selector);
      const draw = bound(target, performance.now(), watch.queue);
      if (draw === undefined) return;
      if (inboxOpen?.support !== "supported") {
        output(draw);
        return;
      }
      frameBound = draw;
      clearTimeout(timeout);
      timeout = setTimeout(() => {
        if (isCurrent()) output(draw);
        else finish();
      }, FIRST_SCREEN_ELEMENT_WAIT_MS);
      inboxOpen.estimated();
    };
    const watch = this.watchFrames(
      root,
      drawn,
      sample,
      watchScroll,
      inboxOpen === undefined ? DRAW_ATTRIBUTES : INBOX_OPEN_ATTRIBUTES,
      inboxOpen === undefined ? undefined : relayout,
      () => {
        if (!painted) return;
        painted = false;
        completeContent();
      }
    );
    let timeout = setTimeout(finish, untilBound(started));
    if (inboxOpen !== undefined) {
      // The page may have changed while no watch observed it.
      relayout();
      owner.addEventListener("selectionchange", watch.queue);
      owner.addEventListener("focusin", watch.queue, true);
      owner.addEventListener("focusout", watch.queue, true);
    }
    // No completion runs synchronously from replay: the first sample judges completeness, once
    // the caller has the watch's cancel handle. The commit's lower bound and all live checks apply.
    for (const entry of inboxOpen?.held?.entries ?? []) {
      if (entry.element !== null && clipped?.has(entry.element)) continue;
      drawn(entry);
    }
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
