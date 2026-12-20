import type { Page } from "@playwright/test";

/** Diagnostic only, on a scratch branch that never merges: a log in the page of every focus
 *  change, with the stack that made it, read when `focusThePage` finds the focus taken back. */
export async function installFocusLog(page: Page): Promise<void> {
  await page.addInitScript(() => {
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
      if (log.length > 800) log.splice(0, log.length - 800);
    };
    Reflect.set(window, "__diagFocus", log);
    Reflect.set(window, "__diagFocusPush", push);
    Reflect.set(window, "__diagDescribe", describe);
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
      push({ active: describe(document.activeElement), stack: stack(), target: describe(this), type: "focus()" });
      focus.call(this, options);
    };
    const blur = HTMLElement.prototype.blur;
    HTMLElement.prototype.blur = function (this: HTMLElement) {
      push({ stack: stack(), target: describe(this), type: "blur()" });
      blur.call(this);
    };
    window.addEventListener("popstate", () => push({ href: location.href, type: "popstate" }));
  });
}

/** Prints the page's focus log as one diagnostic line the Job's driver maps to source lines. */
export async function printFocusLog(page: Page, holder: string): Promise<void> {
  const events: unknown = await page.evaluate(() => Reflect.get(window, "__diagFocus") ?? []);
  console.log(
    JSON.stringify({
      check: "diagnostic-only:accept-focus",
      events,
      holder,
      href: page.url(),
      now: await page.evaluate(() => Math.round(performance.now() * 10) / 10),
      side: process.env.DISPATCH_E2E_CORPUS_MAIN === "1" ? "main" : "head",
    })
  );
}
