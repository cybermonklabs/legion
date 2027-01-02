/** @stack real the server narrows the search bar's hits by the project, status, author and day
 *  the reader picks in the shared Filter panel */
import type { Locator, Page, TestInfo } from "@playwright/test";
import { CONTROL } from "../web/src/components/control-names";
import { createIssue, createProject, patchIssue } from "./api";
import { control, controlRow } from "./filters";
import { modKey } from "./keyboard-palette";
import { searchable } from "./search";
import { isPhoneProject } from "./table-controls";
import { expect, test } from "./test";

const ALL = [
  "CORE-1: Harbour rollout",
  "CORE-2: Harbour lights",
  "CORE-3: Harbour pilot",
  "OPS-1: Harbour crane",
];

async function seedHarbour(): Promise<void> {
  await createProject({ key: "CORE", name: "Core" });
  await createProject({ key: "OPS", name: "Ops" }, { login: "bob" });
  const rollout = await createIssue({ project: "CORE", title: "Harbour rollout" });
  const lights = await createIssue({ project: "CORE", title: "Harbour lights" });
  await patchIssue(lights.key, { status: "in_progress" });
  const pilot = await createIssue({ project: "CORE", title: "Harbour pilot" }, { login: "bob" });
  const crane = await createIssue({ project: "OPS", title: "Harbour crane" }, { login: "bob" });
  await patchIssue(crane.key, { status: "in_progress" });
  for (const key of [rollout.key, lights.key, pilot.key, crane.key]) {
    await searchable("harbour", "issue", key);
  }
}

function hits(bar: Locator): () => Promise<string[]> {
  return () =>
    bar
      .locator('#search-results [id^="search-group-issue:"]')
      .evaluateAll((heads) => heads.map((head) => head.getAttribute("aria-label") ?? "").sort());
}

async function tomorrow(page: Page): Promise<{ readonly iso: string; readonly typed: string }> {
  return page.evaluate(() => {
    const day = new Date();
    day.setDate(day.getDate() + 1);
    const pad = (value: number) => String(value).padStart(2, "0");
    const [year, month, date] = [
      String(day.getFullYear()),
      pad(day.getMonth() + 1),
      pad(day.getDate()),
    ];
    return { iso: `${year}-${month}-${date}`, typed: `${month}${date}${year}` };
  });
}

const SETS_THE_DAY = {
  desktop: "tomorrow typed as digits into the date box's fields",
  touch:
    "tomorrow picked in the day chooser that Space opens: a touch-only date box has no fields to type in",
} as const;

async function openSearchFilter(page: Page, testInfo: TestInfo) {
  if (!isPhoneProject(testInfo)) await page.setViewportSize({ height: 900, width: 1440 });
  await page.goto("/");
  await expect(page.getByRole("heading", { level: 1, name: "Inbox" })).toBeVisible();
  await page.locator("body").focus();
  await page.keyboard.press(`${await modKey(page)}+k`);
  const bar = page.getByRole("dialog", { name: "Search" });
  await expect(bar.getByRole("combobox", { name: "Search" })).toBeFocused();
  return { bar, trigger: control(controlRow(bar), CONTROL.panelTrigger) };
}

