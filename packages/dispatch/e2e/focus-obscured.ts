/** Focus-not-obscured and focus-visible walk instrument.
 *
 *  Walks sequential keyboard focus (Tab) across a settled page or open review state and checks,
 *  at every focused element, that:
 *  - its visible box (border box intersected with the viewport, overflow clips along its
 *    containing-block chain from `e2e/box-clip.ts`, and `clip-path: inset(...)` / legacy
 *    `clip: rect(...)` of itself and every ancestor) has positive area (`unseen` otherwise,
 *    WCAG 2.2 SC 2.4.7);
 *  - no union of `fixed` or `sticky` parts painted above it covers its whole visible box
 *    (WCAG 2.2 SC 2.4.11), judged strictly by CSS paint order (top layer first, then stacking
 *    contexts and document order) and exact rectangle subtraction, never by hit-testing or
 *    `pointer-events`.
 *
 *  `readFocusCover` is self-contained (no closure over this module) so Playwright evaluates it in
 *  the page through `sampleFocusCover`, with the clip walk of `e2e/box-clip.ts` and the element
 *  describer of `e2e/element-description.ts` installed where the page lacks either. */
import { expect, type Locator, type Page } from "@playwright/test";

import { SETTLED } from "./accessibility-gate";
import { type Edges, evaluateWithBoxClip } from "./box-clip";
import { type ElementDescription, withElementDescriber } from "./element-description";
import { settledValue } from "./settled";

/** Maximum Tab presses `walkFocus` takes before stopping and failing the row.
 *  The most presses a settled page took was 164 (`project-issues`, measured 2026-12-04),
 *  and a state adds only what it reveals, so 400 is more than twice the most measured, and a walk
 *  that reaches it fails. */
export const FOCUS_BOUND = 400;

/** How long a covered reading must stay covered on every animation frame before counting as a
 *  persistent cover. Above the longest timer after which the app takes a fixed part away
 *  (`REF_PREVIEW_CLOSE_DELAY_MS` = 150 ms, open delay 300 ms,
 *  `web/src/features/refs/ref-preview-timing.ts:10`), and short enough that a row can recheck a
 *  cover at each press of `FOCUS_BOUND` within its timeout. */
export const COVER_RECHECK_MS = 500;

/** What stopped a `walkFocus` run. */
export type FocusStopReason = "left the page" | "came back" | "state closed" | "bound";

/** A fixed or sticky element whose drawn boxes paint above the focused element and intersect its
 *  visible box. */
export interface CoveringPart {
  readonly description: ElementDescription;
  readonly position: "fixed" | "sticky";
  readonly boxes: readonly Edges[];
}

/** One reading of `document.activeElement` returned by `readFocusCover`. */
export interface FocusCoverReading {
  readonly active: boolean;
  readonly id: number | null;
  readonly description: ElementDescription | null;
  readonly visibleBox: Edges | null;
  readonly unseen: boolean;
  readonly covered: boolean;
  readonly parts: readonly CoveringPart[];
}

/** Options passed to `readFocusCover` when settling across frames or rechecking a cover. */
export interface ReadFocusCoverOptions {
  /** When set, takes two readings at least this many animation frames apart and reports whether
   *  their verdicts and geometry agreed (`settled`). */
  readonly settleFrames?: number;
  /** When set, samples on every animation frame for `recheckMs` milliseconds while the element
   *  remains covered; stops early as soon as a frame is not covered. */
  readonly recheckMs?: number;
}

/** What `readFocusCover` returns in every mode: the reading, whether it settled, and whether it
 *  stayed covered. With no option it is one reading, settled, that stayed covered where it is
 *  covered; `settleFrames` and `recheckMs` say how each mode reads the other two. */
export interface FocusCoverSample {
  readonly reading: FocusCoverReading;
  readonly settled: boolean;
  readonly stayedCovered: boolean;
}

/** A persistently covered focused element recorded by `walkFocus`. */
export interface CoveredFocusEntry {
  readonly id: number;
  readonly element: ElementDescription;
  readonly visibleBox: Edges;
  readonly parts: readonly CoveringPart[];
}

/** A focused element whose visible box had zero area. */
export interface UnseenFocusEntry {
  readonly id: number;
  readonly element: ElementDescription;
}

/** Options for `walkFocus`. */
export interface WalkFocusOptions {
  readonly bound?: number;
  readonly witness?: Locator;
  readonly route?: string;
  readonly state?: string;
}

