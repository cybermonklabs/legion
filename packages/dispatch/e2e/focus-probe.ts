import type { Page } from "@playwright/test";

export async function startFocusProbe(page: Page): Promise<void> {
  await page.evaluate(() => {
    const log: string[] = [];
    (window as unknown as { __fp: string[] }).__fp = log;
    const t0 = performance.now();
    const at = () => Math.round(performance.now() - t0);
    const d = (el: EventTarget | null): string => {
      if (!(el instanceof Element)) return String(el);
      const row = el.closest("[data-tree-row]")?.getAttribute("data-tree-row") ?? "";
      return `${el.tagName} "${el.getAttribute("aria-label") ?? el.textContent?.slice(0, 20) ?? ""}" tid=${el.getAttribute("data-testid") ?? ""} row=${row.slice(0, 24)} tree=${el.closest('[role="tree"]') !== null} details=${el.closest("[data-details]") !== null}`;
    };
    document.addEventListener("focusin", (e) => log.push(`${at()} focusin ${d(e.target)}`), true);
    document.addEventListener("focusout", (e) => log.push(`${at()} focusout ${d(e.target)} -> ${d(e.relatedTarget)}`), true);
    document.addEventListener("keydown", (e) => log.push(`${at()} keydown ${e.key} on ${d(e.target)}`), true);
    const original = HTMLElement.prototype.focus;
    HTMLElement.prototype.focus = function (this: HTMLElement, ...rest: [FocusOptions?]) {
      const stack = (new Error().stack ?? "").split("\n").slice(2, 8).map((line) => line.trim().slice(0, 90)).join(" < ");
      log.push(`${at()} focus() ${d(this)} ${stack}`);
      return original.apply(this, rest);
    };
    new MutationObserver((records) => {
      for (const record of records) {
        for (const node of record.addedNodes) {
          if (node instanceof Element && (node.matches("textarea") || node.querySelector("textarea") !== null)) log.push(`${at()} added textarea under ${d(record.target)}`);
        }
      }
    }).observe(document.body, { childList: true, subtree: true });
    log.push(`textareas at start: ${[...document.querySelectorAll("textarea")].map(d).join(" | ")}; active ${d(document.activeElement)}`);
  });
}

export async function focusProbe(page: Page): Promise<string> {
  return JSON.stringify(await page.evaluate(() => (window as unknown as { __fp?: string[] }).__fp ?? ["no probe"]), null, 1);
}
