import { CONTROL } from "../web/src/components/control-names";
import { designFindings } from "./design-audits";
import { control, openDisplayMenu, rowControls } from "./filters";
import census from "./fixtures/inbox-panels-census.json";
import { openFilterFields, pressDone, showPhoneOptions } from "./inbox-filter";
import { openField, seedEveryField } from "./inbox-view";
import { expect, type Locator, type Page, test } from "./test";
import { readInboxPanels } from "./tools/inbox-panels-census";

const windows = [
  { width: 1440, height: 900 },
  { width: 1024, height: 768 },
  { width: 390, height: 844 },
];
const fields = ["priority", "urgency", "type", "project", "assignee"];

async function close(page: Page, panel: Locator): Promise<void> {
  await page.keyboard.press("Escape");
  await expect(panel).toHaveCount(0);
}

async function atWindow(page: Page, viewport: (typeof windows)[number]): Promise<void> {
  await page.setViewportSize(viewport);
  await page.goto("/");
  await expect(page.locator("[data-inbox-row]").first()).toBeVisible();
}

// SLOW(>=2s): opens both panels at three window widths against the seeded server.
test("c-panels: Filter fits its fields and View holds only order and grouping @phone", async ({
  page,
}, testInfo) => {
  await seedEveryField();
  for (const viewport of testInfo.project.name === "iphone" ? windows.slice(-1) : windows) {
    await atWindow(page, viewport);
    const filter = await openFilterFields(page);
    const triggers = filter.getByRole("button", { name: /^Filter by / });
    await expect(triggers).toHaveCount(5);
    const coarse = await page.evaluate(() => matchMedia("(pointer: coarse)").matches);
    const height = coarse ? 36 : 28;
    const boxes = await triggers.evaluateAll((elements) =>
      elements.map((element) => {
        const { width, height } = element.getBoundingClientRect();
        return { height, label: element.getAttribute("aria-label"), width };
      })
    );
    const frame = await filter.evaluate((element) => {
      const style = getComputedStyle(element);
      const inset = [
        style.paddingInlineStart,
        style.paddingInlineEnd,
        style.borderLeftWidth,
        style.borderRightWidth,
      ];
      return {
        inset: inset.reduce((sum, part) => sum + Number.parseFloat(part), 0),
        width: element.getBoundingClientRect().width,
      };
    });
    expect.soft(frame.width, `${viewport.width}px Filter width`).toBeLessThanOrEqual(
      Math.max(...boxes.map((box) => box.width)) + frame.inset + 1
    );
    for (const box of boxes) expect.soft(box.height, `${viewport.width}px: ${box.label}`).toBe(height);
    for (const field of fields) {
      const list = await openField(page, field);
      await expect(list.getByRole("option").first()).toBeVisible();
      const heights = await list
        .getByRole("option")
        .evaluateAll((options) => options.map((option) => option.getBoundingClientRect().height));
      expect.soft([...new Set(heights)], `${viewport.width}px: ${field} choice heights`).toEqual([height]);
      await close(page, list);
    }
    await close(page, filter);
    await showPhoneOptions(page);
    const view = await openDisplayMenu(page);
    await expect
      .soft(view.getByRole("group", { name: "List", exact: true }))
      .toBeVisible({ timeout: 1500 });
    await expect
      .soft(view.getByRole("group", { name: "Threads", exact: true }))
      .toBeVisible({ timeout: 1500 });
    await expect(view.getByRole("group", { name: "Show", exact: true })).toHaveCount(0);
    await expect(view.getByText("Dismissed", { exact: true })).toHaveCount(0);
  }
});

// SLOW(>=2s): the route changes on setting and clearing each filter in a live Inbox.
test("the applied filters show as a count on Filter, not as chips @phone", async ({ page }) => {
  await seedEveryField();
  await page.goto("/?priority=P1&type=question");
  await showPhoneOptions(page);
  const head = rowControls(page);
  await expect.soft(control(head, CONTROL.chip)).toHaveCount(0, { timeout: 1500 });
  await expect(control(head, CONTROL.panelTrigger)).toHaveAccessibleName(/Filter.*2/);
  const filter = await openFilterFields(page);
  await expect(filter.getByRole("button", { name: "Clear filters", exact: true })).toBeVisible();
  await filter.getByRole("button", { name: "Clear filters", exact: true }).click();
  await expect(control(head, CONTROL.panelTrigger)).toHaveAccessibleName("Filter");
});

// SLOW(>=2s): opens the real Filter and its field options at all the design widths.
test("the panels pass the design audits @phone", async ({ page }, testInfo) => {
  await seedEveryField();
  for (const viewport of testInfo.project.name === "iphone" ? windows.slice(-1) : windows) {
    await atWindow(page, viewport);
    await openFilterFields(page);
    const filter = '[role="dialog"][aria-label="Filter"]';
    for (const audit of ["controls", "spacing", "type", "overflow"] as const) {
      expect
        .soft(await designFindings(page, filter, audit), `${viewport.width}px Filter ${audit}`)
        .toEqual([]);
    }
  }
});

// SLOW(>=2s): opens each field in Inbox and Done, and each group in View, on the real server.
test("c-nothing-lost: the base's Filter and View choices remain reachable @phone", async ({
  page,
}) => {
  await seedEveryField();
  await page.goto("/");
  await expect(page.locator("[data-inbox-row]").first()).toBeVisible();
  expect(await readInboxPanels(page)).toEqual(census);
});

test("Done stays reachable from the head, not from View @phone", async ({ page }) => {
  await seedEveryField();
  await page.goto("/");
  await pressDone(page, "done");
  await expect(page).toHaveURL(/[?&]show=done/);
  const filter = await openFilterFields(page);
  await expect(filter.getByRole("button", { name: "Filter by answered by" })).toBeVisible();
  await close(page, filter);
  await pressDone(page, "inbox");
  await expect(page).not.toHaveURL(/[?&]show=done/);
});
