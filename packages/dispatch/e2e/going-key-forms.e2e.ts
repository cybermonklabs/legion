/** @stack real each form of a key is resolved by the server, and the row reads the rows it
 *  answers */
import { CONTROL } from "../web/src/components/control-names";
import { createIssue, createProject } from "./api";
import { control, controlRow } from "./filters";
import { pressOnceTheShellListens } from "./keyboard";
import { searchable } from "./search";
import { setNextIssueNumber } from "./seed";
import { expect, type Page, test } from "./test";
import { asUser } from "./users";

const targetTitle = "Navigation instruments";
const decoyTitle = "Astrolabe 1042 calibration";

async function seedProject(project: string): Promise<string> {
  await createProject({ key: project, name: `${project} work` });
  await setNextIssueNumber(project, 1042);
  const target = await createIssue({ project, title: targetTitle });
  const decoy = await createIssue({ project, title: decoyTitle });
  await searchable("1042", "issue", decoy.key);
  return target.key;
}

async function openSearch(page: Page): Promise<void> {
  await pressOnceTheShellListens(page, "/");
  await expect(page.getByRole("dialog", { name: "Search" })).toBeVisible();
}

// SLOW(>=2s): two seeded projects of two issues each, and four searches of them - one per form
test("every form of an issue key puts that issue first on a page of its project", async ({
  browser,
}) => {
  test.setTimeout(120_000);
  const key = await seedProject("INFRA");
  await seedProject("LINUX");
  const number = key.slice(key.indexOf("-") + 1);
  const context = await asUser(browser, "alice");

  try {
    const page = await context.newPage();
    await page.goto("/projects/INFRA");
    await expect(page).toHaveTitle("INFRA · INFRA work · Dispatch");
    await openSearch(page);
    const dialog = page.getByRole("dialog", { name: "Search" });
    const search = page.getByRole("combobox", { name: "Search" });

    for (const form of [key, key.toLowerCase(), key.replace("-", " "), number]) {
      await search.fill("");
      await expect(dialog.locator('[role="option"][id^="search-option-issue-"]')).toHaveCount(0);
      await search.fill(form);
      await expect
        .soft(dialog.getByRole("option").first(), `the form "${form}" heads the list`)
        .toHaveAttribute("id", `search-option-issue-${key}`);
    }
    await expect
      .soft(control(controlRow(dialog), CONTROL.panelTrigger), "the search bar's own narrowing")
      .toHaveAccessibleName("Filter");
    await expect
      .soft(dialog.getByRole("option").filter({ hasText: decoyTitle }), "both projects' decoys")
      .toHaveCount(2);
  } finally {
    await context.close();
  }
});

test("on a page naming no project the bare number heads the list with every project's issue of it", async ({
  browser,
}) => {
  test.setTimeout(60_000);
  const infra = await seedProject("INFRA");
  const linux = await seedProject("LINUX");
  const context = await asUser(browser, "alice");

  try {
    const page = await context.newPage();
    await page.goto("/");
    await expect(page).toHaveTitle("Inbox · Dispatch");
    await openSearch(page);
    const dialog = page.getByRole("dialog", { name: "Search" });
    await expect(control(controlRow(dialog), CONTROL.panelTrigger)).toHaveAccessibleName("Filter");
    await page.getByRole("combobox", { name: "Search" }).fill("1042");

    const options = dialog.getByRole("option");
    const numbered = new RegExp(`^search-option-issue-(${infra}|${linux})$`);
    await expect.soft(options.nth(0)).toHaveAttribute("id", numbered);
    await expect.soft(options.nth(1)).toHaveAttribute("id", numbered);
    await expect(options).toHaveCount(4);
  } finally {
    await context.close();
  }
});
