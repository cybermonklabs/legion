import { expect, type Locator } from "@playwright/test";

export function markdownBody(card: Locator): Locator {
  return card.locator(".dispatch-markdown").first();
}

export function looseTextLength(element: Locator): Promise<number> {
  return element.evaluate((node) => {
    let loose = 0;
    for (const child of node.childNodes) {
      if (child.nodeType === Node.TEXT_NODE) {
        loose += child.textContent?.length ?? 0;
      }
    }
    return loose;
  });
}

export async function expectSettled(card: Locator): Promise<void> {
  await expect(card.locator("[data-markdown-pending]")).toHaveCount(0);
  await expect(card.locator("[data-markdown-fallback]")).toHaveCount(0);
}
