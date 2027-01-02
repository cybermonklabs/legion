import { type BrowserContext, expect, type Locator, type Page } from "@playwright/test";

function storeScript(
  key: string,
  value: string,
  { unlessStored }: { unlessStored: boolean }
): string {
  const [name, stored] = [JSON.stringify(key), JSON.stringify(value)];
  const store = `window.localStorage.setItem(${name}, ${stored});`;
  const guarded = unlessStored
    ? `if (window.localStorage.getItem(${name}) === null) ${store}`
    : store;
  return `try { ${guarded} } catch {}`;
}

export async function withIssuePage(context: BrowserContext, login: string): Promise<void> {
  await context.addInitScript(
    storeScript(`dispatch.issue.page:${login.toLowerCase()}`, "outline", { unlessStored: false })
  );
}

export type IssuePageStart = "nothing stored" | "today";

export async function keepTodaysIssuePage(context: BrowserContext, login: string): Promise<void> {
  await context.addInitScript(
    storeScript(`dispatch.issue.page:${login.toLowerCase()}`, "tabs", { unlessStored: true })
  );
}

export async function withDetailsShut(context: BrowserContext, login: string): Promise<void> {
  await context.addInitScript(
    storeScript(`dispatch.issue.drawer:${login.toLowerCase()}`, "shut", { unlessStored: true })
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
  const inField = await page.evaluate<boolean>(
    `document.activeElement?.matches(${JSON.stringify(TEXT_FIELD)}) === true`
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
