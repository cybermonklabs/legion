/** The one box-clip walk shared by every browser read that cuts an element's box to what the
 *  browser draws: the foot probe (`e2e/foot-probe.ts`), the ask-header reader
 *  (`e2e/ask-header-reader.ts`), the focus-obscured reader (`e2e/focus-obscured.ts`), and the
 *  scan's read of a page's own fixed parts (`hasOwnFixedParts`, `e2e/accessibility.e2e.ts`).
 *
 *  A function sent to the page through `page.evaluate` or `locator.evaluate` cannot import from a
 *  module, so `boxClip` is self-contained and installs the walk once on `window.__dispatchBoxClip`.
 *  `ensureBoxClip(page)` runs it, and `evaluateWithBoxClip(target, read, arg)` evaluates `read`
 *  on the target's page and installs the walk there only when `read` refuses to run without it.
 *  Each read that uses the walk throws `BOX_CLIP_MISSING_MESSAGE` as its first statement when
 *  `window.__dispatchBoxClip` is absent, before it reads or changes anything, so a caller that
 *  bypasses `evaluateWithBoxClip` fails by name instead of reading without the walk. */
import type { Locator, Page } from "@playwright/test";

/** A box of the page, as `getBoundingClientRect` answers it, cut to its four edges. */
export interface Edges {
  readonly top: number;
  readonly bottom: number;
  readonly left: number;
  readonly right: number;
}

/** The error message every read that depends on `window.__dispatchBoxClip` throws when the walk
 *  has not been installed on the page. */
export const BOX_CLIP_MISSING_MESSAGE =
  "the clip walk is not installed: evaluate this read through evaluateWithBoxClip";

/** A per-reading clip walk with fresh per-element caches, so repeated reads in one pass do not
 *  recompute containing blocks while a later frame or scroll starts clean. */
export interface BoxClipWalk {
  /** Whether `element`, or an ancestor between it and `stop`, is fixed or sticky on the block
   *  axis (`top` or `bottom` not `auto`), so a block scroll of `stop` does not move it. */
  heldInPlace(element: Element | null, stop: Element): boolean;
  /** The rectangle left to `element` by overflow clipping along its chain of containing blocks up
   *  to `stop` (`null`: the document), with infinite edges where nothing clips. */
  clipOf(element: Element, stop: Element | null): Edges;
  /** The rectangle left inside `box`'s own padding box, intersected with its own containing-block
   *  clip up to `stop`. */
  roomIn(box: Element, stop: Element | null): Edges;
}

/** The page-side clip-walk API installed at `window.__dispatchBoxClip` by `boxClip`. */
export interface BoxClipApi {
  /** Unbounded edges, used as the identity of `cut`. */
  readonly open: Edges;
  /** The intersection of two edge boxes. */
  cut(a: Edges, b: Edges): Edges;
  /** Whether `style` establishes a containing block for `position: fixed` descendants. */
  holdsFixed(style: CSSStyleDeclaration): boolean;
  /** Parses a computed `clip-path` of `none` or `inset(...)` in px or % against `box` as
   *  `[top, right, bottom, left]` in px, or throws on any other `clip-path` value. */
  insetOf(clip: string, box: Edges): readonly [number, number, number, number] | null;
  /** Cuts `kept` by `clip` (`clip-path`) against `box`, returning a new `Edges`. */
  cutByInset(kept: Edges, clip: string, box: Edges): Edges;
  /** Parses a computed legacy `clip: rect(...)` on an absolutely/fixed-positioned element against
   *  its border `box`, returning `null` when `clip` is `auto` or not applicable. */
  rectClipOf(clip: string, position: string, box: Edges): Edges | null;
  /** Cuts `rect` by the `clip-path: inset(...)` and legacy `clip: rect(...)` of `element` and
   *  each ancestor up to `stop` (`null`: the document root). */
  clipByInsets(rect: Edges, element: Element | null, stop: Element | null): Edges;
  /** Creates a fresh per-reading clip walk with its own memoization caches. */
  createWalk(): BoxClipWalk;
}

declare global {
  interface Window {
    /** The shared box-clip walk installed by `ensureBoxClip` (`e2e/box-clip.ts`). */
    __dispatchBoxClip?: BoxClipApi;
  }
}

/**
 * Installs `window.__dispatchBoxClip` in the page where it is not already set. Self-contained,
 * with no closure over this module, so Playwright can evaluate it directly.
 */
