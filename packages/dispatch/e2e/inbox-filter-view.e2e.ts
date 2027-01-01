import type { Locator, Page } from "@playwright/test";
import { CONTROL } from "../web/src/components/control-names";
import { buildIssuePath } from "../web/src/features/refs/page-routes";
import { createAsk, createComment, createIssue, createProject } from "./api";
import { control, controlRow, openDisplayMenu, openFilterPanel, optionsSheet } from "./filters";
import { asSession } from "./inbox-threads";
import { seedEveryField } from "./inbox-view";
import { pickInboxField } from "./table-controls";
import { expect, test } from "./test";
import { asUser } from "./users";

const INBOX_FIELDS = [
  "Filter by priority",
  "Filter by urgency",
  "Filter by type",
  "Filter by project",
  "Filter by assignee",
];

const THREADS_FIELDS = ["Filter by state", "Filter by urgency", "Filter by type"];

function rowNames(box: Locator): Promise<(string | null)[]> {
  return box
    .locator("[data-field-row][data-field]")
    .evaluateAll((rows) => rows.map((row) => row.getAttribute("aria-label")));
}

async function shut(page: Page, open: Locator): Promise<void> {
  await page.keyboard.press("Escape");
  await expect(open).toHaveCount(0);
}

// SLOW(>=2s): eleven seeded rows, the Inbox read at two widths and reloaded once.
test("the Inbox's Filter and View list their fields as rows at 1440 and 390 px, Filter counts a chosen filter, and the address keeps it until Clear filters", async ({
  page,
}) => {
  await seedEveryField();
  await page.setViewportSize({ height: 900, width: 1440 });
  await page.goto("/?assignee=everyone");
  const main = page.getByTestId("main-content");
  const filter = control(controlRow(main), CONTROL.panelTrigger);
  await expect(filter, "Assignee: everyone counts one").toHaveAccessibleName("Filter · 1");
  const panel = await openFilterPanel(page, main);
  expect(await rowNames(panel), "the Filter panel's rows at 1440 px").toEqual(INBOX_FIELDS);
  await shut(page, panel);

  await pickInboxField(page, "type", /^Question,/, main);
  await expect(filter).toHaveAccessibleName("Filter · 2");
  await expect(page).toHaveURL(/[?&]type=question/);
  await page.reload();
  await expect(filter, "the chosen filter after a reload").toHaveAccessibleName("Filter · 2");
  const kept = await openFilterPanel(page, main);
  await expect(kept.getByRole("button", { exact: true, name: "Filter by type" })).toHaveText(
    "TypeQuestion"
  );
  await shut(page, kept);
  await controlRow(main).getByRole("button", { exact: true, name: "Clear filters" }).click();
  await expect(filter).toHaveAccessibleName("Filter");
  await expect(page).not.toHaveURL(/[?&]type=/);

  const view = await openDisplayMenu(page, "View", main);
  expect(await rowNames(view), "the View menu's rows at 1440 px").toEqual([
    "Sort by",
    "Group by",
    "Thread order",
  ]);
  await shut(page, view);

  await page.setViewportSize({ height: 844, width: 390 });
  await page.goto("/?assignee=everyone&type=question");
  const options = page.getByRole("button", { exact: true, name: "Inbox options" });
  await expect(options).toHaveAccessibleDescription("2 active filters");
  await options.click();
  const sheet = optionsSheet(page);
  const group = (name: string) => sheet.getByRole("group", { exact: true, name });
  expect(await rowNames(group("Filter")), "the sheet's Filter rows at 390 px").toEqual(
    INBOX_FIELDS
  );
  await expect(group("Filter").getByRole("button", { name: "Filter by type" })).toHaveText(
    "TypeQuestion"
  );
  expect(await rowNames(group("List")), "the sheet's List rows at 390 px").toEqual([
    "Sort by",
    "Group by",
  ]);
  expect(await rowNames(group("Threads")), "the sheet's Threads rows at 390 px").toEqual([
    "Thread order",
  ]);
});

