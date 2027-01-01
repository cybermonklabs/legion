import {
  type Browser,
  expect,
  type Locator,
  type Page,
  type TestInfo,
  test,
} from "@playwright/test";

import {
  CONTROL_LABELS,
  PRESET_NAMES,
  type Preset,
} from "../web/src/features/issue-page/page-words";
import { withIssuePage } from "./issue-page-option";
import { resetDatabase } from "./reset";
import { asUser } from "./users";

const DESKTOP = { height: 900, width: 1440 } as const;

export function viewportAt(width: number): { height: number; width: number } {
  return { height: width >= 768 ? 900 : 844, width };
}

const phasedRows = new WeakSet<TestInfo>();

export async function phase<T>(
  browser: Browser,
  seed: () => Promise<T>,
  body: (page: Page, seeded: T) => Promise<void>
): Promise<void> {
  const row = test.info();
  if (phasedRows.has(row)) {
    await resetDatabase();
  }
  phasedRows.add(row);
  const seeded = await seed();
  const context = await asUser(browser, "alice");
  try {
    await withIssuePage(context, "alice");
    const page = await context.newPage();
    await page.setViewportSize(DESKTOP);
    await body(page, seeded);
  } finally {
    await context.close();
  }
}

export async function gotoIssue(page: Page, path: string): Promise<void> {
  await page.goto(path);
  await expect(issuePage(page), `${path} drew no [data-issue-page]`).toHaveCount(1);
  await issueRead(page, path);
}

export async function issueRead(page: Page, path = page.url()): Promise<void> {
  await expect(
    page
      .getByTestId("issue-column")
      .or(issuePage(page).getByRole("heading", { level: 1 }))
      .first(),
    `${path} is still loading its issue`
  ).toBeVisible();
}

export function issuePage(page: Page): Locator {
  return page.locator("[data-issue-page]");
}

export function filterRow(page: Page): Locator {
  return page.locator("[data-filter-row]");
}

export function detailsControl(page: Page): Locator {
  return issuePage(page).getByTestId("issue-details-control");
}

export function presetRow(page: Page): Locator {
  return page.getByTestId("issue-presets");
}

export function presetTabs(page: Page): Locator {
  return presetRow(page).getByRole("tablist", { exact: true, name: CONTROL_LABELS.presets });
}

export function presetTabList(page: Page): Locator {
  return presetTabs(page).getByRole("tab");
}

export function presetTab(page: Page, preset: Preset): Locator {
  return presetTabs(page).getByRole("tab", {
    name: new RegExp(`^${PRESET_NAMES[preset]}( \\d+)?$`),
  });
}

export async function presetCount(page: Page, preset: Preset): Promise<number | undefined> {
  const name = (await presetTab(page, preset).getAttribute("aria-label")) ?? "";
  const count = name.slice(PRESET_NAMES[preset].length).trim();
  return count === "" ? undefined : Number(count);
}

export function presetChooser(page: Page): Locator {
  return presetRow(page).getByRole("combobox", { exact: true, name: CONTROL_LABELS.presets });
}

export function presetMenu(page: Page): Locator {
  return page.getByRole("listbox", { exact: true, name: CONTROL_LABELS.presets });
}

export function openMenu(page: Page): Locator {
  return page.getByRole("menu").or(presetMenu(page));
}

export function presetMenuItem(page: Page, preset: Preset): Locator {
  return presetMenu(page).getByRole("option", {
    name: new RegExp(`^${PRESET_NAMES[preset]}( \\d+)?$`),
  });
}

export async function openPreset(page: Page, preset: Preset): Promise<void> {
  if (await presetChooser(page).isVisible()) {
    await presetChooser(page).click();
    await presetMenuItem(page, preset).click();
    return;
  }
  await presetTab(page, preset).click();
}

export function iconRail(page: Page): Locator {
  return page.getByTestId("icon-rail");
}

export function marginShell(page: Page): Locator {
  return page.getByTestId("desktop-margin-shell");
}

export function marginResizeHandle(page: Page): Locator {
  return page.getByLabel("Resize margin");
}

export function detailsClose(page: Page): Locator {
  return marginShell(page)
    .getByTestId("details-close")
    .and(page.getByRole("button", { exact: true, name: CONTROL_LABELS.close }));
}

export async function openDetails(page: Page): Promise<void> {
  if (await marginShell(page).isVisible()) return;
  await page.keyboard.press("Shift+M");
  await expect(marginShell(page), "Shift+M did not open Details").toBeVisible();
}

export async function closeDetails(page: Page): Promise<void> {
  if (!(await marginShell(page).isVisible())) return;
  await expect(detailsClose(page), "Details draws no Close").toHaveCount(1);
  await detailsClose(page).click();
  await expect(marginShell(page), "Details did not close from its Close").toBeHidden();
  await page.evaluate(() => {
    const { promise, resolve } = Promise.withResolvers<void>();
    requestAnimationFrame(() => requestAnimationFrame(() => resolve()));
    return promise;
  });
  expect(
    await marginShell(page).evaluate((drawer) => drawer.contains(document.activeElement)),
    "closing Details left the focus inside it"
  ).toBe(false);
}

export function contentsPane(page: Page): Locator {
  return page.getByTestId("issue-contents");
}

export function outlineControl(page: Page): Locator {
  return page.getByRole("button", { exact: true, name: CONTROL_LABELS.outline });
}

export function outlineSheet(page: Page): Locator {
  return page.getByTestId("issue-outline-sheet");
}