export function boxClip(): void {
  if (window.__dispatchBoxClip !== undefined) return;

  const open: Edges = { top: -Infinity, bottom: Infinity, left: -Infinity, right: Infinity };

  const cut = (a: Edges, b: Edges): Edges => ({
    top: Math.max(a.top, b.top),
    bottom: Math.min(a.bottom, b.bottom),
    left: Math.max(a.left, b.left),
    right: Math.min(a.right, b.right),
  });

  // A transform, perspective, filter, explicit layout/paint containment or will-change can
  // establish a fixed containing block. Size queries alone establish neither that block nor
  // a stacking context: https://github.com/w3c/csswg-drafts/issues/10544.
  const holdsFixed = (style: CSSStyleDeclaration): boolean =>
    [
      style.transform,
      style.translate,
      style.rotate,
      style.scale,
      style.perspective,
      style.filter,
      style.backdropFilter,
    ].some((value) => value !== "none") ||
    /layout|paint|strict|content/.test(style.contain) ||
    /transform|translate|rotate|scale|perspective|filter/.test(style.willChange);

  // The inset a `clip-path` cuts what a box draws to, as `[top, right, bottom, left]` in px of
  // its border box (`box`), or null where it has none. Accepts `inset()` in px or % (with an
  // optional trailing `border-box`); any other clip is refused so a clip the reader cannot read
  // fails the row rather than passing for no clip.
  const insetOf = (clip: string, box: Edges): readonly [number, number, number, number] | null => {
    if (clip === "none") return null;
    const lengths = /^inset\(([^)]*)\)(?: border-box)?$/.exec(clip)?.[1]?.trim().split(/\s+/);
    if (lengths === undefined || !lengths.every((length) => /^-?[\d.]+(px|%)?$/.test(length))) {
      throw new Error(`the reader reads a clip-path of inset() in px or % alone, not ${clip}`);
    }
    const along = (length: string, size: number) =>
      length.endsWith("%") ? (Number.parseFloat(length) / 100) * size : Number.parseFloat(length);
    const [top = "0", right = top, bottom = top, left = right] = lengths;
    const height = box.bottom - box.top;
    const width = box.right - box.left;
    return [along(top, height), along(right, width), along(bottom, height), along(left, width)];
  };

  const cutByInset = (kept: Edges, clip: string, box: Edges): Edges => {
    const inset = insetOf(clip, box);
    if (inset === null) return kept;
    return cut(kept, {
      top: box.top + inset[0],
      right: box.right - inset[1],
      bottom: box.bottom - inset[2],
      left: box.left + inset[3],
    });
  };

  // Legacy CSS `clip: rect(top, right, bottom, left)` applies only to absolutely positioned
  // elements (`position: absolute` or `position: fixed`). `rect(0px, 0px, 0px, 0px)` is the
  // classic form of Tailwind's `sr-only`.
  const rectClipOf = (clip: string, position: string, box: Edges): Edges | null => {
    if (clip === "auto" || (position !== "absolute" && position !== "fixed")) return null;
    const match = /^rect\(([^)]*)\)$/.exec(clip);
    if (match === null) return null;
    const parts = match[1].trim().split(/[\s,]+/);
    if (parts.length !== 4) return null;
    const parse = (token: string, origin: number, fallback: number): number =>
      token === "auto" ? fallback : origin + Number.parseFloat(token);
    return {
      top: parse(parts[0] ?? "auto", box.top, -Infinity),
      right: parse(parts[1] ?? "auto", box.left, Infinity),
      bottom: parse(parts[2] ?? "auto", box.top, Infinity),
      left: parse(parts[3] ?? "auto", box.left, -Infinity),
    };
  };

  const clipByInsets = (rect: Edges, element: Element | null, stop: Element | null): Edges => {
    let kept: Edges = {
      top: rect.top,
      bottom: rect.bottom,
      left: rect.left,
      right: rect.right,
    };
    for (let at = element; at !== null && at !== stop; at = at.parentElement) {
      const style = getComputedStyle(at);
      const hasClipPath = style.clipPath !== "none";
      const hasLegacyClip =
        style.clip !== "auto" && (style.position === "absolute" || style.position === "fixed");
      if (!hasClipPath && !hasLegacyClip) continue;
      const box = at.getBoundingClientRect();
      if (hasClipPath) {
        kept = cutByInset(kept, style.clipPath, box);
      }
      if (hasLegacyClip) {
        const legacy = rectClipOf(style.clip, style.position, box);
        if (legacy !== null) kept = cut(kept, legacy);
      }
    }
    return kept;
  };

  const createWalk = (): BoxClipWalk => {
    const placed = new Map<Element, boolean>();
    const heldInPlace = (element: Element | null, stop: Element): boolean => {
      if (element === null || element === stop) return false;
      const known = placed.get(element);
      if (known !== undefined) return known;
      const { bottom, position, top } = getComputedStyle(element);
      const held =
        position === "fixed" ||
        (position === "sticky" && (top !== "auto" || bottom !== "auto")) ||
        heldInPlace(element.parentElement, stop);
      placed.set(element, held);
      return held;
    };

    const rootStyle = getComputedStyle(document.documentElement);
    const screenClips = new Set<Element>([document.documentElement]);
    if (rootStyle.overflowX === "visible" && rootStyle.overflowY === "visible") {
      screenClips.add(document.body);
    }

    const rooms = new Map<Element, Edges>();
    const roomIn = (box: Element, stop: Element | null): Edges => {
      const known = rooms.get(box);
      if (known !== undefined) return known;
      const style = getComputedStyle(box);
      let room = clipOf(box, stop);
      if (
        box instanceof HTMLElement &&
        !screenClips.has(box) &&
        !/^(inline|contents)$|^table-(row|column|header|footer)/.test(style.display)
      ) {
        const { left, top } = box.getBoundingClientRect();
        const x = left + box.clientLeft;
        const y = top + box.clientTop;
        const clipsX = style.overflowX !== "visible";
        const clipsY = style.overflowY !== "visible";
        room = cut(room, {
          top: clipsY ? y : -Infinity,
          bottom: clipsY ? y + box.clientHeight : Infinity,
          left: clipsX ? x : -Infinity,
          right: clipsX ? x + box.clientWidth : Infinity,
        });
      }
      rooms.set(box, room);
      return room;
    };

    const clipOf = (element: Element, stop: Element | null): Edges => {
      const { position } = getComputedStyle(element);
      let holder = element.parentElement;
      if (position === "absolute" || position === "fixed") {
        while (holder !== null && holder !== stop) {
          const style = getComputedStyle(holder);
          if (holdsFixed(style) || (position === "absolute" && style.position !== "static")) break;
          holder = holder.parentElement;
        }
      }
      return holder === null || holder === stop ? open : roomIn(holder, stop);
    };

    return { heldInPlace, clipOf, roomIn };
  };

  window.__dispatchBoxClip = {
    open,
    cut,
    holdsFixed,
    insetOf,
    cutByInset,
    rectClipOf,
    clipByInsets,
    createWalk,
  };
}