/** Outcome of `walkFocus`. */
export interface WalkFocusResult {
  readonly presses: number;
  readonly focused: number;
  readonly stop: FocusStopReason;
  readonly covered: readonly CoveredFocusEntry[];
  readonly unseen: readonly UnseenFocusEntry[];
  readonly elements: readonly ElementDescription[];
  /** The element that held the focus before each press that dropped it partway: a press that
   *  left the focus on no element, after which the next press brought it to an element later in
   *  the document, or after which that element was no longer in the document. */
  readonly dropped: readonly ElementDescription[];
}

declare global {
  interface Window {
    /** Per-page identity marks assigned to focused elements by `readFocusCover`, and each mark's
     *  element, by which the walk finds again the element that held the focus before a drop. */
    __dispatchFocusIds?: {
      readonly map: WeakMap<Element, number>;
      readonly elements: Map<number, WeakRef<Element>>;
      next: number;
    };
  }
}

/** Formats an `ElementDescription` for log lines and assertion messages. */
export function formatFocusElement(description: ElementDescription): string {
  const rolePart = description.role ? ` role=${description.role}` : "";
  const namePart = description.name ? ` "${description.name}"` : "";
  return `<${description.tag}${rolePart}>${namePart} (${description.selector})`;
}

/** Formats the `FOCUS-COVERED` log line printed whenever a persistent cover is found. */
export function focusCoveredLine({
  route,
  state,
  element,
  parts,
}: {
  readonly route: string;
  readonly state: string;
  readonly element: ElementDescription;
  readonly parts: readonly CoveringPart[];
}): string {
  const partNames = parts.map((part) => formatFocusElement(part.description)).join(", ");
  return `FOCUS-COVERED route=${route} state=${state} element=${formatFocusElement(element)} parts=${partNames}`;
}

/**
 * Reads `document.activeElement` in the page: assigns an identity mark in a page-side registry
 * (`window.__dispatchFocusIds`), names it and each part over it through
 * `window.__dispatchDescribeElement` (`e2e/element-description.ts`), computes its visible box
 * through `window.__dispatchBoxClip` (`e2e/box-clip.ts`), finds every `fixed` or `sticky` part
 * painted above it, and checks by exact rectangle subtraction whether their union covers the whole
 * visible box.
 *
 * Self-contained with no closure over this module; evaluate through `sampleFocusCover`.
 */
