import { type BrowserContext, expect, type Locator, type Page, test } from "@playwright/test";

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
  const readProbe = () =>
    page
      .evaluate(() => (window as unknown as { __dp?: string[] }).__dp ?? [])
      .catch((error: unknown) => [`unreadable ${String(error)}`]);
  const pressed = !(await details.isVisible());
  if (pressed) await pressShiftMOnceOutsideTextFields(page, control);
  const label = `${test.info().project.name} ${test.info().title.slice(0, 50)} width=${page.viewportSize()?.width} url=${new URL(page.url()).pathname}`;
  try {
    await expect(
      details,
      "Details is not open after one Shift+M, pressed outside a text field"
    ).toBeVisible();
  } catch (error) {
    const lines = await readProbe();
    console.log(`PROBE LOST ${label} pressed=${pressed}\n${lines.slice(-200).join("\n")}\nPROBE END`);
    throw error;
  }
  const lines = await readProbe();
  const at = lines.findLastIndex((line) => / capture M /.test(line));
  const kept = lines.slice(Math.max(0, at - 12), at + 12).filter((line) => /capture|keymap|toggle-|setOpen|drawer open|focusin|focusout|app issueFrame/.test(line));
  console.log(`PROBE OK ${label} pressed=${pressed}\n${pressed ? kept.join("\n") : ""}\nPROBE END`);
  return details;
}
