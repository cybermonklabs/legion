/** The one in-page describer that names an element in a report or a failure, shared by the
 *  focus-obscured reader (`readFocusCover`, `e2e/focus-obscured.ts`) and the scan's read of the
 *  openers no cover selector matches (`uncoveredOpeners`, `e2e/accessibility.e2e.ts`).
 *
 *  A function sent to the page through `page.evaluate` or `locator.evaluate` cannot import from a
 *  module, so `ensureElementDescriber(page)` installs the describer once on
 *  `window.__dispatchDescribeElement`, as `e2e/box-clip.ts` installs its clip walk, and
 *  `withElementDescriber(page, read)` runs `read` and installs the describer only when `read`
 *  refuses to run without it. Each read that uses the describer throws
 *  `ELEMENT_DESCRIBER_MISSING_MESSAGE` before it reads or changes anything when
 *  `window.__dispatchDescribeElement` is absent, so a caller that bypasses `withElementDescriber`
 *  fails by name instead of naming elements some other way.
 *
 *  A description holds:
 *  - `tag`: the element's tag name, in lower case;
 *  - `role`: its own `role` attribute, or null where it has none;
 *  - `name`: its accessible name, read in the order the accessible-name computation reads it - the
 *    text of the elements its `aria-labelledby` names, its `aria-label`, the text of its labels,
 *    its placeholder, its rendered text, its `title` - with white space collapsed and cut to 80
 *    characters;
 *  - `selector`: a CSS selector that prefers the test id, then the id. It is the element's own
 *    `data-testid` or id where it has one; otherwise a path of `>` steps up to the nearest ancestor
 *    with a `data-testid` or an id, or up to `body`, each step the tag and, among siblings of that
 *    tag, its place, and the element's own step with its `aria-label`. The selector's last
 *    compound always names the element itself, so a caller may add an attribute to it. */
import type { Page } from "@playwright/test";

/** What the describer answers for one element. */
export interface ElementDescription {
  readonly tag: string;
  readonly role: string | null;
  readonly name: string;
  readonly selector: string;
}

/** The error message every read that depends on `window.__dispatchDescribeElement` throws when the
 *  describer has not been installed on the page. */
export const ELEMENT_DESCRIBER_MISSING_MESSAGE =
  "the element describer is not installed: run this read through withElementDescriber";

declare global {
  interface Window {
    /** The shared element describer installed by `ensureElementDescriber`
     *  (`e2e/element-description.ts`). */
    __dispatchDescribeElement?: (element: Element) => ElementDescription;
  }
}

/** Installs `window.__dispatchDescribeElement` on `page` where it is not already set. */
export async function ensureElementDescriber(page: Page): Promise<void> {
  await page.evaluate(() => {
    if (window.__dispatchDescribeElement !== undefined) return;

    const collapsed = (text: string): string => text.replace(/\s+/g, " ").trim();

    const fullNameOf = (element: Element): string => {
      const labelledBy = element.getAttribute("aria-labelledby");
      if (labelledBy !== null) {
        const text = collapsed(
          collapsed(labelledBy)
            .split(" ")
            .map((id) => document.getElementById(id)?.textContent ?? "")
            .join(" ")
        );
        if (text !== "") return text;
      }
      const label = collapsed(element.getAttribute("aria-label") ?? "");
      if (label !== "") return label;
      if (
        element instanceof HTMLInputElement ||
        element instanceof HTMLTextAreaElement ||
        element instanceof HTMLSelectElement ||
        element instanceof HTMLButtonElement
      ) {
        const text = collapsed(
          [...(element.labels ?? [])].map((item) => item.textContent).join(" ")
        );
        if (text !== "") return text;
      }
      if (element instanceof HTMLInputElement || element instanceof HTMLTextAreaElement) {
        const placeholder = collapsed(element.placeholder);
        if (placeholder !== "") return placeholder;
      }
      const text = collapsed(
        element instanceof HTMLElement ? element.innerText : (element.textContent ?? "")
      );
      if (text !== "") return text;
      return collapsed(element.getAttribute("title") ?? "");
    };

    const anchorOf = (element: Element): string | null => {
      const testId = element.getAttribute("data-testid");
      if (testId !== null && testId !== "") return `[data-testid=${JSON.stringify(testId)}]`;
      if (element.id !== "") return `#${CSS.escape(element.id)}`;
      return null;
    };

    const selectorOf = (element: Element): string => {
      const steps: string[] = [];
      let at: Element = element;
      for (;;) {
        const anchor = anchorOf(at);
        if (anchor !== null) {
          steps.unshift(anchor);
          break;
        }
        const step = at;
        let written = step.tagName.toLowerCase();
        if (step === element) {
          const label = step.getAttribute("aria-label");
          if (label !== null && label !== "") written += `[aria-label=${JSON.stringify(label)}]`;
        }
        const parent = step.parentElement;
        if (parent !== null) {
          const sameTag = [...parent.children].filter((child) => child.tagName === step.tagName);
          if (sameTag.length > 1) written += `:nth-of-type(${sameTag.indexOf(step) + 1})`;
        }
        steps.unshift(written);
        if (parent === null || parent === document.body || parent === document.documentElement) {
          break;
        }
        at = parent;
      }
      return steps.join(" > ");
    };

    window.__dispatchDescribeElement = (element: Element): ElementDescription => {
      const role = collapsed(element.getAttribute("role") ?? "");
      return {
        tag: element.tagName.toLowerCase(),
        role: role === "" ? null : role,
        name: fullNameOf(element).slice(0, 80),
        selector: selectorOf(element),
      };
    };
  });
}

/**
 * Runs `read`, a read of `page` that calls `window.__dispatchDescribeElement`, and where it refuses
 * with `ELEMENT_DESCRIBER_MISSING_MESSAGE` - a page that has not had the describer installed, or a
 * document a navigation replaced - installs the describer and runs `read` once more; any other
 * error is thrown as it is. So each read is one round trip on a page that holds the describer.
 */
export async function withElementDescriber<Result>(
  page: Page,
  read: () => Promise<Result>
): Promise<Result> {
  try {
    return await read();
  } catch (error) {
    if (!(error instanceof Error && error.message.includes(ELEMENT_DESCRIBER_MISSING_MESSAGE))) {
      throw error;
    }
  }
  await ensureElementDescriber(page);
  return read();
}