export async function readFocusCover(options?: ReadFocusCoverOptions): Promise<FocusCoverSample> {
  const boxClip = window.__dispatchBoxClip;
  if (boxClip === undefined) {
    throw new Error(
      "the clip walk is not installed: evaluate this read through evaluateWithBoxClip"
    );
  }
  const describe = window.__dispatchDescribeElement;
  if (describe === undefined) {
    throw new Error(
      "the element describer is not installed: run this read through withElementDescriber"
    );
  }

  if (window.__dispatchFocusIds === undefined) {
    window.__dispatchFocusIds = {
      map: new WeakMap<Element, number>(),
      elements: new Map<number, WeakRef<Element>>(),
      next: 1,
    };
  }
  const registry = window.__dispatchFocusIds;

  const idOf = (element: Element): number => {
    const existing = registry.map.get(element);
    if (existing !== undefined) return existing;
    const assigned = registry.next++;
    registry.map.set(element, assigned);
    registry.elements.set(assigned, new WeakRef(element));
    return assigned;
  };

  const nonEmpty = (box: Edges): boolean => box.right - box.left > 0 && box.bottom - box.top > 0;

  const isOpaqueBackground = (style: CSSStyleDeclaration): boolean => {
    if (style.backgroundImage !== "none" && style.backgroundImage !== "") return true;
    const bg = style.backgroundColor.trim();
    if (bg === "" || bg === "transparent") return false;
    const fn = /^[a-z-]+\(([^)]+)\)$/i.exec(bg);
    if (fn === null) return true;
    const body = fn[1].trim();
    // CSS Color 4 slash syntax: rgb(... / a), oklch(... / a), oklab(... / a), color(... / a).
    if (body.includes("/")) {
      const alphaStr = body.split("/")[1]?.trim() ?? "1";
      const alpha = alphaStr.endsWith("%")
        ? Number.parseFloat(alphaStr) / 100
        : Number.parseFloat(alphaStr);
      return Number.isFinite(alpha) && alpha >= 1;
    }
    if (/^(rgba|hsla)\(/i.test(bg)) {
      const parts = body.split(/[\s,]+/);
      if (parts.length >= 4) {
        const alpha = Number.parseFloat(parts[3] ?? "1");
        return Number.isFinite(alpha) && alpha >= 1;
      }
    }
    return true;
  };

  // Exact rectangle subtraction: returns the portion of `rects` not covered by `hole`.
  const subtractRect = (rects: readonly Edges[], hole: Edges): Edges[] => {
    const next: Edges[] = [];
    for (const r of rects) {
      const ix0 = Math.max(r.left, hole.left);
      const ix1 = Math.min(r.right, hole.right);
      const iy0 = Math.max(r.top, hole.top);
      const iy1 = Math.min(r.bottom, hole.bottom);
      if (ix1 <= ix0 || iy1 <= iy0) {
        next.push(r);
        continue;
      }
      // Top strip
      if (iy0 > r.top) {
        next.push({ top: r.top, bottom: iy0, left: r.left, right: r.right });
      }
      // Bottom strip
      if (iy1 < r.bottom) {
        next.push({ top: iy1, bottom: r.bottom, left: r.left, right: r.right });
      }
      // Left middle strip
      if (ix0 > r.left) {
        next.push({ top: iy0, bottom: iy1, left: r.left, right: ix0 });
      }
      // Right middle strip
      if (ix1 < r.right) {
        next.push({ top: iy0, bottom: iy1, left: ix1, right: r.right });
      }
    }
    return next;
  };

  const overlaps = (a: Edges, b: Edges): boolean =>
    Math.min(a.right, b.right) > Math.max(a.left, b.left) &&
    Math.min(a.bottom, b.bottom) > Math.max(a.top, b.top);

  const readOnce = (): FocusCoverReading => {
    const active = document.activeElement;
    if (
      active === null ||
      active === document.body ||
      active === document.documentElement ||
      !active.isConnected
    ) {
      return {
        active: false,
        id: null,
        description: null,
        visibleBox: null,
        unseen: false,
        covered: false,
        parts: [],
      };
    }

    const viewport: Edges = { top: 0, bottom: innerHeight, left: 0, right: innerWidth };
    const { clipOf } = boxClip.createWalk();
    const styles = new Map<Element, CSSStyleDeclaration>();
    const styleOf = (el: Element): CSSStyleDeclaration => {
      let s = styles.get(el);
      if (s === undefined) {
        s = getComputedStyle(el);
        styles.set(el, s);
      }
      return s;
    };

    const clippedVisible = (rect: Edges, owner: Element): Edges => {
      const byViewport = boxClip.cut(rect, viewport);
      const byOverflow = boxClip.cut(byViewport, clipOf(owner, null));
      return boxClip.clipByInsets(byOverflow, owner, null);
    };

    const activeRect = active.getBoundingClientRect();
    const visibleBox = clippedVisible(activeRect, active);
    const id = idOf(active);
    const description = describe(active);

    if (!nonEmpty(visibleBox)) {
      return {
        active: true,
        id,
        description,
        visibleBox,
        unseen: true,
        covered: false,
        parts: [],
      };
    }

    // Helper: checks if an element or any ancestor has `display: none` or `opacity: 0`.
    const hiddenOpacityCache = new Map<Element, boolean>();
    const hasZeroOpacityOrDisplayNone = (el: Element | null): boolean => {
      if (el === null) return false;
      const known = hiddenOpacityCache.get(el);
      if (known !== undefined) return known;
      const style = styleOf(el);
      const hidden =
        style.display === "none" ||
        Number.parseFloat(style.opacity) === 0 ||
        hasZeroOpacityOrDisplayNone(el.parentElement);
      hiddenOpacityCache.set(el, hidden);
      return hidden;
    };

    // Top-layer detection: modal dialogs (`:modal`) and open popovers (`:popover-open`).
    const isTopLayer = (el: Element): boolean => {
      try {
        return el.matches(":modal, :popover-open");
      } catch {
        try {
          return el.matches(":modal");
        } catch {
          return false;
        }
      }
    };

    const topLayerRootOf = (el: Element): Element | null => {
      let highest: Element | null = null;
      for (let at: Element | null = el; at !== null; at = at.parentElement) {
        if (isTopLayer(at)) highest = at;
      }
      return highest;
    };

    const isFlexOrGridChild = (el: Element): boolean => {
      const parent = el.parentElement;
      if (parent === null) return false;
      const d = styleOf(parent).display;
      return d === "flex" || d === "inline-flex" || d === "grid" || d === "inline-grid";
    };

    const numericZIndex = (el: Element, style: CSSStyleDeclaration): number | null => {
      const z = style.zIndex;
      if (z === "auto" || z === "") return null;
      if (style.position === "static" && !isFlexOrGridChild(el)) return null;
      const parsed = Number.parseInt(z, 10);
      return Number.isNaN(parsed) ? null : parsed;
    };

    // Whether `el` establishes a CSS stacking context (CSS 2.1 + CSS Compositing/Transforms/etc.).
    const createsStackingContext = (el: Element): boolean => {
      if (el === document.documentElement) return true;
      const style = styleOf(el);
      if (style.position === "fixed" || style.position === "sticky") return true;
      if (numericZIndex(el, style) !== null) return true;
      if (Number.parseFloat(style.opacity) < 1) return true;
      if (style.isolation === "isolate") return true;
      if (style.mixBlendMode !== "normal") return true;
      if (style.clipPath !== "none") return true;
      if (style.mask !== "none" && style.mask !== "" && style.maskImage !== "none") return true;
      if (boxClip.holdsFixed(style)) return true;
      return false;
    };

    // The element and each ancestor that establishes a stacking context, from the root down to
    // the element itself.
    const stackingChain = (el: Element): Element[] => {
      const chain: Element[] = [];
      for (let at: Element | null = el; at !== null; at = at.parentElement) {
        if (at === el || createsStackingContext(at)) {
          chain.push(at);
        }
      }
      chain.reverse();
      return chain;
    };

    const isAfterInDocument = (a: Element, b: Element): boolean => {
      const rel = b.compareDocumentPosition(a);
      return (rel & Node.DOCUMENT_POSITION_FOLLOWING) !== 0;
    };

    // The focused element's top-layer root and stacking chain, read once for every candidate:
    // a reading changes nothing in the page.
    const activeTop = topLayerRootOf(active);
    const activeChain = stackingChain(active);

    // Whether `part` paints above the focused element strictly by CSS paint order (never
    // hit-testing).
    const paintsAbove = (part: Element): boolean => {
      const partTop = topLayerRootOf(part);
      if (partTop !== activeTop) {
        if (activeTop !== null && partTop === null) return false;
        if (partTop !== null && activeTop === null) return true;
        if (partTop !== null && activeTop !== null) {
          // Both in distinct top-layer elements: later one in DOM/open order paints above.
          return isAfterInDocument(partTop, activeTop);
        }
      }

      const chainA = stackingChain(part);
      const chainB = activeChain;
      const len = Math.min(chainA.length, chainB.length);
      let diverge = 0;
      while (diverge < len && chainA[diverge] === chainB[diverge]) {
        diverge++;
      }

      // One element is an ancestor of the other in the stacking chain.
      if (diverge === len) {
        // Since we already excluded `part.contains(active)`, if one is ancestor of the other,
        // the focused element is an ancestor of `part` (`chainB` is shorter, the focused element
        // is `chainB[len - 1]`). A descendant `part` inside it paints above its background and
        // border unless `part` has a negative z-index within its stacking context (which paints
        // behind its content, or behind it itself if it doesn't form a stacking context).
        const childInTarget = chainA[diverge];
        if (childInTarget !== undefined) {
          const z = numericZIndex(childInTarget, styleOf(childInTarget));
          if (z !== null && z < 0) return false;
        }
        return true;
      }

      const nodeA = chainA[diverge];
      const nodeB = chainB[diverge];
      if (nodeA === undefined || nodeB === undefined) return false;

      const styleA = styleOf(nodeA);
      const styleB = styleOf(nodeB);
      const zA = numericZIndex(nodeA, styleA);
      const zB = numericZIndex(nodeB, styleB);
      const effZA = zA ?? 0;
      const effZB = zB ?? 0;
      if (effZA !== effZB) return effZA > effZB;

      // Same effective z-index (0): positioned / stacking-context layer paints above in-flow
      // non-positioned layer (CSS 2.1 Appendix E painting order). Check whether a non-stacking-
      // context positioned ancestor (position != static, z-index: auto) sits between the common
      // stacking context and `nodeA`/`nodeB`.
      const commonContext = diverge > 0 ? (chainA[diverge - 1] ?? null) : null;
      const positionedAnchor = (node: Element): Element | null => {
        let anchor: Element | null = null;
        for (
          let at: Element | null = node;
          at !== null && at !== commonContext;
          at = at.parentElement
        ) {
          const s = styleOf(at);
          if (
            s.position !== "static" ||
            numericZIndex(at, s) !== null ||
            createsStackingContext(at)
          ) {
            anchor = at;
          }
        }
        return anchor;
      };
      const anchorA = positionedAnchor(nodeA);
      const anchorB = positionedAnchor(nodeB);
      if ((anchorA !== null) !== (anchorB !== null)) return anchorA !== null;
      if (anchorA !== null && anchorB !== null && anchorA !== anchorB) {
        return isAfterInDocument(anchorA, anchorB);
      }

      return isAfterInDocument(nodeA, nodeB);
    };

    // Collects the clipped drawn boxes of a fixed/sticky `part`.
    const drawnBoxesOf = (part: Element): Edges[] => {
      const partStyle = styleOf(part);
      if (isOpaqueBackground(partStyle)) {
        const box = clippedVisible(part.getBoundingClientRect(), part);
        return nonEmpty(box) ? [box] : [];
      }

      const boxes: Edges[] = [];
      const walk = (node: Element): void => {
        if (node !== part) {
          const s = styleOf(node);
          if (s.display === "none" || Number.parseFloat(s.opacity) === 0) return;
          const visible = s.visibility !== "hidden" && s.visibility !== "collapse";
          if (visible) {
            const tag = node.tagName.toLowerCase();
            if (
              isOpaqueBackground(s) ||
              tag === "img" ||
              tag === "svg" ||
              tag === "canvas" ||
              tag === "video"
            ) {
              const box = clippedVisible(node.getBoundingClientRect(), node);
              if (nonEmpty(box)) boxes.push(box);
              // An opaque element already covers its own whole box; its children cannot add
              // opaque area outside it unless they overflow, so still walk children.
            }
          }
        }
        const nodeStyle = styleOf(node);
        const nodeVisible =
          nodeStyle.visibility !== "hidden" && nodeStyle.visibility !== "collapse";
        for (const child of node.childNodes) {
          if (child.nodeType === Node.TEXT_NODE) {
            if (!nodeVisible) continue;
            if ((child.textContent ?? "").trim().length === 0) continue;
            const range = document.createRange();
            range.selectNodeContents(child);
            for (const rect of range.getClientRects()) {
              const clipped = clippedVisible(rect, node);
              if (nonEmpty(clipped)) boxes.push(clipped);
            }
          } else if (child.nodeType === Node.ELEMENT_NODE) {
            walk(child as Element);
          }
        }
      };

      walk(part);
      return boxes;
    };

    const coveringParts: CoveringPart[] = [];
    let remaining: Edges[] = [visibleBox];

    for (const candidate of document.querySelectorAll("*")) {
      if (candidate === active) continue;
      if (candidate.contains(active)) continue;
      const style = styleOf(candidate);
      const pos = style.position;
      if (pos !== "fixed" && pos !== "sticky") continue;
      if (style.visibility === "hidden" || style.visibility === "collapse") continue;
      if (hasZeroOpacityOrDisplayNone(candidate)) continue;
      if (!paintsAbove(candidate)) continue;

      const boxes = drawnBoxesOf(candidate).filter((box) => overlaps(box, visibleBox));
      if (boxes.length === 0) continue;

      coveringParts.push({
        description: describe(candidate),
        position: pos,
        boxes,
      });
      for (const box of boxes) {
        remaining = subtractRect(remaining, box);
      }
    }

    const covered = remaining.length === 0;
    return {
      active: true,
      id,
      description,
      visibleBox,
      unseen: false,
      covered,
      parts: coveringParts,
    };
  };

  const waitFrames = async (count: number): Promise<void> => {
    const { promise, resolve } = Promise.withResolvers<void>();
    let seen = 0;
    const tick = () => (++seen >= count ? resolve() : requestAnimationFrame(tick));
    requestAnimationFrame(tick);
    await promise;
  };

  const recheckMs = options?.recheckMs;
  if (recheckMs !== undefined && recheckMs > 0) {
    const start = performance.now();
    let latest = readOnce();
    if (!latest.active || !latest.covered) {
      return { reading: latest, settled: true, stayedCovered: false };
    }
    while (performance.now() - start < recheckMs) {
      await waitFrames(1);
      latest = readOnce();
      if (!latest.active || !latest.covered) {
        return { reading: latest, settled: true, stayedCovered: false };
      }
    }
    return { reading: latest, settled: true, stayedCovered: true };
  }

  const settleFrames = options?.settleFrames;
  if (settleFrames !== undefined && settleFrames > 0) {
    const first = readOnce();
    await waitFrames(settleFrames);
    const second = readOnce();
    const signature = (r: FocusCoverReading): string =>
      JSON.stringify({
        active: r.active,
        id: r.id,
        unseen: r.unseen,
        covered: r.covered,
        visibleBox:
          r.visibleBox === null
            ? null
            : {
                top: Math.round(r.visibleBox.top),
                bottom: Math.round(r.visibleBox.bottom),
                left: Math.round(r.visibleBox.left),
                right: Math.round(r.visibleBox.right),
              },
        parts: r.parts.map((p) => p.description.selector),
      });
    return {
      reading: second,
      settled: signature(first) === signature(second),
      stayedCovered: second.covered,
    };
  }

  const reading = readOnce();
  return { reading, settled: true, stayedCovered: reading.covered };
}

