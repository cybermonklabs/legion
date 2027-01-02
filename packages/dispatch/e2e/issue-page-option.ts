import { type BrowserContext, expect, type Locator, type Page } from "@playwright/test";

export async function withIssuePage(context: BrowserContext, login: string): Promise<void> {
  await context.addInitScript(
    ({ key }) => {
      try {
        window.localStorage.setItem(key, "outline");
      } catch {}
    },
    { key: `dispatch.issue.page:${login.toLowerCase()}` }
  );
}

export async function withDetailsShut(context: BrowserContext, login: string): Promise<void> {
  await context.addInitScript(
    ({ key }) => {
      try {
        if (window.localStorage.getItem(key) === null) window.localStorage.setItem(key, "shut");
      } catch {}
    },
    { key: `dispatch.issue.drawer:${login.toLowerCase()}` }
  );
}

export const DOCKED_DETAILS_WIDTH = 1280;

const TEXT_FIELD = [
  "textarea",
  "select",
  '[contenteditable]:not([contenteditable="false"])',
  '[role="combobox"]',
  '[role="textbox"]',
  'input:not([type="button"], [type="checkbox"], [type="radio"], [type="reset"], [type="submit"])',
].join(", ");

async function pressShiftMOnceOutsideTextFields(page: Page, control: Locator): Promise<void> {
  const inField = await page.evaluate(
    (field) => document.activeElement?.matches(field) === true,
    TEXT_FIELD
  );
  if (inField) await control.focus();
  await page.keyboard.press("Shift+M");
}

export async function openDetailsDrawer(page: Page): Promise<Locator> {
  const details = page.getByTestId("desktop-margin-shell");
  if ((page.viewportSize()?.width ?? 0) >= DOCKED_DETAILS_WIDTH) {
    await expect(
      page.locator("[data-details-dock] aside[data-details]"),
      "the page's dock does not hold Details"
    ).toHaveCount(1);
  }
  const control = page.getByTestId("issue-details-control");
  await expect(control, "the head draws no Details control").toBeVisible();
  if (!(await details.isVisible())) await pressShiftMOnceOutsideTextFields(page, control);
  await expect(
    details,
    "Details is not open after one Shift+M, pressed outside a text field"
  ).toBeVisible();
  return details;
}
