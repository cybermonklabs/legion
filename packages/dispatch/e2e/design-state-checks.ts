import type { ElementHandle } from "@playwright/test";
import { expect, type Locator } from "./test";

export type Branch = "owned" | "lost";
export type State = "idle" | "pending" | "failed" | "retry";
export type Reading = Awaited<ReturnType<typeof measure>>;

export async function measure(root: ElementHandle, row: Locator, subject: string, label: string) {
  expect(await root.evaluate((item) => item.isConnected), `${label} early removal`).toBe(true);
  await expect(row, label).toBeVisible();
  expect(await row.evaluate((item, original) => item === original, root), `${label} original row`).toBe(true);
  return row.evaluate((item, { subject, label }) => {
    const field = (selector: string, name: string) => {
      const matches = item.querySelectorAll<HTMLElement>(selector);
      const element = matches[0];
      if (matches.length !== 1 || !element?.checkVisibility({ checkOpacity: true, checkVisibilityCSS: true })) {
        throw new Error(`${label} missing field ${name}, found ${matches.length} for ${selector}`);
      }
      return element;
    };
    const link = field("a", "key and title");
    const status = field('[data-list-part="status"][data-list-form="pill"]', "status");
    const attach = field(`button[aria-label="Attach ${subject} to components"]`, "attach");
    const exclude = field("button[aria-expanded]:not([aria-label])", "exclude");
    const rect = item.getBoundingClientRect();
    function box(bounds: DOMRect, part: string) {
      if (bounds.width <= 0 || bounds.height <= 0) throw new Error(`${label} empty ${part}`);
      return [bounds.x - rect.x, bounds.y - rect.y, bounds.width, bounds.height];
    }
    const fields = [
      { name: "title", element: link },
      { name: "status", element: status },
      { name: "attach", element: attach },
      { name: "exclude", element: exclude },
    ];
    fields.sort((a, b) => a.element.compareDocumentPosition(b.element) & Node.DOCUMENT_POSITION_FOLLOWING ? -1 : 1);
    const words = fields.map(({ name, element }) => ({ name, words: element.innerText.trim() }));
    const fragments: Record<string, number[]> = {};
    const heading = field('[data-row-layout="inline"]', "shared row");
    if (!heading.contains(link) || !heading.contains(status)) throw new Error(`${label} missing shared row places`);
    fragments.heading = box(heading.getBoundingClientRect(), "heading");
    for (const { name, element } of fields) {
      fragments[name] = box(element.getBoundingClientRect(), name);
      const walker = document.createTreeWalker(element, NodeFilter.SHOW_TEXT);
      let index = 0;
      for (let node = walker.nextNode(); node; node = walker.nextNode()) {
        if (!node.textContent?.trim() || !node.parentElement?.checkVisibility({ checkVisibilityCSS: true })) continue;
        const range = document.createRange();
        range.selectNodeContents(node);
        for (const bounds of range.getClientRects()) {
          if (bounds.width === 0) continue;
          fragments[`${name} word ${index++}`] = box(bounds, name);
        }
      }
      if (!index) throw new Error(`${label} empty words for ${name}`);
      if (name === "title" && (index < 3 || !element.innerText.startsWith(`${subject} · `))) {
        throw new Error(`${label} missing separate key, separator or title fragment`);
      }
    }
    fragments.ring = box(field('[data-list-form="pill"] svg[data-list-form="glyph"]', "status ring").getBoundingClientRect(), "ring");
    return { words, fragments };
  }, { subject, label });
}
