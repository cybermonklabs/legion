import type { BrowserContext, Page } from "@playwright/test";

function install(): void {
  {
    if ((window as unknown as { __zp?: string[] }).__zp !== undefined) return;
    const log: string[] = [];
    (window as unknown as { __zp: string[] }).__zp = log;
    const at = () => Math.round(performance.now());
    const d = (el: EventTarget | null): string => {
      if (!(el instanceof Element)) return String(el);
      const row = el.closest("[data-tree-row]")?.getAttribute("data-tree-row") ?? "";
      return `${el.tagName} "${(el.getAttribute("aria-label") ?? el.textContent ?? "").slice(0, 24)}" tid=${el.getAttribute("data-testid") ?? ""} row=${row.slice(0, 20)} line=${el.closest("[data-tree-line]") !== null} tree=${el.closest('[role="tree"]') !== null} turn=${el.closest("[data-turn]")?.getAttribute("data-turn")?.slice(0, 20) ?? ""}`;
    };
    document.addEventListener("focusin", (e) => log.push(`${at()} focusin ${d(e.target)}`), true);
    document.addEventListener("focusout", (e) => log.push(`${at()} focusout ${d(e.target)} -> ${d(e.relatedTarget)}`), true);
    document.addEventListener("keydown", (e) => log.push(`${at()} keydown ${e.key} on ${d(e.target)}`), true);
    const original = HTMLElement.prototype.focus;
    HTMLElement.prototype.focus = function (this: HTMLElement, ...rest: [FocusOptions?]) {
      log.push(`${at()} focus() ${d(this)} connected=${this.isConnected}`);
      for (const line of (new Error().stack ?? "").split("\n").slice(2, 10)) {
        log.push(`   ${line.trim().replace(/https?:\/\/[^/]+\/assets\//, "").slice(0, 140)}`);
      }
      return original.apply(this, rest);
    };
    const mark = () => {
      const tree = document.querySelector('[role="tree"]');
      const list = document.querySelector('section[aria-label="Conversation"]');
      return `tree=${tree !== null} rows=${document.querySelectorAll("[data-tree-row]").length} list=${list !== null} turns=${document.querySelectorAll("[data-turn]").length} active=${d(document.activeElement)}`;
    };
    let last = "";
    const watch = () => {
      const now = mark();
      if (now !== last) log.push(`${at()} STATE ${now} path=${location.pathname}${location.search}`);
      last = now;
      requestAnimationFrame(watch);
    };
    requestAnimationFrame(watch);
  }
}

export async function probeFocusFromStart(context: BrowserContext): Promise<void> {
  await context.addInitScript(install);
}

export async function probeFocusNow(page: Page): Promise<void> {
  await page.evaluate(install);
}

export async function focusLog(page: Page): Promise<string> {
  const log = await page.evaluate(
    () => (window as unknown as { __zp?: string[] }).__zp ?? ["no probe"]
  );
  return log.slice(-160).join("\n");
}
