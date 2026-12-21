import { readFileSync } from "node:fs";
import { CONTROL } from "../web/src/components/control-names";
import { designFindings } from "./design-audits";
import { control, displayTrigger, openDisplayMenu, rowControls } from "./filters";
import { openFilterFields, pressDone, showPhoneOptions } from "./inbox-filter";
import { openField, seedEveryField } from "./inbox-view";
import { expect, type Locator, type Page, test } from "./test";
import { readInboxPanels, readInboxViewSections } from "./tools/inbox-panels-census";

const census = JSON.parse(
  readFileSync(new URL("./fixtures/inbox-panels-census.json", import.meta.url), "utf8")
) as { readonly view: unknown };

const windows = [
  { width: 1440, height: 900 },
  { width: 1024, height: 768 },
  { width: 390, height: 844 },
];
// The approved grid is 284 px including the field's insets; the frame adds its own.
const fieldWidth = 284;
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
    if (process.env.INBOX_PANELS_WIDE_FILTER === "1") {
      await page.addStyleTag({
        content: '[role="dialog"][aria-label="Filter"] { width: calc(100vw - 16px) !important }',
      });
    }
    const triggers = filter.getByRole("button", { name: /^Filter by / });
    await expect(triggers).toHaveCount(5);
    // The pointer mode is fixed by this browser project, not by the panel's load.
    const coarse = await page.evaluate(() => matchMedia("(pointer: coarse)").matches);
    const height = coarse ? 36 : 28;
    for (const field of fields) {
      await expect(
        filter.getByRole("button", { name: `Filter by ${field}`, exact: true })
      ).toBeVisible();
    }
    // The visible field triggers share one frame and their fixed tracks.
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
    expect
      .soft(frame.width, `${viewport.width}px Filter width`)
      .toBeLessThanOrEqual(Math.max(...boxes.map((box) => box.width)) + frame.inset + 1);
    // The controls fill the frame, so comparing the frame with those boxes alone would also
    // pass if an oversized frame stretched every control.
    expect
      .soft(frame.width, `${viewport.width}px Filter exceeds its design grid`)
      .toBeLessThanOrEqual(fieldWidth + frame.inset + 1);
    for (const box of boxes)
      expect.soft(box.height, `${viewport.width}px: ${box.label}`).toBe(height);
    for (const field of fields) {
      const list = await openField(page, field);
      await expect(list.getByRole("option").first()).toBeVisible();
      const heights = await list
        .getByRole("option")
        .evaluateAll((options) => options.map((option) => option.getBoundingClientRect().height));
      expect
        .soft([...new Set(heights)], `${viewport.width}px: ${field} choice heights`)
        .toEqual([height]);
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
    await expect(view.getByRole("group"), `${viewport.width}px View groups`).toHaveCount(2);
    await expect(view.getByRole("button"), `${viewport.width}px View fields`).toHaveCount(3);
    await expect(view.getByRole("link"), `${viewport.width}px View navigation`).toHaveCount(0);
    await expect(
      view.getByRole("radio"),
      `${viewport.width}px View choices outside fields`
    ).toHaveCount(0);
    const list = view.getByRole("group", { name: "List", exact: true });
    const threads = view.getByRole("group", { name: "Threads", exact: true });
    await expect(list.getByRole("button", { exact: true, name: "Sort by" })).toBeVisible();
    await expect(list.getByRole("button", { exact: true, name: "Group by" })).toBeVisible();
    await expect(threads.getByRole("button", { exact: true, name: "Thread order" })).toBeVisible();
    expect(await readInboxViewSections(view), `${viewport.width}px View choices`).toEqual(
      census.view
    );
  }
});