// SLOW(>=2s): one issue with two threads, its Threads tab read at two widths and reloaded once.
test("the Threads tab's Filter and View list their fields as rows at 1440 and 390 px, Filter counts a chosen filter, and the address keeps it until Clear filters", async ({
  page,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: "Mirror catch-up after a restart" });
  await createComment(issue.key, { body: "The mirror's clock setting needs a better name." });
  await createAsk(issue.key, { question: "Ship the retry budget change today?" }, asSession());
  const address = `${buildIssuePath({ key: issue.key, kind: "threads" })}?threads=1`;
  await page.setViewportSize({ height: 900, width: 1440 });
  await page.goto(address);
  const head = page.locator("[data-issue-threads-head]").first();
  await expect(page.locator("[data-inbox-row]")).toHaveCount(2);
  const filter = control(controlRow(head), CONTROL.panelTrigger);
  await expect(filter).toHaveAccessibleName("Filter");
  const panel = await openFilterPanel(page, head);
  expect(await rowNames(panel), "the Filter panel's rows at 1440 px").toEqual(THREADS_FIELDS);
  await shut(page, panel);

  await pickInboxField(page, "type", /^Question,/, head);
  await expect(filter).toHaveAccessibleName("Filter · 1");
  await expect(page.locator("[data-inbox-row]")).toHaveCount(1);
  await expect(page).toHaveURL(/[?&]type=question/);
  await page.reload();
  await expect(filter, "the chosen filter after a reload").toHaveAccessibleName("Filter · 1");
  await controlRow(head).getByRole("button", { exact: true, name: "Clear filters" }).click();
  await expect(filter).toHaveAccessibleName("Filter");
  await expect(page).not.toHaveURL(/[?&]type=/);
  await expect(page.locator("[data-inbox-row]")).toHaveCount(2);

  const view = await openDisplayMenu(page, "View", head);
  expect(await rowNames(view), "the View menu's rows at 1440 px").toEqual([
    "Sort by",
    "Thread order",
  ]);
  await shut(page, view);

  await page.setViewportSize({ height: 844, width: 390 });
  await page.goto(address);
  await expect(page.locator("[data-inbox-row]")).toHaveCount(2);
  const narrow = await openFilterPanel(page, head);
  expect(await rowNames(narrow), "the Filter panel's rows at 390 px").toEqual(THREADS_FIELDS);
  const sections = narrow.getByRole("group", { exact: true, name: "Threads section" });
  await expect(sections).toBeVisible();
  const [box, inner] = await Promise.all([narrow.boundingBox(), sections.boundingBox()]);
  if (box === null || inner === null)
    throw new Error("the Filter panel or its switch is not drawn");
  expect(
    { left: inner.x >= box.x, right: inner.x + inner.width <= box.x + box.width },
    `the section switch ${Math.round(inner.x)} to ${Math.round(inner.x + inner.width)} px in the panel ${Math.round(box.x)} to ${Math.round(box.x + box.width)} px`
  ).toEqual({ left: true, right: true });
});

// SLOW(>=2s): a row of each kind seeded, and the Inbox read once in a window that takes a finger.
test("by touch, a tap just above a field's search box goes to the box, and the field stays open", async ({
  browser,
}) => {
  await seedEveryField();
  const alice = await asUser(browser, "alice", {
    hasTouch: true,
    viewport: { height: 844, width: 390 },
  });
  try {
    const page = await alice.newPage();
    await page.goto("/?assignee=everyone");
    const panel = await openFilterPanel(page);
    const field = panel.getByRole("button", { exact: true, name: "Filter by project" });
    await field.press("Enter");
    const search = panel.getByRole("combobox");
    await expect(search).toBeFocused();
    await search.blur();
    const box = await search.boundingBox();
    if (box === null) throw new Error("the field's search box is not drawn");
    await page.touchscreen.tap(box.x + box.width / 2, box.y - 2);
    await expect(field).toHaveAttribute("aria-expanded", "true");
    await expect(search).toBeFocused();
  } finally {
    await alice.close();
  }
});
