import { expect, type Locator, type Page } from "@playwright/test";

/** Reacquire the target if a resize remounts it into a different scroll container. */
export async function scrollFullyIntoView(locator: Locator): Promise<void> {
  await expect(async () => {
    await locator.evaluate(
      (element) => element.scrollIntoView({ behavior: "instant", block: "center" }),
      undefined,
      { timeout: 1_000 }
    );
    await expect(locator).toBeInViewport({ ratio: 1, timeout: 1_000 });
  }).toPass({ timeout: 5_000 });
}

/**
 * Nothing between `locator`'s own deepest content and the document clips it: no line-clamp or
 * ellipsis anywhere from its first text node up through every ancestor, and no ancestor actually
 * set to clip its own overflow (`overflow` other than `visible`) has grown past the box it sits
 * in. With `scrollIntoView`, a vertical scroller around the element is not a clip if the whole
 * element can be brought into view. The element itself and its contents still must fit, and
 * horizontal overflow is checked at every level. The walk starts at the deepest descendant
 * because a clamp can live on an inner span the locator wraps rather than on the element the
 * locator resolves to
 * (LEGION-559's issue title: a `line-clamp-2` span nested inside the `h1` the heading role
 * resolves to); descending first and climbing from there visits that span, then the heading,
 * then its ancestors, in one pass that also covers the ordinary case where `locator` already is
 * the clamped element (approval.e2e.ts's long-question `<p>`, whose only child is its text node).
 */
export async function assertWhole(
  locator: Locator,
  { scrollIntoView = false }: { scrollIntoView?: boolean } = {}
): Promise<void> {
  if (scrollIntoView) await scrollFullyIntoView(locator);
  const clips = await locator.evaluate((element, scrollIntoView) => {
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
      const canScrollToElement =
        scrollIntoView &&
        node !== element &&
        node.contains(element) &&
        (style.overflowY === "auto" || style.overflowY === "scroll");
      if (
        (!canScrollToElement &&
          style.overflowY !== "visible" &&
          node.scrollHeight > node.clientHeight + 1) ||
        (style.overflowX !== "visible" && node.scrollWidth > node.clientWidth + 1)
      ) {
        found.push(
          `${node.tagName}: ${node.scrollWidth}x${node.scrollHeight} in ${node.clientWidth}x${node.clientHeight}`
        );
      }
    }
    return found;
  }, scrollIntoView);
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
