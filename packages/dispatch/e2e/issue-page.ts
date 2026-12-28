import {
  type Browser,
  expect,
  type Locator,
  type Page,
  type TestInfo,
  test,
} from "@playwright/test";

import { CONTROL } from "../web/src/components/control-names";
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

const LATE_READS =
  /\/api\/v1\/(issues\/[^/]+\/(asks|comments|messages|decisions|results|coverage)|artifacts\/[^/]+\/blocks)(\?|$)/;
const HELD_AT_MOST_MS = 8_000;
const gates = new WeakMap<Page, { held: number; open: () => void; opened: boolean; opens: Promise<void> }>();

export function answerHeldReads(page: Page): number {
  const gate = gates.get(page);
  if (gate === undefined || gate.opened) return 0;
  gate.open();
  return gate.held;
}

export async function gotoIssue(page: Page, path: string): Promise<void> {
  gates.get(page)?.open();
  const opens = Promise.withResolvers<void>();
  const gate = { held: 0, open: () => {}, opened: false, opens: opens.promise };
  gate.open = () => {
    gate.opened = true;
    opens.resolve();
  };
  gates.set(page, gate);
  setTimeout(gate.open, HELD_AT_MOST_MS);
  await page.unroute(LATE_READS);
  await page.route(LATE_READS, async (route) => {
    if (route.request().method() === "GET" && !gate.opened) {
      gate.held += 1;
      await gate.opens;
    }
    await route.fallback();
  });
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

export function presetRow(page: Page): Locator {
  return page.getByTestId("issue-presets");
}

export function presetToolbar(page: Page): Locator {
  return page.getByRole("toolbar", { exact: true, name: CONTROL_LABELS.presets });
}

export function presetToggles(page: Page): Locator {
  return presetRow(page).locator("button[aria-pressed]");
}

export function presetToggle(page: Page, preset: Preset): Locator {
  return presetRow(page).getByRole("button", { exact: true, name: PRESET_NAMES[preset] });
}

export function presetCount(page: Page, preset: Preset): Locator {
  return presetRow(page).locator(`[data-preset-count="${preset}"]`);
}

export const PRESET_CHOOSER = `button[data-control="${CONTROL.displayMenu}"]`;

export function presetChooser(page: Page): Locator {
  return presetRow(page).locator(PRESET_CHOOSER);
}

export function presetMenu(page: Page): Locator {
  return page.getByRole("dialog", { exact: true, name: CONTROL_LABELS.presets });
}

export function openMenu(page: Page): Locator {
  return page.getByRole("menu").or(presetMenu(page));
}

export function presetMenuItem(page: Page, preset: Preset): Locator {
  return presetMenu(page).getByRole("radio", {
    name: new RegExp(`^${PRESET_NAMES[preset]}( |$)`),
  });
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
