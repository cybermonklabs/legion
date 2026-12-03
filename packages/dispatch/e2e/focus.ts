import { expect, type Locator, type Page } from "@playwright/test";

/** The element holding the keyboard focus in `page`, read once: its tag and its name as a reader
 *  hears it - its own `aria-label`, else its first label, else its placeholder, else the first 40
 *  characters of its text - and whether it takes typed text, as a `<textarea>`, a content-editable
 *  element and an `<input>` of a text-entry type do. */
export function focusHolder(page: Page): Promise<{ name: string; takesText: boolean }> {
  return page.evaluate(() => {
    const active = document.activeElement;
    const takesText =
      active instanceof HTMLTextAreaElement ||
      (active instanceof HTMLElement && active.isContentEditable) ||
      (active instanceof HTMLInputElement &&
        ["", "text", "search", "email", "url", "tel", "number", "password"].includes(
          active.getAttribute("type") ?? ""
        ));
    const field = active as HTMLTextAreaElement | HTMLInputElement | null;
    const named =
      active?.getAttribute("aria-label") ||
      field?.labels?.[0]?.textContent?.trim() ||
      active?.getAttribute("placeholder") ||
      active?.textContent?.trim().slice(0, 40);
    return { name: `${active?.tagName.toLowerCase()} "${named}"`, takesText };
  });
}

/** The locator's label while it holds focus, or the tag of the element that holds it instead. */
export function focusLabel(locator: Locator, label: string): Promise<string | undefined> {
  return locator.evaluate(
    (element, name) =>
      document.activeElement === element ? name : document.activeElement?.tagName,
    label
  );
}

/** The focus holder's tag, role, name, test id and Inbox row for a failure message. */
export function describeFocus(page: Page): Promise<string> {
  return page.evaluate(() => {
    const active = document.activeElement;
    if (!(active instanceof HTMLElement) || active === document.body) return "the page's body";
    const tag = active.tagName.toLowerCase();
    const implicit: Record<string, string> = {
      a: "link",
      button: "button",
      hr: "separator",
      input: active.getAttribute("type") === "radio" ? "radio" : "textbox",
      section: active.hasAttribute("aria-label") ? "region" : "generic",
      textarea: "textbox",
    };
    const role = active.getAttribute("role") ?? implicit[tag] ?? "generic";
    const name = (active.getAttribute("aria-label") ?? active.textContent ?? "")
      .replace(/\s+/g, " ")
      .trim()
      .slice(0, 80);
    const inRow = active.closest("[data-inbox-row]")?.getAttribute("data-inbox-row") ?? "no row";
    return `<${tag}> role=${role} name="${name}" testid=${active.dataset.testid ?? "(none)"} in ${inRow}`;
  });
}

/** Whether `target` holds the focus. */
export function holdsFocus(target: Locator): Promise<boolean> {
  return target.evaluate((node) => node === document.activeElement);
}

/** Wait for one frame and one task, for redraws and focus placement. */
export function frameAndTask(page: Page): Promise<void> {
  return page.evaluate(() => {
    const done = Promise.withResolvers<void>();
    requestAnimationFrame(() => setTimeout(done.resolve, 0));
    return done.promise;
  });
}

/**
 * Each call presses Tab until its target holds focus and returns the presses it took.
 * A walk spends at most `presses` over all its calls.
 */
export function tabWalk(
  page: Page,
  presses: number
): (target: Locator, message: string) => Promise<number> {
  let left = presses;
  return async (target, message) => {
    for (let pressed = 0; ; pressed += 1) {
      // Tab moves focus within the press, so one reading after each press is enough.
      const reached = await target.evaluateAll((found) =>
        found.some((element) => element === document.activeElement)
      );
      if (reached) return pressed;
      if (left <= 0) {
        expect(left, `${message}; the focus is on ${await describeFocus(page)}`).toBeGreaterThan(0);
      }
      left -= 1;
      await page.keyboard.press("Tab");
    }
  };
}
