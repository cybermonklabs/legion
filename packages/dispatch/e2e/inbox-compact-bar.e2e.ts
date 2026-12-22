/** @stack real The phone controls narrow and mark the signed-in reader's seeded Inbox. */

import { inboxList, inboxRow } from "./inbox-pane";
import { heightOf, seedPhoneBar, topOf } from "./table-controls";
import { expect, type Locator, test } from "./test";
import { assertPageFits } from "./unclipped";

const BAR_HEIGHT = 44;
const UNFILTERED = "/?group=none";

function button(within: Locator, name: string): Locator {
  return within.getByRole("button", { exact: true, name });
}

// Keep the compact visible face and the larger target separate: measuring only the
// button's box would let a 36px face with no usable touch margin pass.
test("phone Inbox Options has a 36px face and a full touch target @phone @phone-only", async ({
  page,
}) => {
  const scene = await seedPhoneBar(1);
  await page.goto(UNFILTERED);
  const rows = inboxList(page).getByRole("listitem");
  await expect(rows, "fixture: one question and one unread reply thread").toHaveCount(2);
  await expect(inboxRow(page, scene.id)).toContainText(scene.question);

  const options = page.getByRole("button", { exact: true, name: "Inbox options" });
  await expect(options).toBeVisible();
  const face = await options.boundingBox();
  expect(face, "Inbox Options must use the shared phone button face").toMatchObject({
    height: 36,
    width: 36,
  });
  const missed = await options.evaluate((node) => {
    const box = node.getBoundingClientRect();
    const centerX = box.left + box.width / 2;
    const centerY = box.top + box.height / 2;
    // Sample just inside the 44px square, beyond the visible face, and at its center.
    return [-21, 0, 21].flatMap((dx) =>
      [-21, 0, 21].flatMap((dy) =>
        node.contains(document.elementFromPoint(centerX + dx, centerY + dy)) ? [] : [{ dx, dy }]
      )
    );
  });
  expect(missed, "Inbox Options must receive touch across its 44px target").toEqual([]);

  await page.getByRole("button", { exact: true, name: "Inbox search" }).focus();
  await page.keyboard.press("Tab");
  await expect(options).toBeFocused();
  const outline = await options.evaluate((node) => {
    const style = getComputedStyle(node);
    return [style.outlineStyle, style.outlineWidth, style.outlineOffset];
  });
  expect(outline, "Inbox Options must draw the shared keyboard focus outline").toEqual([
    "solid",
    "2px",
    "2px",
  ]);
});

test("phone Inbox keeps one line above the first row through search, Options, and selection @phone @phone-only", async ({
  page,
}) => {
  const scene = await seedPhoneBar(1);
  await page.goto(UNFILTERED);
  const rows = inboxList(page).getByRole("listitem");
  await expect(rows, "fixture: one question and one unread reply thread").toHaveCount(2);
  const first = rows.first();
  const question = inboxRow(page, scene.id);
  await expect(first).toBeInViewport();
  await expect(question).toContainText(scene.question);

  const options = page.getByRole("button", { exact: true, name: "Inbox options" });
  const bar = page.locator("header").filter({ has: options });
  const search = button(bar, "Inbox search");
  const panel = page.getByRole("dialog", { name: "Inbox options" });
  const names = ["Open navigation", "Inbox search", "Inbox options", "New message"];
  const buttons = bar.getByRole("button");
  await expect(buttons).toHaveCount(names.length);
  for (const [index, name] of names.entries()) {
    const control = buttons.nth(index);
    await expect(control).toHaveAccessibleName(name);
    if (name === "New message") {
      await expect(control).not.toHaveCSS("background-color", "rgba(0, 0, 0, 0)");
    } else {
      await expect(control).toHaveCSS("background-color", "rgba(0, 0, 0, 0)");
    }
  }

  const barTop = await topOf(bar);
  const firstTop = await topOf(first);
  expect(firstTop, "the first Inbox row starts within 56px of the top").toBeLessThanOrEqual(56);
  expect(firstTop, "the first Inbox row starts below the bar").toBeGreaterThanOrEqual(
    barTop + BAR_HEIGHT - 1
  );
  const sameFootprint = async (strip: Locator, state: string) => {
    await expect(strip, state).toBeVisible();
    expect(await heightOf(strip), `${state}: one 44px line`).toBe(BAR_HEIGHT);
    expect(
      Math.abs((await topOf(strip)) - barTop),
      `${state}: the bar stays in its slot`
    ).toBeLessThanOrEqual(1);
    expect(
      Math.abs((await topOf(first)) - firstTop),
      `${state}: the first row stays put`
    ).toBeLessThanOrEqual(1);
  };
  await sameFootprint(bar, "at rest");
  await assertPageFits(page);

  await search.press("Enter");
  await expect(bar.getByRole("searchbox", { name: "Search asks" })).toBeFocused();
  await sameFootprint(bar, "search open");
  await button(bar, "Close search").press("Enter");
  await expect(search).toBeFocused();

  const inOptions = ["Done", "All", "Filter", "Mark all read", "View"];
  for (const name of inOptions) {
    await expect(page.getByRole("button", { exact: true, name })).toBeHidden();
  }
  await page.keyboard.press("Tab");
  await expect(options).toBeFocused();
  await page.keyboard.press("Enter");
  await expect(panel).toBeVisible();
  for (const name of inOptions) await expect(button(panel, name)).toBeVisible();
  await expect(button(panel, "New message")).toHaveCount(0);
  await sameFootprint(bar, "Options open");
  await page.keyboard.press("Escape");
  await expect(panel).toBeHidden();
  await expect(options).toBeFocused();

  await page.goto(`${UNFILTERED}&priority=P0&urgency=high&type=question`);
  await expect(rows).toHaveCount(1);
  await expect(question).toBeVisible();
  await expect(options).toHaveAttribute("aria-expanded", "false");
  await expect(options).toHaveAccessibleDescription("3 active filters");
  await expect(options.getByText("3", { exact: true })).toBeVisible();
  await sameFootprint(bar, "three filters active");

  const mark = question.getByRole("checkbox");
  await mark.click();
  await expect(mark).toBeChecked();
  const selection = page.getByRole("toolbar", { name: "Selected rows" });
  await expect(selection).toContainText("1 selected");
  await expect(options).toBeHidden();
  await sameFootprint(selection, "one row selected");

  await button(selection, "Clear selection").press("Enter");
  await expect(selection).toBeHidden();
  await expect(mark).not.toBeChecked();
  await expect(options).toHaveAccessibleDescription("3 active filters");
  await sameFootprint(bar, "selection cleared");
});
