import { expect, type Page } from "./test";

declare global {
  interface Window {
    __pulsed?: string[];
  }
}

export interface PulseWatch {
  expectOn(id: string): Promise<void>;
  forget(): Promise<void>;
  seen(): Promise<readonly string[]>;
}

export async function watchPulses(page: Page, within = ":root"): Promise<PulseWatch> {
  await page.addInitScript((within) => {
    const seen: string[] = [];
    window.__pulsed = seen;
    let drawn = new Set<string>();
    new MutationObserver(() => {
      const now = new Set<string>();
      for (const pulse of document.querySelectorAll(`${within} .dispatch-mark-pulse`)) {
        const mark = pulse.closest("[data-id]") ?? pulse.querySelector("[data-id]");
        const table = pulse.matches("[data-markdown-table-frame]")
          ? pulse.querySelector("table")
          : null;
        const id =
          pulse.getAttribute("data-block-id") ??
          table?.getAttribute("data-block-id") ??
          mark?.getAttribute("data-id");
        if (id != null) now.add(id);
      }
      for (const id of now) if (!drawn.has(id)) seen.push(id);
      drawn = now;
    }).observe(document, {
      attributeFilter: ["class"],
      attributes: true,
      childList: true,
      subtree: true,
    });
  }, within);
  const seen = () => page.evaluate(() => [...(window.__pulsed ?? [])]);
  return {
    expectOn: (id) =>
      expect.poll(seen, { message: "the blocks and marks that the page has pulsed" }).toContain(id),
    forget: async () => {
      await expect(page.locator(".dispatch-mark-pulse")).toHaveCount(0);
      await page.evaluate(() => {
        window.__pulsed?.splice(0);
      });
    },
    seen,
  };
}