// SLOW(>=2s): the route changes on setting and clearing each filter in a live Inbox.
test("the applied filters show as a count on Filter, not as chips @phone", async ({ page }) => {
  await seedEveryField();
  await page.goto("/?priority=P1&type=question");
  await showPhoneOptions(page);
  const head = rowControls(page);
  const trigger = control(head, CONTROL.panelTrigger);
  await expect(trigger).toHaveAccessibleName(/Filter.*2/);
  if (process.env.INBOX_PANELS_RESTORE_CHIP === "1") {
    await trigger.evaluate((element, chipControl) => {
      const chip = document.createElement("button");
      chip.type = "button";
      chip.dataset.control = chipControl;
      chip.textContent = "Remove Priority: P1 filter";
      element.after(chip);
    }, CONTROL.chip);
  }
  await expect.soft(control(head, CONTROL.chip)).toHaveCount(0, { timeout: 1500 });
  const filter = await openFilterFields(page);
  await expect(control(filter, CONTROL.chip)).toHaveCount(0);
  await expect(filter.getByRole("button", { name: "Clear filters", exact: true })).toBeVisible();
  await filter.getByRole("button", { name: "Clear filters", exact: true }).click();
  await expect(trigger).toHaveAccessibleName("Filter");
});

// SLOW(>=2s): opens both panels at all the design widths.
test("the panels pass the design audits @phone", async ({ page }, testInfo) => {
  await seedEveryField();
  for (const viewport of testInfo.project.name === "iphone" ? windows.slice(-1) : windows) {
    await atWindow(page, viewport);
    const filterPanel = await openFilterFields(page);
    await expect(filterPanel.getByRole("button", { name: "Filter by priority" })).toBeVisible();
    const filter = '[role="dialog"][aria-label="Filter"]';
    for (const audit of ["controls", "spacing", "type", "overflow"] as const) {
      expect
        .soft(await designFindings(page, filter, audit), `${viewport.width}px Filter ${audit}`)
        .toEqual([]);
    }
    await close(page, filterPanel);
    await showPhoneOptions(page);
    const viewPanel = await openDisplayMenu(page);
    await expect(viewPanel.getByRole("button", { name: "Sort by", exact: true })).toBeVisible();
    const view = '[role="dialog"][aria-label="View"]';
    for (const audit of ["controls", "spacing", "type", "overflow"] as const) {
      expect
        .soft(await designFindings(page, view, audit), `${viewport.width}px View ${audit}`)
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
  if (process.env.INBOX_PANELS_DROP_URGENCY === "1") {
    await page.addStyleTag({
      content: 'button[aria-label="Filter by urgency"] { display: none !important }',
    });
  }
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

// SLOW(>=2s): uses a fresh page to open both panels by keyboard before their code has loaded.
test("the first keyboard open focuses Filter and View, and Escape closes one level @phone", async ({
  page,
}) => {
  await seedEveryField();
  await page.goto("/");
  await expect(page.locator("[data-inbox-row]").first()).toBeVisible();
  await showPhoneOptions(page);
  const filterTrigger = control(rowControls(page), CONTROL.panelTrigger);
  await filterTrigger.focus();
  await page.keyboard.press("Enter");
  const filter = page.getByRole("dialog", { name: "Filter", exact: true });
  const priority = filter.getByRole("button", { name: "Filter by priority" });
  await expect(priority).toBeFocused();
  await page.keyboard.press("ArrowRight");
  const priorityChoices = filter.getByRole("listbox", { name: "Priority options" });
  await expect(priorityChoices).toBeFocused();
  await close(page, priorityChoices);
  await expect(priority).toBeFocused();
  await expect(filter).toBeVisible();
  await close(page, filter);
  await expect(filterTrigger).toBeFocused();

  const viewTrigger = await displayTrigger(page);
  await viewTrigger.focus();
  await page.keyboard.press("Enter");
  const view = page.getByRole("dialog", { name: "View", exact: true });
  const sort = view.getByRole("button", { name: "Sort by", exact: true });
  await expect(sort).toBeFocused();
  await page.keyboard.press("ArrowRight");
  const newest = view.getByRole("radio", { name: "Newest first", exact: true });
  await expect(newest).toBeFocused();
  await page.keyboard.press("ArrowDown");
  await expect(view.getByRole("radio", { name: "Priority", exact: true })).toBeFocused();
  await expect(newest).toBeChecked();
  await close(page, view.getByRole("group", { name: "Sort by", exact: true }));
  await expect(sort).toBeFocused();
  await close(page, view);
  await expect(viewTrigger).toBeFocused();
});
