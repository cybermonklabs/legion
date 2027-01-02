/** @stack stub Where a phone draws the focused control while a selection bar stands over the
 *  top of the page: the folders of an issue's Artifacts, the Inbox and a project's issue list,
 *  each over the answers of a fake scenario. */
import { expect, type Locator, type Page } from "@playwright/test";

import { foldersScenario } from "./fake/scenarios/folders";
import { longListsScenario } from "./fake/scenarios/long-lists";
import { fixtured } from "./stub/fixtures/fixtured";

const PHONE = { height: 844, width: 390 };
const BAR = '[data-control="selection-bar"]';
const STEPS = 8;

const folders = fixtured(foldersScenario().endpoints, () => foldersScenario().world);
const lists = fixtured(longListsScenario().endpoints, () => longListsScenario().world);
folders.use({ viewport: PHONE });
lists.use({ viewport: PHONE });

async function putJustBelowTheBar(control: Locator): Promise<void> {
  await control.evaluate((element, bar) => {
    const over = document.querySelector(bar)?.getBoundingClientRect().bottom ?? 0;
    window.scrollBy(0, element.getBoundingClientRect().top - over - 24);
  }, BAR);
  await control.focus();
}

async function focusUnderTheBar(page: Page): Promise<string | null> {
  return page.evaluate((bar) => {
    const cover = document.querySelector(bar)?.getBoundingClientRect();
    const focused = document.activeElement;
    if (cover === undefined || focused === null || focused === document.body) return null;
    const box = focused.getBoundingClientRect();
    const meets =
      Math.min(box.bottom, cover.bottom) - Math.max(box.top, cover.top) > 0 &&
      Math.min(box.right, cover.right) - Math.max(box.left, cover.left) > 0;
    const name = focused.getAttribute("aria-label") ?? focused.textContent?.trim().slice(0, 40);
    return meets
      ? `${name} at y ${Math.round(box.top)}-${Math.round(box.bottom)} under the bar at y ${Math.round(cover.top)}-${Math.round(cover.bottom)}`
      : null;
  }, BAR);
}

async function expectNoFocusUnderTheBar(page: Page): Promise<void> {
  const under: string[] = [];
  for (let step = 0; step < STEPS; step++) {
    await page.keyboard.press("Shift+Tab");
    const found = await focusUnderTheBar(page);
    if (found !== null) under.push(found);
  }
  expect(under).toEqual([]);
}

folders(
  "on a phone, Shift+Tab up the folders of an issue's Artifacts never leaves the focus under the selection bar @phone-only",
  async ({ page }) => {
    await page.goto(foldersScenario().start);
    await page.locator('[data-folder-fold="019a2c01-0000-7000-8000-0000000fa001"]').click();
    await page.locator('[data-folder-fold="019a2c01-0000-7000-8000-0000000fa002"]').click();
    await page.getByRole("checkbox", { name: "Select Rollout plan" }).click();
    await page.getByRole("checkbox", { name: "Select Retro" }).click();
    await expect(
      page.getByRole("toolbar", { name: "Selected documents and folders" })
    ).toBeVisible();
    await putJustBelowTheBar(page.getByRole("checkbox", { name: "Select spec.md" }));
    await expectNoFocusUnderTheBar(page);
  }
);

lists(
  "on a phone, Shift+Tab up the Inbox never leaves the focus under the selection bar @phone-only",
  async ({ page }) => {
    await page.goto("/");
    const marks = page.getByRole("checkbox", { name: /^Select (?!all)/ });
    await marks.nth(0).click();
    await marks.nth(1).click();
    await expect(page.getByRole("toolbar", { name: "Selected rows" })).toBeVisible();
    await putJustBelowTheBar(marks.nth(10));
    await expectNoFocusUnderTheBar(page);
  }
);

lists(
  "on a phone, Shift+Tab up a project's issue list to its header never leaves the focus under the selection bar @phone-only",
  async ({ page }) => {
    await page.goto("/projects/CORE/issues");
    const marks = page.getByRole("checkbox", { name: /^Select CORE-/ });
    await marks.nth(0).click();
    await marks.nth(1).click();
    await expect(page.getByRole("toolbar", { name: "Selected issues" })).toBeVisible();
    await page.evaluate(() => window.scrollTo(0, 0));
    await page.getByRole("searchbox", { name: "Search issues" }).focus();
    await expectNoFocusUnderTheBar(page);
  }
);
