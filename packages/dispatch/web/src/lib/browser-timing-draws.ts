import {
  type ElementTimingSupport,
  INBOX_ENTRY_CHECK,
  INBOX_OPEN_BODY_ATTRIBUTE,
  INBOX_OPEN_INCOMPLETE,
  INBOX_OPEN_LATER_ATTRIBUTE,
  INBOX_OPEN_NAMING_ATTRIBUTE,
  INBOX_OPEN_RECORD_LIMIT,
  INBOX_RENEWAL_OUTCOME,
  type InboxEntryCheck,
  type InboxOpenIncomplete,
  type InboxOpenMissedPaint,
  type InboxRenewalOutcome,
  type InboxRenewalReason,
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

export interface InboxPaint {
  readonly at: number;
  readonly identifier: string;
}

/** Entries collected from an Inbox press, before its result watch can arm. A clipped paint is
 *  never replayed as a visible one: its body needs a fresh target and a new native paint. Each
 *  clipped element keeps the render time of its latest clipped paint. `renewals` are the body
 *  renewals made from the press, which a missed-paint record names. */
export interface InboxPaintHold {
  readonly entries: ElementPaint[];
  readonly clipped: WeakMap<Element, number>;
  readonly renewals: InboxOpenRenewalEvent[];
  watchers: number;
}

/** One renewal of a body while an open waited for its paint (`inbox-open-paint.tsx`). */
export interface InboxOpenRenewalEvent {
  readonly at: number;
  readonly identifier: string;
  readonly reason: InboxRenewalReason;
  readonly outcome: InboxRenewalOutcome;
}

/** A shown Inbox body without a visible witness; one whose visible target's latest paint was
 *  clipped; or one whose visible target has no accepted paint although the browser reported a
 *  paint of the result from a frame whose paint phase started at `paintTime`: its renewal owner
 *  decides whether the page changed enough to renew it. */
export interface InboxOpenRecovery {
  readonly body: Element;
  readonly clipped?: { readonly target: Element; readonly renderTime: number };
  readonly unreported?: { readonly target: Element; readonly paintTime: number };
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
// a result waits on settle by an attribute alone.
const INBOX_OPEN_ATTRIBUTES = [
  ...DRAW_ATTRIBUTES,
  INBOX_OPEN_BODY_ATTRIBUTE,
  INBOX_OPEN_NAMING_ATTRIBUTE,
  "style",
];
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
 *  `PRESS_LIMIT_MS`: none once it has. */
export function untilBound(started: number): number {
  return Math.max(0, started + PRESS_LIMIT_MS - performance.now());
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
  /** Page changes any Inbox result watch saw: mutations, armings, candidate holders crossing into
   *  or out of view, image loads and ended opacity or visibility changes. A watch armed again for
   *  the same body never reuses a count an earlier watch gave its renewal owner. */
  #layoutChanges = 0;

  holdInboxPaints(): InboxPaintHold {
    const hold: InboxPaintHold = { clipped: new WeakMap(), entries: [], renewals: [], watchers: 0 };
    this.#inboxHolds.add(hold);
    return hold;
  }

  releaseInboxPaints(hold: InboxPaintHold): void {
    this.#inboxHolds.delete(hold);
    hold.entries.length = 0;
    hold.renewals.length = 0;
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
      for (const hold of this.#inboxHolds) {
        // Once the result watch is armed it makes this same check, and saves its rejections in
        // the hold's map. Before then the collector must not keep a clipped paint as visible.
        if (
          hold.watchers === 0 &&
          entry.element !== null &&
          (paintedOutOfView(entry) || !visible(entry.element))
        ) {
          hold.clipped.set(entry.element, entry.renderTime);
        }
        hold.entries.push(entry);
      }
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
   *  An Inbox open ends at a native paint only while the Inbox's styles keep three premises this
   *  code cannot check: no box stands between a text block and its words unless renewal names it a
   *  holder of words (`INBOX_OPEN_CANDIDATES`), no result fades in from opacity 0, and the Inbox
   *  loads no web font. Break one and Chromium makes no Element Timing entry for the target in
   *  time (it credits text to the box that paints it, and records nothing painted at opacity 0 or
   *  before its font), so the open ends at a frame estimate. */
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
        readonly held?: InboxPaintHold;
        /** The selector of a body's candidate holders, whose visibility the watch observes. */
        readonly candidates: string;
        readonly recover: (requests: readonly InboxOpenRecovery[], layout: number) => void;
        /** The renewals reported to the watch's own claim on renewal, from its arming. */
        readonly renewals: readonly InboxOpenRenewalEvent[];
      };
    }
  ): () => void {
    let frameBound: Draw | undefined;
    let painted = false;
    const paints = inboxOpen === undefined ? undefined : new Map<Element, InboxPaint>();
    // A renewal that keeps its element asks the browser for a new paint of that same element, so
    // the element's paint from a frame before it no longer stands for the body: only a later
    // frame's does. A frame is judged by when its paint phase began, where the browser says. The
    // press's hold has every renewal since the press, so a watch armed again knows those made
    // before it.
    const retainedAt = new Map<string, number>();
    const paintPhases = new Map<Element, number>();
    let retainedFolded = 0;
    const foldRetained = (): void => {
      const renewals = inboxOpen?.held?.renewals ?? inboxOpen?.renewals ?? [];
      for (; retainedFolded < renewals.length; retainedFolded++) {
        const renewal = renewals[retainedFolded];
        if (renewal?.outcome !== INBOX_RENEWAL_OUTCOME.retained || paints === undefined) continue;
        retainedAt.set(renewal.identifier, renewal.at);
        for (const [element, paint] of paints) {
          const phase = paintPhases.get(element) ?? paint.at;
          if (paint.identifier === renewal.identifier && phase < renewal.at) paints.delete(element);
        }
      }
    };
    const visibleTargets = inboxOpen === undefined ? undefined : new Map<Element, string>();
    const clipped =
      inboxOpen === undefined
        ? undefined
        : (inboxOpen.held?.clipped ?? new WeakMap<Element, number>());
    // The latest paint phase of a frame that painted part of the result and that the browser
    // reported to this watch, taken or clipped. A frame reports every element it first painted
    // together, so a visible target renewed before that paint phase that still has no accepted
    // paint got none the watch could take from that frame, and is renewed once. `renderTime`
    // cannot say this: a frame painted before the renewal can be presented after it.
    let reported = Number.NEGATIVE_INFINITY;
    const owner = root.ownerDocument ?? document;
    // What an estimate's missed-paint record names, kept only for an Inbox open: every entry from
    // the press with the check it stopped at, the target changes and recoveries the watch saw, and
    // the check its last pass stopped at.
    const journal =
      inboxOpen === undefined
        ? undefined
        : {
            checks: new Map<ElementPaint, InboxEntryCheck>(),
            received: [...(inboxOpen.held?.entries ?? [])],
            held: inboxOpen.held?.entries.length ?? 0,
            renewals: [...(inboxOpen.held?.renewals ?? [])],
            changes: [] as { at: number; change: InboxTargetChange; identifier: string }[],
            recover: { bodies: 0, clipped: 0, unreported: 0 },
            layoutFrom: 0,
            last: undefined as { at: number; check: InboxOpenIncomplete } | undefined,
          };
    const ownTarget = (identifier: string | null | undefined): string | undefined =>
      inboxOpen !== undefined &&
      identifier?.startsWith(inboxOpen.identifierPrefix) === true &&
      identifier.length > inboxOpen.identifierPrefix.length
        ? identifier
        : undefined;
    const targetsIn = (node: Node): string[] => {
      if (!(node instanceof Element)) return [];
      const found: string[] = [];
      const own = ownTarget(node.getAttribute("elementtiming"));
      if (own !== undefined) found.push(own);
      if (node.childElementCount === 0) return found;
      for (const element of node.querySelectorAll("[elementtiming]")) {
        const inside = ownTarget(element.getAttribute("elementtiming"));
        if (inside !== undefined) found.push(inside);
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
        const was = ownTarget(record.oldValue);
        const now = ownTarget(after.get(record));
        if (was === now) continue;
        if (was !== undefined) note("untagged", was);
        if (now !== undefined) note("tagged", now);
      }
    };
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
    // it lies, a picture ending its load either way, or an opacity or visibility that a transition
    // or an animation ends, crosses none.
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
        root.addEventListener("error", loaded, true);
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
        root.removeEventListener("error", loaded, true);
        root.removeEventListener("transitionend", restyled, true);
        root.removeEventListener("animationend", restyled, true);
      }
      if (inboxOpen?.held !== undefined) inboxOpen.held.watchers--;
      stopped();
      return true;
    };
    const output = (draw: Draw, missed?: InboxOpenMissedPaint) => {
      if (finish()) done(draw, frameBound?.at, missed);
    };
    // Whether the last completion pass found the result still drawing: a visible body's Markdown
    // pending, a visible picture still loading, a stand-in for replies still to draw in view, or a
    // byline in view whose session the agent registry has not settled. No frame bound is taken
    // then, so the one-second wait for a native paint starts only once the result is drawn.
    let drawing = false;
    const laterInView = (): boolean => {
      for (const later of root.querySelectorAll(`[${INBOX_OPEN_LATER_ATTRIBUTE}]`)) {
        if (later.closest(selector) !== null && visible(later, true)) return true;
      }
      return false;
    };
    const namesPending = (): boolean => {
      for (const byline of root.querySelectorAll(`[${INBOX_OPEN_NAMING_ATTRIBUTE}]`)) {
        if (byline.closest(selector) !== null && visible(byline)) return true;
      }
      return false;
    };
    // When a pass last found the result drawn after one that found it drawing: the one-second wait
    // for its native paint counts from then.
    let drawnAt: number | undefined;
    const stopAt = (check: InboxOpenIncomplete): false => {
      const at = performance.now();
      if (journal !== undefined) journal.last = { at, check };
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
    /** `recover` is false for the estimate timer's pass: where the watch ends there, a renewal it
     *  asked for could not paint first, and its record names only the renewals the wait had;
     *  where the wait goes on, the next frame's pass asks for them. */
    const completeContent = (recover = true): boolean => {
      foldRetained();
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
        if (element.closest("[data-markdown-pending]") !== null) {
          return stopAt(INBOX_OPEN_INCOMPLETE.pendingMarkdown);
        }
        // Chromium makes no entry for an image until it has fully loaded, though its box can
        // stand on the page from its first byte; a failed load ends the wait as a loaded one does.
        if (element instanceof HTMLImageElement && !element.complete) {
          if (body !== null) observeCandidates(body);
          return stopAt(INBOX_OPEN_INCOMPLETE.pictureLoading);
        }
        visibleTargets.set(element, identifier);
      }
      // A visible body can precede the final text that Chromium is allowed to time.
      let bodies = 0;
      const unwitnessed: Element[] = [];
      for (const body of root.querySelectorAll(INBOX_OPEN_BODIES)) {
        if (!bodyShown(body)) continue;
        bodies++;
        if (body.closest("[data-markdown-pending]") !== null) {
          return stopAt(INBOX_OPEN_INCOMPLETE.pendingMarkdown);
        }
        for (const pending of body.querySelectorAll("[data-markdown-pending]")) {
          if (visible(pending, true)) return stopAt(INBOX_OPEN_INCOMPLETE.pendingMarkdown);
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
        if (recover) {
          for (const body of unwitnessed) observeCandidates(body);
          inboxOpen.recover(
            unwitnessed.map((body) => ({ body })),
            this.#layoutChanges
          );
          if (journal !== undefined) journal.recover.bodies += unwitnessed.length;
        }
        return stopAt(INBOX_OPEN_INCOMPLETE.bodyWithoutTarget);
      }
      if (bodies === 0) return stopAt(INBOX_OPEN_INCOMPLETE.noBody);
      if (laterInView()) return stopAt(INBOX_OPEN_INCOMPLETE.laterShown);
      // The bodies may all have painted, and a byline in view beside them still change its name or
      // its state mark once the registry settles; their paints are kept meanwhile.
      if (namesPending()) return stopAt(INBOX_OPEN_INCOMPLETE.namesPending);
      const at = latestInboxPaint(visibleTargets, paints);
      if (at === undefined) {
        const rejected: InboxOpenRecovery[] = [];
        for (const [element, identifier] of visibleTargets) {
          const renderTime = clipped?.get(element);
          const body = element.closest(INBOX_OPEN_BODIES);
          if (body === null) continue;
          if (renderTime !== undefined) {
            observeCandidates(body);
            rejected.push({ body, clipped: { renderTime, target: element } });
          } else if (
            reported !== Number.NEGATIVE_INFINITY &&
            paints.get(element)?.identifier !== identifier
          ) {
            observeCandidates(body);
            rejected.push({ body, unreported: { paintTime: reported, target: element } });
          }
        }
        if (recover && rejected.length > 0) {
          inboxOpen.recover(rejected, this.#layoutChanges);
          if (journal !== undefined) {
            for (const { clipped: paint } of rejected) {
              journal.recover[paint === undefined ? "unreported" : "clipped"]++;
            }
          }
        }
        return stopAt(INBOX_OPEN_INCOMPLETE.targetUnpainted);
      }
      output({ at, context: { render_source: RENDER_SOURCE.element } });
      return true;
    };
    /** The first check `entry` fails, in the order the watch makes them; none for a paint of the
     *  result that the watch may take once it is visible. */
    const rejection = (entry: ElementPaint): InboxEntryCheck | undefined => {
      const { element, renderTime } = entry;
      if (!isCurrent()) return INBOX_ENTRY_CHECK.notCurrent;
      if (!Number.isFinite(renderTime)) return INBOX_ENTRY_CHECK.noRenderTime;
      if (renderTime <= since) return INBOX_ENTRY_CHECK.beforeCommit;
      if (!element?.isConnected) {
        return element ? INBOX_ENTRY_CHECK.disconnected : INBOX_ENTRY_CHECK.noElement;
      }
      if (!root.contains(element)) return INBOX_ENTRY_CHECK.outsideRoot;
      if (inboxOpen === undefined) {
        return element.matches(selector) ? undefined : INBOX_ENTRY_CHECK.outsideResult;
      }
      if (element.closest(selector) === null) return INBOX_ENTRY_CHECK.outsideResult;
      if (
        !entry.identifier.startsWith(inboxOpen.identifierPrefix) ||
        entry.identifier.length <= inboxOpen.identifierPrefix.length
      ) {
        return INBOX_ENTRY_CHECK.otherIdentifier;
      }
      if (entry.identifier !== element.getAttribute("elementtiming")) {
        return INBOX_ENTRY_CHECK.identifierChanged;
      }
      foldRetained();
      const retained = retainedAt.get(entry.identifier) ?? Number.NEGATIVE_INFINITY;
      if ((entry.paintTime ?? renderTime) < retained) return INBOX_ENTRY_CHECK.beforeRenewal;
      if (renderTime > performance.now()) return INBOX_ENTRY_CHECK.afterNow;
      if (renderTime - started >= PRESS_LIMIT_MS) return INBOX_ENTRY_CHECK.pastBound;
    };
    const drawn = (entry: ElementPaint) => {
      const check = rejection(entry);
      const { element, renderTime } = entry;
      if (check !== undefined || element === null) {
        journal?.checks.set(entry, check ?? INBOX_ENTRY_CHECK.noElement);
        return;
      }
      reported = Math.max(reported, entry.paintTime ?? Number.NEGATIVE_INFINITY);
      const outOfView = inboxOpen !== undefined && paintedOutOfView(entry);
      if (outOfView || !visible(element)) {
        clipped?.set(element, renderTime);
        journal?.checks.set(entry, INBOX_ENTRY_CHECK.notVisible);
        // A target in view now is answered once the batch has passed, while it is still in view;
        // one out of view waits for the page change that brings it back.
        if (outOfView && visible(element)) painted = true;
        return;
      }
      journal?.checks.set(entry, INBOX_ENTRY_CHECK.accepted);
      if (paints === undefined) {
        output(elementDraw(entry));
      } else {
        const prior = paints.get(element);
        if (prior === undefined || prior.identifier !== entry.identifier || renderTime < prior.at) {
          paints.set(element, { at: renderTime, identifier: entry.identifier });
          paintPhases.set(element, entry.paintTime ?? renderTime);
        }
        // The content is checked once the batch has passed, not per entry: Chromium hands over
        // a long thread's paints in batches of thousands.
        painted = true;
      }
    };
    const missedPaint = (): InboxOpenMissedPaint | undefined => {
      const last = journal?.last;
      if (
        journal === undefined ||
        last === undefined ||
        inboxOpen === undefined ||
        paints === undefined ||
        visibleTargets === undefined
      ) {
        return;
      }
      const prefix = inboxOpen.identifierPrefix;
      const id = (identifier: string) => inboxOpenRecordId(prefix, identifier);
      const ms = (at: number) => Math.round((at - started) * 10) / 10;
      const checks: Partial<Record<InboxEntryCheck, number>> = {};
      const judged = journal.received.map((entry, index) => {
        const check = journal.checks.get(entry) ?? INBOX_ENTRY_CHECK.unjudged;
        checks[check] = (checks[check] ?? 0) + 1;
        return { check, entry, held: index < journal.held };
      });
      const entries = keepRecords(judged, ({ check, entry }) =>
        !entry.identifier.startsWith(prefix) ? 2 : check === INBOX_ENTRY_CHECK.accepted ? 1 : 0
      );
      const unpainted: string[] = [];
      for (const [element, identifier] of visibleTargets) {
        if (paints.get(element)?.identifier !== identifier) unpainted.push(id(identifier));
      }
      const unpaintedKept = keepRecords(unpainted, () => 0);
      const changes = keepRecords(journal.changes, () => 0);
      const renewals = keepRecords([...journal.renewals, ...inboxOpen.renewals], (renewal) =>
        renewal.identifier.startsWith(prefix) ? 0 : 1
      );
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
        recover: { ...journal.recover },
        renewals: renewals.kept.map(({ at, identifier, outcome, reason }) => ({
          at_ms: ms(at),
          id: id(identifier),
          outcome,
          reason,
        })),
        ...(renewals.more > 0 ? { renewals_more: renewals.more } : {}),
        targets: visibleTargets.size,
        unpainted: unpaintedKept.kept,
        ...(unpaintedKept.more > 0 ? { unpainted_more: unpaintedKept.more } : {}),
      };
    };
    const bound = twoFrameBound(since);
    const sample = () => {
      if (!isCurrent()) {
        // A frame can come before the bound's timer: past the bound, the open ends over it.
        if (finish() && untilBound(started) === 0) inboxOpen?.overBound();
        return;
      }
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
            // to the open's bound, and the next frame's pass asks for the renewals this one did
            // not.
            if (completeContent(false)) {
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
      owner.addEventListener("selectionchange", watch.queue);
      owner.addEventListener("focusin", watch.queue, true);
      owner.addEventListener("focusout", watch.queue, true);
    }
    // No completion runs synchronously from replay: the first sample judges completeness, once
    // the caller has the watch's cancel handle. The commit's lower bound and all live checks apply.
    for (const entry of inboxOpen?.held?.entries ?? []) {
      if (entry.element !== null && clipped?.has(entry.element)) {
        journal?.checks.set(entry, INBOX_ENTRY_CHECK.clippedEarlier);
        continue;
      }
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