/** Ensures `window.__dispatchBoxClip` is installed on `page`. */
export async function ensureBoxClip(page: Page): Promise<void> {
  await page.evaluate(boxClip);
}

/** Whether `target` is a Playwright `Locator` rather than a `Page`. */
function isLocator(target: Page | Locator): target is Locator {
  return "page" in target && typeof target.page === "function";
}

/**
 * Evaluates `read` on `target`'s page (a `Page` or a `Locator`) with the shared clip walk. The
 * read runs first, and only where it refuses with `BOX_CLIP_MISSING_MESSAGE` - a page that has
 * not had the walk installed, or a document a navigation replaced - is the walk installed and the
 * read run once more; any other error is thrown as it is. So each read is one round trip on a
 * page that holds the walk. Every read that calls `window.__dispatchBoxClip` is evaluated through
 * this wrapper.
 */
export async function evaluateWithBoxClip<Result>(
  target: Page,
  read: () => Result | Promise<Result>
): Promise<Result>;
export async function evaluateWithBoxClip<Arg, Result>(
  target: Page,
  read: (arg: Arg) => Result | Promise<Result>,
  arg: Arg
): Promise<Result>;
export async function evaluateWithBoxClip<El extends SVGElement | HTMLElement, Result>(
  target: Locator,
  read: (element: El) => Result | Promise<Result>
): Promise<Result>;
export async function evaluateWithBoxClip<El extends SVGElement | HTMLElement, Arg, Result>(
  target: Locator,
  read: (element: El, arg: Arg) => Result | Promise<Result>,
  arg: Arg
): Promise<Result>;
export async function evaluateWithBoxClip<Result>(
  target: Page | Locator,
  read: (...args: never[]) => Result | Promise<Result>,
  arg?: unknown
): Promise<Result> {
  // Playwright serializes an absent argument and an `undefined` one alike, so one call serves
  // both arities, as `locator.evaluate` or `page.evaluate`.
  const runRead = (): Promise<Result> =>
    isLocator(target)
      ? target.evaluate(read as (element: SVGElement | HTMLElement, arg: unknown) => Result, arg)
      : target.evaluate(read as (arg: unknown) => Result | Promise<Result>, arg);
  try {
    return await runRead();
  } catch (error) {
    if (!(error instanceof Error && error.message.includes(BOX_CLIP_MISSING_MESSAGE))) {
      throw error;
    }
  }
  await ensureBoxClip(isLocator(target) ? target.page() : target);
  return runRead();
}
