import type { Page } from "@playwright/test";

/** How many of the page's latest focus changes the log keeps. */
const FOCUS_LOG_ENTRIES = 800;

/**
 * Keeps, inside the page, a log of every focus change with the stack that made it: each focusin
 * and focusout, and each call of `focus()` and `blur()`. A page that takes the focus back after
 * `focusThePage` left it does so rarely, and a trace alone shows which element holds the focus,
 * not which code put it there, so `focusThePage` prints this log when it fails (`printFocusLog`).
 * It changes no focus and no assertion.
 */
export async function installFocusLog(page: Page): Promise<void> {
  await page.addInitScript((entries: number) => {
    const log: object[] = [];
    const describe = (target: unknown): string | null => {
      if (target === null || target === undefined) return null;
      if (target === document) return "document";
      if (target === window) return "window";
      if (!(target instanceof Element)) return String(target);
      const role = target.getAttribute("role");
      const node = target.getAttribute("data-node-id") ?? target.id;
      const words = (target.getAttribute("aria-label") ?? target.textContent ?? "")
        .replace(/\s+/g, " ")
        .trim()
        .slice(0, 50);
      return `${target.tagName.toLowerCase()}${role === null ? "" : `[role=${role}]`}${node ? `#${node}` : ""} "${words}"`;
    };
    const stack = () =>
      (new Error().stack ?? "")
        .split("\n")
        .slice(2, 18)
        .map((line) => line.trim())
        .join(" | ");
    const push = (entry: Record<string, unknown>) => {
      log.push({ t: Math.round(performance.now() * 10) / 10, ...entry });
      if (log.length > entries) log.splice(0, log.length - entries);
    };
    Reflect.set(window, "__focusLog", log);
    for (const type of ["focusin", "focusout"]) {
      window.addEventListener(
        type,
        (event) => {
          push({
            related: event instanceof FocusEvent ? describe(event.relatedTarget) : null,
            stack: stack(),
            target: describe(event.target),
            type,
          });
        },
        true
      );
    }
    const focus = HTMLElement.prototype.focus;
    HTMLElement.prototype.focus = function (this: HTMLElement, options?: FocusOptions) {
      push({
        active: describe(document.activeElement),
        stack: stack(),
        target: describe(this),
        type: "focus()",
      });
      focus.call(this, options);
    };
    const blur = HTMLElement.prototype.blur;
    HTMLElement.prototype.blur = function (this: HTMLElement) {
      push({ stack: stack(), target: describe(this), type: "blur()" });
      blur.call(this);
    };
  }, FOCUS_LOG_ENTRIES);
}

/** Prints the page's focus log (`installFocusLog`), with the element that took the focus back, as
 *  one line of the run's output; a page with no log prints an empty one. */
export async function printFocusLog(page: Page, holder: string): Promise<void> {
  const events: unknown = await page.evaluate(() => Reflect.get(window, "__focusLog") ?? []);
  console.log(
    JSON.stringify({
      check: "focus-log",
      events,
      holder,
      href: page.url(),
      side: process.env.DISPATCH_E2E_CORPUS_MAIN === "1" ? "main" : "head",
    })
  );
}
