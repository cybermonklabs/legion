import { expect, type Locator, type Page } from "@playwright/test";

/**
 * Nothing between `locator`'s own deepest content and the document clips it: no line-clamp or
 * ellipsis anywhere from its first text node up through every ancestor, and no ancestor actually
 * set to clip its own overflow (`overflow` other than `visible`) has grown past the box it sits
 * in. A page taller than its viewport scrolling normally (`overflowY: visible` on `html`) is not
 * a clip, so the walk never flags that; an ancestor set to clip, with content that no longer fits
 * it, is. The walk starts at the deepest descendant rather than `locator` itself because a clamp
 * can live on an inner span the locator wraps, not on the element the locator resolves to
 * (LEGION-559's issue title: a `line-clamp-2` span nested inside the `h1` the heading role
 * resolves to); descending first and climbing from there visits that span, then the heading,
 * then its ancestors, in one pass that also covers the ordinary case where `locator` already is
 * the clamped element (approval.e2e.ts's long-question `<p>`, whose only child is its text node).
 */
export async function assertWhole(locator: Locator): Promise<void> {
  const clips = await locator.evaluate((element) => {
    const found: string[] = [];
    let deepest: Node = element;
    while (deepest.firstChild !== null) {
      deepest = deepest.firstChild;
    }
    for (
      let node: Element | null = deepest.parentElement;
      node !== null;
      node = node.parentElement
    ) {
      const style = getComputedStyle(node);
      if (style.webkitLineClamp !== "none" || style.textOverflow === "ellipsis") {
        found.push(`${node.tagName}: line clamp ${style.webkitLineClamp}, ${style.textOverflow}`);
      }
      if (
        (style.overflowY !== "visible" && node.scrollHeight > node.clientHeight + 1) ||
        (style.overflowX !== "visible" && node.scrollWidth > node.clientWidth + 1)
      ) {
        found.push(
          `${node.tagName}: ${node.scrollWidth}x${node.scrollHeight} in ${node.clientWidth}x${node.clientHeight}`
        );
      }
    }
    return found;
  });
  expect(clips, clips.join(", ")).toEqual([]);
}

/** Fails the row where `locator`'s own box scrolls sideways: its content wider than its box. A
 *  box whose overflow scrolls is checked itself, which `assertWhole` does not do for an empty
 *  box or for a box under its first leaf. */
export async function assertNoSidewaysScroll(locator: Locator, what: string): Promise<void> {
  const { client, scroll } = await locator.evaluate((element) => ({
    client: element.clientWidth,
    scroll: element.scrollWidth,
  }));
  expect(
    scroll,
    `${what} scrolls sideways: ${scroll} px of content in ${client} px`
  ).toBeLessThanOrEqual(client);
}

/**
 * Nothing on the page is wider than the viewport the browser was given. A phone zooms out to fit
 * a page wider than the device, and which measure that zoom moves depends on the page: the
 * visual viewport can grow, so `window.innerWidth` exceeds the device width while `clientWidth`
 * stays 390 (an unbroken document title in a flex row), or the layout viewport can widen with
 * it, so `scrollWidth` alone, compared against the zoomed-out `clientWidth`, passes (a 1,000-
 * character search chip). So both are checked: `innerWidth` is still the viewport's width, and
 * nothing is wider than `clientWidth`. Both are whole pixels, so the comparisons are exact.
 *
 * The read and both checks are retried because a resize settles on two clocks: the engine applies
 * the shell's `xl:` breakpoint the moment the viewport reaches 1280px, while the margin's wrapper
 * only stops being `contents` when React re-renders it, a task or two later, on the
 * `useMediaQuery` state it reads. In between, the compact bottom sheet is an in-flow, full-width
 * flex child of the shell, which takes most of the row and squeezes `<main>` down to its padding,
 * so content inside it sticks out past the viewport. The retry hides no real overflow: a settled
 * page that does not fit never passes, and the failure at the timeout is the check below, naming
 * both widths.
 */
export async function assertPageFits(page: Page): Promise<void> {
  await expect(async () => {
    const layout = await page.evaluate(() => ({
      clientWidth: document.documentElement.clientWidth,
      innerWidth: window.innerWidth,
      scrollWidth: document.documentElement.scrollWidth,
    }));
    expect(
      layout.innerWidth,
      `the page zoomed out to ${layout.innerWidth}px to fit content wider than the viewport`
    ).toBe(page.viewportSize()?.width);
    expect(
      layout.scrollWidth,
      `page ${layout.scrollWidth}px wide in a ${layout.clientWidth}px viewport`
    ).toBeLessThanOrEqual(layout.clientWidth);
  }).toPass({ timeout: 5_000 });
}

// The two readings below are the new issue page's (part N's R9, R12): each walks the whole
// subtree of the scope, and every box above it, through `assertUnclipped`.
// `main`'s `assertWhole` above keeps its own walk, one chain from the first leaf up, unchanged.