/** One `readFocusCover` sample of `page`, evaluated with the clip walk and the element describer,
 *  each installed where the page lacks it. */
export function sampleFocusCover(
  page: Page,
  options?: ReadFocusCoverOptions
): Promise<FocusCoverSample> {
  return withElementDescriber(page, () => evaluateWithBoxClip(page, readFocusCover, options));
}

/** Reads `document.activeElement` through `readFocusCover` until two readings two animation
 *  frames apart agree, bounded by Playwright's expect timeout. When `witness` is provided, also
 *  checks whether `witness` is still visible so a closed menu/picker stops the walk cleanly. */
async function readSettledFocus(
  page: Page,
  witness?: Locator
): Promise<{ readonly reading: FocusCoverReading; readonly witnessVisible: boolean }> {
  let latest: FocusCoverReading | undefined;
  let witnessVisible = true;
  await expect
    .poll(
      async () => {
        if (witness !== undefined) {
          const firstVisible = await witness.isVisible();
          if (!firstVisible) {
            const sample = await sampleFocusCover(page, { settleFrames: 2 });
            const secondVisible = await witness.isVisible();
            if (!secondVisible) {
              latest = sample.reading;
              witnessVisible = false;
              return true;
            }
            return false;
          }
        }
        const sample = await sampleFocusCover(page, { settleFrames: 2 });
        if (witness !== undefined && !(await witness.isVisible())) {
          return false;
        }
        latest = sample.reading;
        witnessVisible = true;
        return sample.settled;
      },
      { message: "focus cover reading did not settle across two animation frames" }
    )
    .toBe(true);
  if (latest === undefined) {
    throw new Error("focus cover reading never produced a reading");
  }
  return { reading: latest, witnessVisible };
}

