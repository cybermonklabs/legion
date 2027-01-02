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

export type IssuePageStart = "nothing stored" | "today";

export async function keepTodaysIssuePage(context: BrowserContext, login: string): Promise<void> {
  await context.addInitScript(
    ({ key }) => {
      try {
        if (window.localStorage.getItem(key) === null) window.localStorage.setItem(key, "tabs");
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

const OPENING_LANDED = "landed";

const CARET_LATE_MS = 5_000;

async function openingLandedForShiftM(page: Page): Promise<boolean> {
  return expect
    .poll(
      () =>
        page.evaluate((landed) => {
          const conversation = document.querySelector<HTMLElement>("#issue-conversation-panel");
          if (conversation === null || !conversation.checkVisibility()) return landed;
          const tree = conversation.querySelector<HTMLElement>('[data-testid="tree-tab"]');
          if (tree === null) {
            return conversation.querySelector('[role="tree"], textarea') === null
              ? "the conversation is not drawn yet"
              : landed;
          }
          if (tree.querySelector('[role="treeitem"], [data-tree-line]') !== null) return landed;
          if (tree.querySelector("[data-tree-blank]") === null) return landed;
          if (window.matchMedia("(pointer: coarse)").matches) return landed;
          const active = document.activeElement;
          if (active !== null && active !== document.body) return landed;
          return "the empty conversation has not put its caret in Row words yet";
        }, OPENING_LANDED),
      { timeout: CARET_LATE_MS }
    )
    .toBe(OPENING_LANDED)
    .then(
      () => true,
      () => false
    );
}

async function pressShiftMOnceOutsideTextFields(page: Page, control: Locator): Promise<string> {
  const landed = await openingLandedForShiftM(page);
  const inField = await page.evaluate(
    (field) => document.activeElement?.matches(field) === true,
    TEXT_FIELD
  );
  if (inField) await control.focus();
  await page.keyboard.press("Shift+M");
  return landed
    ? ""
    : `, though the conversation had not drawn itself or put its caret in Row words within ${CARET_LATE_MS} ms`;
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
  const late = (await details.isVisible())
    ? ""
    : await pressShiftMOnceOutsideTextFields(page, control);
  await expect(
    details,
    `Details is not open after one Shift+M, pressed once the opening landed and outside a text field${late}`
  ).toBeVisible();
  return details;
}
