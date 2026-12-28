import { expect, test } from "bun:test";
import {
  coverageClass,
  emptyShellClass,
  loadErrorClass,
  loadingClass,
  minimapPlotClass,
  overviewItemClass,
  overviewLaggingClass,
  pendingAttribute,
  rowLevelAttribute,
  timelineFoldClass,
  timelineRowLabelClass,
  timelineRowTitleClass,
  warmingClass,
} from "../../shared/page-markers";

async function readSelectors(path: string): Promise<string[]> {
  const css = await Bun.file(new URL(path, import.meta.url)).text();
  return Array.from(
    css.replace(/\/\*.*?\*\//gsu, " ").matchAll(/([^{}]+)\{/gu),
    ([, selector]) => selector?.trim() ?? ""
  );
}

const selectors = await readSelectors("./styles.css");
const overviewSelectors = await readSelectors("./surfaces/overview/overview.css");
const pageClasses = [
  coverageClass,
  emptyShellClass,
  loadErrorClass,
  loadingClass,
  minimapPlotClass,
  timelineFoldClass,
  timelineRowLabelClass,
  timelineRowTitleClass,
  warmingClass,
];

test.each([
  ...pageClasses.map((name) => ({ name, selectors })),
  ...[overviewItemClass, overviewLaggingClass].map((name) => ({
    name,
    selectors: overviewSelectors,
  })),
])("the stylesheet selects the page class $name", ({ name, selectors }) => {
  const pattern = new RegExp(`\\.${name}(?![\\w-])`, "u");
  expect(selectors.some((selector) => pattern.test(selector))).toBe(true);
});

test("pending status is exempt from the old content's dimming", () => {
  expect(selectors.some((selector) => selector.includes(`:not([${pendingAttribute}])`))).toBe(true);
});

test("the stylesheet selects Timeline row levels", () => {
  const pattern = new RegExp(`\\[${rowLevelAttribute}\\s*=`, "u");
  expect(selectors.some((selector) => pattern.test(selector))).toBe(true);
});