/** Inserts a temporary focus sentinel at the start of `body`, focuses it, scrolls to the top,
 *  presses Tab once, and removes the sentinel, resetting the sequential focus navigation starting
 *  point to the very beginning of the page. */
async function tabFromPageStart(page: Page): Promise<void> {
  await page.evaluate(() => {
    const sentinel = document.createElement("span");
    sentinel.tabIndex = -1;
    sentinel.setAttribute("data-dispatch-focus-sentinel", "true");
    sentinel.style.cssText =
      "position: absolute; width: 0; height: 0; overflow: hidden; pointer-events: none;";
    document.body.prepend(sentinel);
    sentinel.focus({ preventScroll: true });
    window.scrollTo(0, 0);
  });
  try {
    await page.keyboard.press("Tab");
  } finally {
    await page.evaluate(() => {
      for (const node of document.querySelectorAll("[data-dispatch-focus-sentinel]")) {
        node.remove();
      }
    });
  }
}

/** Whether `document.activeElement` lies inside `witnessEl` (when given) or inside an open modal
 *  dialog (an element with `aria-modal="true"`, or a `<dialog>` matching `:modal`). Evaluated in
 *  the page with no closure over this module. */
function focusStartsInWitnessOrModal(witnessEl: Element | null): boolean {
  const active = document.activeElement;
  if (active === null || active === document.body || active === document.documentElement) {
    return false;
  }
  if (witnessEl?.contains(active)) {
    return true;
  }
  const ariaModal = active.closest('[aria-modal="true"]');
  if (ariaModal !== null && getComputedStyle(ariaModal).display !== "none") {
    return true;
  }
  try {
    return active.closest("dialog:modal") !== null;
  } catch {
    return false;
  }
}

