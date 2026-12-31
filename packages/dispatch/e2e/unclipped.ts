import { expect, type Locator, type Page } from "@playwright/test";

export async function assertWhole(locator: Locator, verticalScrollport?: string): Promise<void> {
  if (verticalScrollport !== undefined) {
    await locator.scrollIntoViewIfNeeded();
    await expect(locator).toBeInViewport({ ratio: 1 });
  }
  const clips = await locator.evaluate((element, scrollport) => {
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
      const scrollsVertically =
        scrollport !== undefined &&
        node.matches(scrollport) &&
        (style.overflowY === "auto" || style.overflowY === "scroll");
      if (
        (!scrollsVertically &&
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
  }, verticalScrollport);
  expect(clips, clips.join(", ")).toEqual([]);
}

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