/**
 * The subtree walk for a box that is meant to scroll down: the issue page's Details holds
 * the properties, the focused node's facts and the whole conversation, so it is taller than the
 * screen and scrolls vertically by design (`features/margin/MarginSheet.tsx`'s `overflow-y-auto`
 * on a `h-dvh` rail). R17 bans scrolling in *two* dimensions, never in one, so this is the same
 * `"every-word"` reading with `down: false`: a sideways clip still fails, and so does a line
 * clamp that is cutting lines, since a line a clamp took is a line the reader does not have
 * whichever way the box scrolls.
 */
export async function assertWholeAcross(locator: Locator): Promise<void> {
  await assertUnclipped(locator, { down: false, reading: "every-word" });
}

/**
 * The weaker of the two readings, for a box that may shorten its own text: no box inside
 * `locator` *scrolls* past its own edge, and `locator`'s own right edge is inside the box that
 * holds it. Neither a clamp nor a box that cuts is read at all - this is `"scrolls-only"`,
 * and `Reading` below says what that counts and what the other one does.
 *
 * A row of the issue tree is the case this exists for (`e2e/issue-layout.e2e.ts`, c-reflow). A
 * row is one line by design and cuts its first line at a sentence end, or at a word boundary
 * by 100 characters where it wraps and to the pixels its own box leaves it where it does not
 * (`web/src/features/issue/NodeRow.tsx`, `one-line.ts`), and the focused node's body holds
 * that text whole - c-tree reads the body against the stored text - so the reader loses no
 * word to the cut: they open the node. The line's own box is `overflow: hidden`, which the
 * stronger reading counts as a cut wherever the words reach past it, measured at 1440 px on
 * the `truncate` that box once carried as `span…truncate: 323x20 in 186x20`, and it would be
 * right to for a scope that promises every word on screen. A row promises something else,
 * which is what this reads: whatever it shortened, it fits the box it is drawn in and takes
 * the page nowhere sideways.
 *
 * This is not an exception inside `assertWhole`: the identity block, the preset row and the
 * panel keep that reading unchanged, and a scope that wants this one asks for it by name.
 */
export async function assertFitsItsBox(locator: Locator): Promise<void> {
  await assertUnclipped(locator, { down: true, reading: "scrolls-only" });
  const over = await locator.evaluate((element) => {
    const parent = element.parentElement;
    if (parent === null) return null;
    const box = element.getBoundingClientRect();
    const holder = parent.getBoundingClientRect();
    if (box.right <= holder.right + 1) return null;
    return `${Math.round(box.right)} past the ${Math.round(holder.right)} its container ends at`;
  });
  expect(over, over ?? "").toBeNull();
}

/**
 * Runs `assertFitsItsBox`'s reading (`"scrolls-only"`, `down: true`, and the right-edge check
 * against each element's parent) over every element matched by `rows` - or only the elements at
 * `indices`, where a caller filters in the page - in one `evaluateAll` round trip, and fails once
 * naming every element that fails and every missing index, with up to `CLIPS_NAMED` clips per element.
 */
export async function assertEachFitsItsBox(
  rows: Locator,
  indices?: readonly number[]
): Promise<void> {
  const findings = await rows.evaluateAll(readUnclipped, {
    checkHolder: true,
    indices,
    named: CLIPS_NAMED,
    readsDown: true,
    readsEveryWord: false,
  });
  const failures = findings.map(({ clips, label, over }) => {
    const parts: string[] = [];
    if (clips.length > 0) parts.push(clips.join(", "));
    if (over !== null) parts.push(over);
    return `${label}: ${parts.join("; ")}`;
  });
  expect(failures, failures.join(" | ")).toEqual([]);
}

/**
 * Which question a scope is asking, said once here because the two readings differ in one
 * thing: what counts as a box holding content past its own edge.
 *
 * - `"every-word"` asks **does the reader have every word**. Every box that is not `visible`
 *   counts, so `overflow: hidden` is a finding exactly as an ellipsis is - a word cut off is a
 *   word gone whether or not the box advertised the cut - and a clamp that is cutting counts
 *   too. `assertWhole` and `assertWholeAcross` read this.
 * - `"scrolls-only"` asks **does this box scroll sideways**, which is R17's question: it bans
 *   scrolling in two dimensions and never cutting. Only a box that can be scrolled counts -
 *   `overflow` of `auto`, `scroll` or `overlay` - `hidden` and `clip` do not, and a clamp is
 *   not read at all. `assertFitsItsBox` reads this.
 *
 * `down` is the other half of what a caller means: whether the reading covers what a box hides
 * *below* its own edge. A box that scrolls down by design - the issue page's right-hand panel -
 * takes `down: false`, which drops the vertical half of the overflow rule and keeps every other
 * part, the sideways cut and the cutting line clamp included.
 */
type Reading = "every-word" | "scrolls-only";

/** How many clipped elements a failure names. A scope holds hundreds, and a page that clips at
 *  all usually clips in several places at once; ten of them, each with its tag, its classes and
 *  its two sizes, say where to look without printing a subtree. */
const CLIPS_NAMED = 10;