/** A same-element Tab is a wrap only inside a modal with no other sequential focus stop.
 *  Read native tabIndex and rendered/inert/disabled state, not a count of button-like tags.
 *  Clipped or covered controls remain Tab stops and must still be read by the cover reader.
 *  Unknown shadow focus scopes conservatively keep the ordinary same-element rule. */
function focusIsOnlyModalTabStop(): boolean {
  const active = document.activeElement;
  if (!(active instanceof HTMLElement)) return false;
  if (active.tabIndex < 0 && !active.isContentEditable) return false;
  let modal = active.closest('[aria-modal="true"]');
  try {
    modal = active.closest('dialog:modal, [aria-modal="true"]');
  } catch {
    // Engines without :modal still expose the app's aria-modal dialogs.
  }
  if (modal === null || !modal.checkVisibility({ visibilityProperty: true })) return false;
  const walker = document.createTreeWalker(modal, NodeFilter.SHOW_ELEMENT);
  for (let node: Node | null = walker.currentNode; node !== null; node = walker.nextNode()) {
    if (!(node instanceof HTMLElement || node instanceof SVGElement) || node === active) continue;
    if (node.closest("[inert]") !== null || node.matches(":disabled")) continue;
    if (!node.checkVisibility({ visibilityProperty: true, contentVisibilityAuto: true })) continue;
    if (node.shadowRoot !== null) return false;
    if (node.hasAttribute("tabindex") && node.tabIndex < 0) continue;
    if (node.tabIndex >= 0 || (node instanceof HTMLElement && node.isContentEditable)) return false;
    // Chromium can add a native stop for a scroll region or a media control without reflecting
    // that stop in tabIndex. Do not mistake either for non-interactive dialog content.
    const style = getComputedStyle(node);
    if (
      (!node.contains(active) &&
        /auto|scroll/.test(style.overflowY) &&
        node.scrollHeight > node.clientHeight) ||
      (!node.contains(active) &&
        /auto|scroll/.test(style.overflowX) &&
        node.scrollWidth > node.clientWidth) ||
      (node instanceof HTMLMediaElement && node.controls)
    )
      return false;
  }
  return true;
}

