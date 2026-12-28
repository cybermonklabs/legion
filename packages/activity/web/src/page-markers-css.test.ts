import { expect, test } from "bun:test";
import {
  emptyShellClass,
  loadErrorClass,
  loadingClass,
  minimapPlotClass,
  pendingAttribute,
  warmingClass,
} from "../../shared/page-markers";

const css = await Bun.file(new URL("./styles.css", import.meta.url)).text();
const selectors = Array.from(css.matchAll(/([^{}]+)\{/gu), ([, selector]) => selector?.trim());
const classEnd = "(?![\\w-])";

test.each([emptyShellClass, loadErrorClass, loadingClass, minimapPlotClass, warmingClass])(
  "the stylesheet selects the page class %s",
  (name) => {
    const pattern = new RegExp(`\\.${name}${classEnd}`, "u");
    expect(selectors.some((selector) => selector && pattern.test(selector))).toBe(true);
  }
);

test("pending status is exempt from the old content's dimming", () => {
  expect(selectors.some((selector) => selector?.includes(`:not([${pendingAttribute}])`))).toBe(
    true
  );
});