interface UnclippedArgs {
  readonly checkHolder: boolean;
  readonly indices?: readonly number[];
  readonly named: number;
  readonly readsDown: boolean;
  readonly readsEveryWord: boolean;
}

interface UnclippedFinding {
  readonly clips: readonly string[];
  readonly label: string;
  readonly over: string | null;
}

/**
 * In-page reading shared between `assertUnclipped` (`locator.evaluate`) and
 * `assertEachFitsItsBox` (`locator.evaluateAll`): self-contained so Playwright serializes it into
 * the browser with no closure references. The bun case `__tests__/unclipped.test.ts` reads it too.
 */
export function readUnclipped(
  target: Element | Element[],
  asked: UnclippedArgs
): UnclippedFinding[] {
  const all = Array.isArray(target) ? target : [target];
  const findings: UnclippedFinding[] = [];
  const elements =
    asked.indices === undefined
      ? all
      : asked.indices.flatMap((index) => {
          const element = all[index];
          if (element !== undefined) return [element];
          findings.push({
            clips: [`index ${index} names no element of the ${all.length} the locator matched`],
            label: `index ${index}`,
            over: null,
          });
          return [];
        });
  const where = (node: Element) => {
    // Runs in the browser inside `evaluate` / `evaluateAll` on a DOM Element, not a Playwright locator.
    const classes = node.getAttribute("class");
    return `${node.tagName.toLowerCase()}${classes === null ? "" : `.${classes}`}`;
  };
  const holds = (overflow: string) =>
    asked.readsEveryWord
      ? overflow !== "visible"
      : overflow === "auto" || overflow === "scroll" || overflow === "overlay";
  for (const element of elements) {
    const found: string[] = [];
    const read = (node: Element) => {
      const style = getComputedStyle(node);
      // Whether a reader on the screen sees this box at all: an element the page takes out of
      // the drawing and leaves to assistive technology is a box of a pixel or less, or one
      // with a `clip-path`, and either way nothing it holds is drawn.
      const rect = node.getBoundingClientRect();
      if (!((rect.width > 1 || rect.height > 1) && style.clipPath === "none")) return false;
      const size = `${node.scrollWidth}x${node.scrollHeight} in ${node.clientWidth}x${node.clientHeight}`;
      const cutsAcross = node.scrollWidth > node.clientWidth + 1;
      // A box that puts every word on one line holds one line, so nothing of it can be
      // hidden below: what stands past its height is the leading of that line (the doc
      // above). Its sideways cut is read as any other box's.
      const oneLine = style.whiteSpace === "nowrap";
      const cutsDown = !oneLine && node.scrollHeight > node.clientHeight + 1;
      // A declaration cuts nothing until the text is longer than its box, in the direction
      // that declaration cuts: an ellipsis takes words off the end of a line, a line clamp
      // takes lines off the end of a box.
      if (
        asked.readsEveryWord &&
        ((style.textOverflow === "ellipsis" && cutsAcross) ||
          (style.webkitLineClamp !== "none" && cutsDown))
      ) {
        found.push(
          `${where(node)}: line clamp ${style.webkitLineClamp}, ${style.textOverflow}, ${size}`
        );
      }
      // What counts as a box holding content past its edge: every box that is not `visible`
      // for `"every-word"`, and only a box that can be scrolled for `"scrolls-only"` (the
      // `Reading` above).
      if (
        (asked.readsDown && holds(style.overflowY) && cutsDown) ||
        (holds(style.overflowX) && cutsAcross)
      ) {
        found.push(`${where(node)}: ${size}`);
      }
      return true;
    };
    // Down the subtree child by child rather than over one flat list, so an element that is
    // not drawn takes its own descendants out of the walk with it.
    const descend = (node: Element) => {
      if (!read(node)) return;
      for (const child of node.children) descend(child);
    };
    descend(element);
    for (let node = element.parentElement; node !== null; node = node.parentElement) read(node);
    const clips =
      found.length <= asked.named
        ? found
        : [...found.slice(0, asked.named), `and ${found.length - asked.named} more`];
    let over: string | null = null;
    if (asked.checkHolder) {
      const parent = element.parentElement;
      if (parent !== null) {
        const box = element.getBoundingClientRect();
        const holder = parent.getBoundingClientRect();
        if (box.right > holder.right + 1) {
          over = `${Math.round(box.right)} past the ${Math.round(holder.right)} its container ends at`;
        }
      }
    }
    if (clips.length > 0 || over !== null) {
      findings.push({ clips, label: where(element), over });
    }
  }
  return findings;
}

async function assertUnclipped(
  locator: Locator,
  asked: { down: boolean; reading: Reading }
): Promise<void> {
  // One `evaluate` over the whole subtree: a round trip per element would be hundreds of them
  // per scope, and the six widths of c-reflow pay for every one.
  const findings = await locator.evaluate(readUnclipped, {
    checkHolder: false,
    named: CLIPS_NAMED,
    readsDown: asked.down,
    readsEveryWord: asked.reading === "every-word",
  });
  const clips = findings[0]?.clips ?? [];
  expect(clips, clips.join(", ")).toEqual([]);
}