/** Where the element a press brought the focus to after a drop stands against the element that
 *  held the focus before the drop, both found by their marks in the registry `readFocusCover`
 *  keeps (`window.__dispatchFocusIds`): `gone` where the element before the drop is no longer in
 *  the document, `follows` where the reached element comes after it in the document, and `does
 *  not follow` where the reached element comes before it or holds it, or where the press reached
 *  no element (`reached` null). Evaluated in the page with no closure over this module. */
function placeAfterDrop({
  before,
  reached,
}: {
  readonly before: number;
  readonly reached: number | null;
}): "gone" | "follows" | "does not follow" {
  const marked = window.__dispatchFocusIds?.elements;
  const held = marked?.get(before)?.deref();
  if (held === undefined || !held.isConnected) return "gone";
  if (reached === null) return "does not follow";
  const next = marked?.get(reached)?.deref();
  if (next === undefined || !next.isConnected) {
    throw new Error(
      "the element the focus reached after a drop left the document before the walk placed it"
    );
  }
  return (held.compareDocumentPosition(next) & Node.DOCUMENT_POSITION_FOLLOWING) !== 0
    ? "follows"
    : "does not follow";
}

/**
 * Walks keyboard focus through `page` with Tab up to `bound` presses (`FOCUS_BOUND` by default).
 *
 * - On a settled page (no `witness`) or when a state left focus outside both `witness` and any
 *   open modal dialog, resets focus to the top of `body` with a temporary sentinel before the
 *   first Tab.
 * - When focus is already inside `witness` (when given) or inside an open modal dialog (an
 *   element with `aria-modal="true"`, or a `<dialog>` matching `:modal`), starts from that
 *   focused element without disturbing it (moving focus out of a menu or picker closes it, and
 *   moving focus out of a modal dialog onto the sentinel walks the page behind it, which no
 *   keyboard user can reach).
 * - Rechecks every covered reading on every animation frame for `COVER_RECHECK_MS` (500 ms),
 *   counting only covers that persist throughout, and prints a `FOCUS-COVERED` line for each.
 * - Stops when focus returns to an already-seen element by identity, when `witness` closes, or
 *   at `bound`. Staying on the same element, such as a date input's segments, is not a return
 *   unless it is the open modal's only Tab stop. That return still reads the element's visible
 *   box and covers after the press.
 * - Where a press leaves the focus on no element (`body` or none), presses once more, a press
 *   `bound` counts, and the element that held the focus before that press decides. The next
 *   press bringing the focus to no element again, to an element reached before, or to an element
 *   before that element in the document went past the end of the page and came round, and the
 *   walk stops as `left the page`. The next press bringing it to an element after that element
 *   in the document, or that element no longer in the document, dropped the focus partway: the
 *   walk records that element in `dropped` and goes on from the element reached, so the rest of
 *   the page is read. A first reading with no element, an empty page, stops as `left the page`.
 */
