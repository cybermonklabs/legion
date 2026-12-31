import type { Page } from "@playwright/test";

const FIND_SCROLLPORT = `(() => {
  const groups = document.querySelector('[data-issue-page] [data-issue-sidebar]');
  if (groups === null) throw new Error("the issue properties did not mount");
  for (let node = groups.parentElement; node !== null && node !== document.body; node = node.parentElement) {
    const overflow = getComputedStyle(node).overflowY;
    if ((overflow === "auto" || overflow === "scroll") && node.scrollHeight > node.clientHeight) {
      return node;
    }
  }
  return null;
})()`;

export function historyScrollRange(page: Page): Promise<{ end: number; top: number }> {
  return page.evaluate(`(() => {
    const port = ${FIND_SCROLLPORT};
    const owner = port ?? document.scrollingElement;
    if (owner === null) throw new Error("no scroll owner for the issue properties");
    return { end: owner.scrollHeight - owner.clientHeight, top: owner.scrollTop };
  })()`) as Promise<{ end: number; top: number }>;
}

export function historyScrollTop(page: Page): Promise<number> {
  return page.evaluate(`(() => {
    const port = ${FIND_SCROLLPORT};
    return port === null ? window.scrollY : port.scrollTop;
  })()`) as Promise<number>;
}

export async function scrollHistoryTo(page: Page, top: number): Promise<void> {
  await page.evaluate(`(() => {
    const port = ${FIND_SCROLLPORT};
    if (port === null) window.scrollTo(0, ${top});
    else port.scrollTo({ top: ${top} });
  })()`);
}

export async function scrollHistoryBy(page: Page, delta: number): Promise<void> {
  await page.evaluate(`(() => {
    const port = ${FIND_SCROLLPORT};
    if (port === null) window.scrollBy(0, ${delta});
    else port.scrollBy({ top: ${delta} });
  })()`);
}

export function historyViewport(page: Page): Promise<{ bottom: number; top: number }> {
  return page.evaluate(`(() => {
    const port = ${FIND_SCROLLPORT};
    if (port === null) {
      const header = document.querySelector('[data-issue-page] [data-issue-header] > :first-child');
      if (header === null) throw new Error("the issue header did not mount");
      const top = getComputedStyle(header).position === "sticky"
        ? Math.max(0, header.getBoundingClientRect().bottom)
        : 0;
      return { bottom: window.innerHeight, top };
    }
    const box = port.getBoundingClientRect();
    return { bottom: box.bottom, top: box.top };
  })()`) as Promise<{ bottom: number; top: number }>;
}