// SLOW(>=2s): two projects and four issues made searchable, and every row of the panel picked.
test("the keyboard alone opens the search bar's Filter, picks in each row (on a touch screen the day in the day chooser, driven from the keyboard, not by a finger), clears and leaves with the focus on Filter, at 1440 and 390 @phone", async ({
  page,
}, testInfo) => {
  await seedHarbour();
  const { bar, trigger } = await openSearchFilter(page, testInfo);
  await page.keyboard.type("harbour");
  await expect.poll(hits(bar), { message: "the words' hits" }).toEqual(ALL);

  await page.keyboard.press("Tab");
  await expect(trigger, "Tab from the search box").toBeFocused();
  await page.keyboard.press("Enter");
  const panel = page.getByRole("dialog", { name: "Filter" });
  await expect(panel, "Enter on Filter opened no panel").toBeVisible();
  const row = (field: string) =>
    panel.getByRole("button", { exact: true, name: `Filter by ${field}` });
  await expect(row("project"), "the panel opened off its first row").toBeFocused();

  await page.keyboard.press("ArrowDown");
  await expect(row("status")).toBeFocused();
  await page.keyboard.press("Enter");
  await expect(panel.getByRole("combobox", { name: "Search statuses" })).toBeFocused();
  await page.keyboard.type("prog");
  await page.keyboard.press("Enter");
  await expect(row("status"), "a pick in the one-value Status list").toBeFocused();
  await expect(row("status")).toContainText("In progress");
  await expect(trigger).toHaveAccessibleName("Filter · 1");
  await expect
    .poll(hits(bar), { message: "the Status row" })
    .toEqual(["CORE-2: Harbour lights", "OPS-1: Harbour crane"]);

  await page.keyboard.press("ArrowUp");
  await expect(row("project")).toBeFocused();
  await page.keyboard.press("Enter");
  await page.keyboard.type("op");
  await page.keyboard.press("Enter");
  await expect(row("project")).toContainText("OPS");
  await page.keyboard.press("Escape");
  await expect(row("project"), "Escape in the Project list").toBeFocused();
  await expect(trigger).toHaveAccessibleName("Filter · 2");
  await expect.poll(hits(bar), { message: "the Project row" }).toEqual(["OPS-1: Harbour crane"]);

  await page.keyboard.press("ArrowDown");
  await page.keyboard.press("ArrowDown");
  await expect(row("author")).toBeFocused();
  await page.keyboard.press("Enter");
  await page.keyboard.type("dora");
  await expect(panel.getByRole("option", { exact: true, name: "Use dora" })).toBeVisible();
  await page.keyboard.press("Enter");
  await expect(row("author"), "a pick of the typed author").toBeFocused();
  await expect(row("author")).toContainText("dora");
  await expect(trigger).toHaveAccessibleName("Filter · 3");
  await expect.poll(hits(bar), { message: "the typed author" }).toEqual([]);
  await page.keyboard.press("Enter");
  const clearAuthor = panel.getByRole("button", { exact: true, name: "Clear author" });
  await page.keyboard.press("Tab");
  await expect(clearAuthor, "Tab from the Author list's search box").toBeFocused();
  await page.keyboard.press("Enter");
  await expect(row("author")).toContainText("Any");
  await page.keyboard.press("Escape");
  await expect(row("author"), "Escape after Clear author").toBeFocused();
  await expect(trigger).toHaveAccessibleName("Filter · 2");
  await expect.poll(hits(bar), { message: "the author cleared" }).toEqual(["OPS-1: Harbour crane"]);

  await page.keyboard.press("ArrowDown");
  await expect(row("updated since")).toBeFocused();
  await page.keyboard.press("Enter");
  const date = panel.getByLabel("Updated since", { exact: true });
  await expect(date).toBeFocused();
  const day = await tomorrow(page);
  const touch = testInfo.project.use.hasTouch === true;
  const sets = SETS_THE_DAY[touch ? "touch" : "desktop"];
  if (touch) {
    await page.keyboard.press("Space");
    await expect
      .poll(() => date.evaluate((box) => box.matches(":open")), { message: sets })
      .toBe(true);
    await page.keyboard.press("ArrowRight");
    await page.keyboard.press("Enter");
  } else {
    await page.keyboard.type(day.typed);
  }
  await expect(date, sets).toHaveValue(day.iso);
  await expect(date, "the day set, the focus stays in the date box").toBeFocused();
  await page.keyboard.press("Enter");
  await expect(row("updated since"), "Enter in the date box").toBeFocused();
  await expect(row("updated since")).not.toContainText("Any");
  await expect(trigger).toHaveAccessibleName("Filter · 3");
  await expect.poll(hits(bar), { message: "the Updated since row" }).toEqual([]);

  await page.keyboard.press("End");
  const clearAll = panel.getByRole("button", { exact: true, name: "Clear filters" });
  await expect(clearAll).toBeFocused();
  await page.keyboard.press("Enter");
  await expect(trigger).toHaveAccessibleName("Filter");
  await expect(row("project"), "Clear filters").toBeFocused();
  await expect(row("updated since"), "Clear filters reset the day").toContainText("Any");
  await expect.poll(hits(bar), { message: "the filters cleared" }).toEqual(ALL);
  await page.keyboard.press("Escape");
  await expect(panel).toHaveCount(0);
  await expect(trigger, "Escape out of the Filter panel").toBeFocused();
  await expect(bar).toBeVisible();
});

test("Shift+Tab out of the Project list's search box closes the list onto its row, and Escape then closes Filter onto its button, at 1440 and 390 @phone", async ({
  page,
}, testInfo) => {
  await createProject({ key: "CORE", name: "Core" });
  const { bar, trigger } = await openSearchFilter(page, testInfo);
  await page.keyboard.press("Tab");
  await expect(trigger, "Tab from the search box").toBeFocused();
  await page.keyboard.press("Enter");
  const panel = page.getByRole("dialog", { name: "Filter" });
  const project = panel.getByRole("button", { exact: true, name: "Filter by project" });
  await expect(project, "the panel opened off its first row").toBeFocused();
  await page.keyboard.press("Enter");
  await expect(panel.getByRole("combobox", { name: "Search projects" })).toBeFocused();
  await page.keyboard.press("Shift+Tab");
  await expect(project, "Shift+Tab out of the Project list").toBeFocused();
  await expect(project, "Shift+Tab left the Project list open").toHaveAttribute(
    "aria-expanded",
    "false"
  );
  await page.keyboard.press("Escape");
  await expect(panel, "Escape after Shift+Tab").toHaveCount(0);
  await expect(trigger, "Escape out of the Filter panel").toBeFocused();
  await expect(bar).toBeVisible();
});