export async function walkFocus(
  page: Page,
  options: WalkFocusOptions = {}
): Promise<WalkFocusResult> {
  const bound = options.bound ?? FOCUS_BOUND;
  const witness = options.witness;
  const route = options.route ?? "page";
  const state = options.state ?? SETTLED;

  const seenIds = new Set<number>();
  const elements: ElementDescription[] = [];
  const covered: CoveredFocusEntry[] = [];
  const unseen: UnseenFocusEntry[] = [];
  const dropped: ElementDescription[] = [];

  type Walked = { readonly id: number; readonly element: ElementDescription };
  let presses = 0;
  // The element the focus last moved to.
  let last: Walked | null = null;
  // The element that held the focus before a press that left the focus on no element, set until
  // the reading of the press after it, which decides whether the focus was dropped there.
  let beforeDrop: Walked | null = null;

  const result = (stop: FocusStopReason): WalkFocusResult => ({
    presses,
    focused: elements.length,
    stop,
    covered,
    unseen,
    elements,
    dropped,
  });

  // The start rule: keep the current focus when it lies inside the state's witness (moving focus
  // out of a menu or picker closes it) or inside an open modal dialog (`aria-modal="true"`, or a
  // `<dialog>` matching `:modal`, since a keyboard user in a modal cannot reach the page behind
  // it); otherwise reset to the top of `body` through the sentinel. The choice is read until two
  // reads a poll apart agree, so a dialog that moves focus in a later commit is read where focus
  // came to rest. A witness that has closed starts from the sentinel, and the reading after it
  // stops the walk as "state closed".
  const start = await settledValue(
    "whether initial focus lies inside the state's witness or an open modal dialog",
    async () => {
      if (witness === undefined) return page.evaluate(focusStartsInWitnessOrModal, null);
      // Read again by settledValue until two reads a poll apart agree, so no single instant's
      // answer decides whether the witness is still there to start from.
      if (!(await witness.isVisible())) return "witness closed";
      return witness.evaluate(focusStartsInWitnessOrModal);
    }
  );
  const startFromCurrentFocus = start === true;

  const recordReading = async (reading: FocusCoverReading): Promise<FocusStopReason | null> => {
    const held = beforeDrop;
    beforeDrop = null;
    const reached =
      reading.active && reading.id !== null && reading.description !== null
        ? { id: reading.id, element: reading.description }
        : null;
    if (held !== null) {
      // One read of where the two elements stand, taken after this press's reading held across
      // two frames, decides whether the focus was dropped: the element reached is where that
      // settled reading found it, and the element before the drop is where the page left it.
      const place = await page.evaluate(placeAfterDrop, {
        before: held.id,
        reached: reached === null ? null : reached.id,
      });
      const cameRound = reached === null || seenIds.has(reached.id) || place === "does not follow";
      if (place === "gone" || !cameRound) dropped.push(held.element);
      if (reached === null || cameRound) return "left the page";
    } else if (reached === null) {
      if (last === null) return "left the page";
      beforeDrop = last;
      return null;
    }

    const sameElement = reached.id === last?.id;
    // One read of the modal's Tab stops, taken after this press's reading held across two
    // frames, decides whether the press wrapped: the stops are the modal's DOM as it stands
    // after the press, which the settled reading of the same element already waited for.
    const singleModalReturn = sameElement && (await page.evaluate(focusIsOnlyModalTabStop));
    if (sameElement && !singleModalReturn) {
      // A date input's segments, or a broken trap with other controls, is not a return.
      return null;
    }
    if (!sameElement && seenIds.has(reached.id)) return "came back";
    if (!sameElement) {
      seenIds.add(reached.id);
      last = reached;
      elements.push(reached.element);
    }

    if (reading.unseen) {
      if (!unseen.some((entry) => entry.id === reached.id)) {
        unseen.push({ id: reached.id, element: reached.element });
      }
      return singleModalReturn ? "came back" : null;
    }

    if (reading.covered) {
      // Every covered reading is rechecked on each animation frame for `COVER_RECHECK_MS`,
      // independent of earlier covers in the walk, so transient timed cards do not count.
      const recheck = await sampleFocusCover(page, { recheckMs: COVER_RECHECK_MS });
      if (
        recheck.stayedCovered &&
        recheck.reading.active &&
        recheck.reading.description !== null &&
        recheck.reading.visibleBox !== null
      ) {
        const entry: CoveredFocusEntry = {
          id: reached.id,
          element: recheck.reading.description,
          visibleBox: recheck.reading.visibleBox,
          parts: recheck.reading.parts,
        };
        if (!covered.some((previous) => previous.id === entry.id)) {
          covered.push(entry);
          console.log(
            focusCoveredLine({
              route,
              state,
              element: entry.element,
              parts: entry.parts,
            })
          );
        }
      }
    }

    return singleModalReturn ? "came back" : null;
  };

  if (startFromCurrentFocus) {
    const initial = await readSettledFocus(page, witness);
    if (!initial.witnessVisible) return result("state closed");
    const stop = await recordReading(initial.reading);
    if (stop !== null) return result(stop);
  } else {
    presses++;
    await tabFromPageStart(page);
    const first = await readSettledFocus(page, witness);
    if (witness !== undefined && !first.witnessVisible) return result("state closed");
    const stop = await recordReading(first.reading);
    if (stop !== null) return result(stop);
  }

  while (presses < bound) {
    presses++;
    await page.keyboard.press("Tab");
    const step = await readSettledFocus(page, witness);
    if (witness !== undefined && !step.witnessVisible) return result("state closed");
    const stop = await recordReading(step.reading);
    if (stop !== null) return result(stop);
  }

  return result("bound");
}
