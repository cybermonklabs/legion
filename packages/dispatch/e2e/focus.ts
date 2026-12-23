import { expect, type Locator, type Page } from "@playwright/test";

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

export function holdsFocus(target: Locator): Promise<boolean> {
  return target.evaluate((node) => node === document.activeElement);
}

export function frameAndTask(page: Page): Promise<void> {
  return page.evaluate(() => {
    const done = Promise.withResolvers<void>();
    requestAnimationFrame(() => setTimeout(done.resolve, 0));
    return done.promise;
  });
}

export async function tabTo(
  page: Page,
  target: Locator,
  what: string,
  limit: number
): Promise<void> {
  // Each read follows a key press whose focus move the browser makes before the press resolves,
  // and the line after the loop reads the focus again and fails with its holder.
  for (let pressed = 0; pressed < limit && !(await holdsFocus(target)); pressed += 1) {
    await page.keyboard.press("Tab");
  }
  expect(
    await holdsFocus(target),
    `Tab reaches ${what}; the focus is on ${await describeFocus(page)}`
  ).toBe(true);
}

export function focusLabel(locator: Locator, label: string): Promise<string | undefined> {
  return locator.evaluate(
    (element, name) =>
      document.activeElement === element ? name : document.activeElement?.tagName,
    label
  );
}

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
