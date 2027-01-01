import { expect, type Locator, type Page } from "./test";

const WORDS = {
  acts: "[data-acts-at-once], [type='submit'], form button:not([type]), select, input, textarea, [contenteditable='true'], [role='switch'], [role='checkbox'], [role='radio'], [role='textbox'], [role='combobox']",
  controls: "a[href], button, summary, input, select, textarea, [tabindex]",
  part: "section, form, article, ul, ol, table, [role='tabpanel']",
  region: "[role='dialog'], aside, nav, main",
};

export async function expectHandedOn(error: Locator): Promise<void> {
  await expect(error).toBeVisible();
  await expect(error.getByRole("button", { name: /^Retry/ })).toHaveCount(0);
  const landing = () =>
    error.evaluate((node, { acts, controls, part, region }) => {
      const words = (element: Element | null) =>
        element === null ? "nothing" : element.outerHTML.slice(0, 200);
      const inSight = (element: Element) => {
        const box = element.getBoundingClientRect();
        let [top, bottom] = [Math.max(box.top, 0), Math.min(box.bottom, innerHeight)];
        for (let over = element.parentElement; over !== null; over = over.parentElement) {
          if (getComputedStyle(over).overflowY === "visible") continue;
          const clip = over.getBoundingClientRect();
          [top, bottom] = [Math.max(top, clip.top), Math.min(bottom, clip.bottom)];
        }
        return bottom > top;
      };
      const around = node.closest(region);
      if (around === null) return "the error stands in no region";
      const own = node.parentElement?.closest(part) ?? null;
      const place = own !== null && around.contains(own) ? own : around;
      const before = [...place.querySelectorAll<HTMLElement>(controls)].filter(
        (control) =>
          control.tabIndex >= 0 &&
          control.checkVisibility({ visibilityProperty: true }) &&
          !control.matches(`:disabled, ${acts}`) &&
          !control.contains(node) &&
          inSight(control) &&
          (control.compareDocumentPosition(node) & Node.DOCUMENT_POSITION_FOLLOWING) !== 0
      );
      const expected = before.at(-1) ?? place;
      const { activeElement } = document;
      if (activeElement === expected)
        return "the nearest control in sight before the error, or its part";
      const has = activeElement === document.body ? "BODY" : words(activeElement);
      return `${has} has the focus, and not ${words(expected)}`;
    }, WORDS);
  await expect
    .poll(landing, { message: "where the focus goes as the error comes", timeout: 5000 })
    .toBe("the nearest control in sight before the error, or its part");
}

export function returnToTab(page: Page): Promise<boolean> {
  return page.evaluate(() =>
    document.dispatchEvent(new Event("visibilitychange", { bubbles: true }))
  );
}

export async function expectFocusKept(page: Page): Promise<void> {
  await expect
    .poll(() => page.evaluate(() => document.activeElement?.tagName), {
      message: "the focus is not on the page body",
    })
    .not.toBe("BODY");
}
