/** @stack stub
 *  The issue and project keyboard, in the rows that read only what the page draws: the roving
 *  the List does over its bands, what a collapsed band does to it, what `?` says is enabled
 *  where, and which scope the Board registers.
 *
 *  Each runs against a recording rather than against a harness
 *  (packages/dispatch/e2e/stub/README.md, "The stubbed layer"). The rows that write a priority
 *  or a pin, and the ones that read the issue back to prove no write was made, stayed in
 *  `keyboard-issue.e2e.ts`.
 */
import { expect, type Page } from "@playwright/test";

import { createIssue, createProject, patchIssue } from "./api";
import { focusThePage } from "./issue-page-g";
import { onBody, openIssue } from "./keyboard-issue";
import { knownMisses } from "./stub/known-misses";
import { stubbed } from "./stub/stub-test";

const abortsUnanswered = knownMisses(
  {
    project: "stub",
    row: "a closed issue greys the shortcuts its header disables, and keeps the ones it does not",
    request: "GET /api/v1/issues/CORE-1/comments?artifact={uuid}&limit=100&order=activity",
  },
  {
    project: "stub",
    row: "a closed issue greys the shortcuts its header disables, and keeps the ones it does not",
    request: "GET /api/v1/me/replies?issue=CORE-1&state=unread",
  },
  {
    project: "stub",
    row: "the Board lists its own roving keys once: the List's are not registered while it shows",
    request: "GET /api/v2/projects/CORE/issues?limit=50&offset=0&status=in_progress",
  },
  {
    project: "stub",
    row: "the Board lists its own roving keys once: the List's are not registered while it shows",
    request: "GET /api/v2/projects/CORE/issues?limit=50&offset=0&status=needs_review",
  },
  {
    project: "stub",
    row: "the Board lists its own roving keys once: the List's are not registered while it shows",
    request: "GET /api/v2/projects/CORE/issues?limit=50&offset=0&status=retro",
  },
  {
    project: "stub",
    row: "the Board lists its own roving keys once: the List's are not registered while it shows",
    request: "GET /api/v2/projects/CORE/issues?limit=50&offset=0&status=testing",
  },
  {
    project: "stub",
    row: "the project List view roves with j/k and opens the focused row with Enter and o",
    request: "GET /api/v1/issues/CORE-1/comments?artifact={uuid}&limit=100&order=activity",
  },
  {
    project: "stub",
    row: "the project List view roves with j/k and opens the focused row with Enter and o",
    request: "GET /api/v1/issues/CORE-2/comments?artifact={uuid}&limit=100&order=activity",
  },
  {
    project: "stub",
    row: "the project List view roves with j/k and opens the focused row with Enter and o",
    request: "GET /api/v1/me/replies?issue=CORE-1&state=unread",
  },
  {
    project: "stub",
    row: "the project List view roves with j/k and opens the focused row with Enter and o",
    request: "GET /api/v1/me/replies?issue=CORE-2&state=unread",
  }
);

const listTest = stubbed(async () => {
  await createProject({ key: "CORE", name: "Core" });
  const seed = async (title: string) => {
    const issue = await createIssue({ project: "CORE", title });
    await patchIssue(issue.key, { status: "todo" });
    return issue;
  };
  const alpha = await seed("Alpha");
  const bravo = await seed("Bravo");
  await seed("Charlie");
  return { alpha: alpha.key, bravo: bravo.key, project: "CORE" };
});

listTest.use({ abortsUnanswered });

const bandsTest = stubbed(async () => {
  await createProject({ key: "CORE", name: "Core" });
  const seed = async (title: string, status: "backlog" | "todo" | "in_progress" | "done") => {
    const issue = await createIssue({ project: "CORE", title });
    await patchIssue(issue.key, { status });
    return issue;
  };
  const alpha = await seed("Alpha", "backlog");
  const bravo = await seed("Bravo", "todo");
  const mike = await seed("Mike", "in_progress");
  const zulu = await seed("Zulu", "done");
  return {
    alpha: alpha.key,
    bravo: bravo.key,
    mike: mike.key,
    project: "CORE",
    zulu: zulu.key,
  };
});

const closedTest = stubbed(async () => {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: "Closed issue" });
  await patchIssue(issue.key, { status: "done" });
  return { issue: issue.key };
});

const collapsedTest = stubbed(async () => {
  await createProject({ key: "CORE", name: "Core" });
  const keys: Record<string, string> = {};
  for (const [title, status] of [
    ["Alpha", "backlog"],
    ["Bravo", "todo"],
  ] as const) {
    const issue = await createIssue({ project: "CORE", title });
    await patchIssue(issue.key, { status });
    keys[title.toLowerCase()] = issue.key;
  }
  return { bravo: keys.bravo ?? "", project: "CORE" };
});

const boardTest = stubbed(async () => {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: "Alpha" });
  await patchIssue(issue.key, { status: "todo" });
  return { project: "CORE" };
});

async function letTheIssuePageLoad(page: Page, title: string): Promise<void> {
  await expect(
    page.getByTestId("issue-header").getByRole("heading", { level: 1, name: title })
  ).toBeVisible();
  await page.waitForLoadState("networkidle");
}

listTest(
  "the project List view roves with j/k and opens the focused row with Enter and o",
  async ({ page, scene }, testInfo) => {
    await page.setViewportSize({ width: 1280, height: 900 });
    await page.goto(`/projects/${scene.project}/issues`);
    const rows = page
      .getByRole("table", { name: "Project issues table" })
      .locator("[data-issue-row]");
    await expect(rows).toHaveText([/Alpha/, /Bravo/, /Charlie/]);
    await page.locator("body").focus();

    await page.keyboard.press("j");
    await expect(rows.nth(0)).toBeFocused();
    await page.keyboard.press("j");
    await expect(rows.nth(1)).toBeFocused();
    await page.keyboard.press("k");
    await expect(rows.nth(0)).toBeFocused();
    await page.screenshot({
      path: testInfo.outputPath(`project-list-roving-${testInfo.project.name}.png`),
    });
    await page.keyboard.press("Enter");
    await expect(page).toHaveURL(new RegExp(`/issues/${scene.alpha}$`));
    await letTheIssuePageLoad(page, "Alpha");

    await page.goBack();
    await expect(rows).toHaveText([/Alpha/, /Bravo/, /Charlie/]);
    await page.locator("body").focus();
    await page.keyboard.press("j");
    await page.keyboard.press("j");
    await expect(rows.nth(1)).toBeFocused();
    await page.keyboard.press("o");
    await expect(page).toHaveURL(new RegExp(`/issues/${scene.bravo}$`));
    await letTheIssuePageLoad(page, "Bravo");

    await page.goBack();
    await expect(rows).toHaveText([/Alpha/, /Bravo/, /Charlie/]);
    await page.locator("body").focus();
    await page.keyboard.press("?");
    const projectSection = page
      .getByRole("dialog", { name: "Keyboard shortcuts" })
      .getByRole("region", { name: "Project", exact: true });
    await expect(projectSection).toContainText("Next issue");
    await expect(projectSection).toContainText("Open issue");
  }
);

bandsTest(
  "j and k cross a collapsed band instead of dead-ending in it, and reach its rows once it opens",
  async ({ page, scene }) => {
    await page.setViewportSize({ width: 1280, height: 900 });
    await page.goto(`/projects/${scene.project}/issues?group=status&sort=key&nofilter=1`);
    const row = (key: string) => page.locator(`[data-issue-row="${key}"]`);
    await expect(row(scene.zulu)).toBeVisible();
    await page.getByRole("button", { name: /Todo.*1 issue/ }).click();
    await expect(row(scene.bravo)).toHaveCount(0);
    await row(scene.alpha).focus();
    await page.keyboard.press("j");
    await expect(row(scene.mike)).toBeFocused();
    await page.keyboard.press("j");
    await expect(row(scene.zulu)).toBeFocused();
    await page.keyboard.press("k");
    await expect(row(scene.mike)).toBeFocused();
    await page.keyboard.press("k");
    await expect(row(scene.alpha)).toBeFocused();
    await page.getByRole("button", { name: /Todo.*1 issue/ }).click();
    await row(scene.alpha).focus();
    await page.keyboard.press("j");
    await expect(row(scene.bravo)).toBeFocused();
  }
);

closedTest(
  "a closed issue greys the shortcuts its header disables, and keeps the ones it does not",
  async ({ page, scene }) => {
    await page.setViewportSize({ width: 1280, height: 900 });
    await openIssue(page, scene.issue, "Closed issue");
    await expect(page.getByRole("button", { name: "Reopen issue" })).toBeVisible();

    await page.keyboard.press("?");
    const issueSection = page
      .getByRole("dialog", { name: "Keyboard shortcuts" })
      .getByRole("region", { name: "Issue", exact: true });
    const row = (label: string) => issueSection.getByRole("listitem").filter({ hasText: label });
    await expect(row("Edit the title")).toHaveAttribute("data-enabled", "false");
    await expect(row("Focus the status")).toHaveAttribute("data-enabled", "false");
    await expect(row("Edit labels")).toHaveAttribute("data-enabled", "false");
    await expect(row("Set priority P0–P3")).toHaveAttribute("data-enabled", "false");
    await expect(row("Pin or unpin the issue")).toHaveAttribute("data-enabled", "true");
    await expect(row("Conversation tab")).toHaveAttribute("data-enabled", "true");
  }
);

collapsedTest(
  "with every band collapsed j and k do nothing and ? greys them, and opening one restores both",
  async ({ page, scene }) => {
    await page.setViewportSize({ width: 1280, height: 900 });
    await page.goto(`/projects/${scene.project}/issues?group=status`);
    await expect(page.locator("[data-issue-row]")).toHaveCount(2);
    for (const status of ["Backlog", "Todo"])
      await page.getByRole("button", { name: new RegExp(`${status}.*1 issue`) }).click();
    await expect(page.locator("[data-issue-row]")).toHaveCount(0);
    await focusThePage(page);
    await page.keyboard.press("j");
    await page.keyboard.press("k");
    expect(await onBody(page)).toBe(true);
    await page.keyboard.press("?");
    const section = page
      .getByRole("dialog", { name: "Keyboard shortcuts" })
      .getByRole("region", { name: "Project", exact: true });
    const roving = ["Next issue", "Previous issue"].map((label) =>
      section.getByRole("listitem").filter({ hasText: label }).first()
    );
    for (const listed of roving) await expect(listed).toHaveAttribute("data-enabled", "false");
    await page.keyboard.press("Escape");
    await page.getByRole("button", { name: /Todo.*1 issue/ }).click();
    await focusThePage(page);
    await page.keyboard.press("j");
    await expect(page.locator(`[data-issue-row="${scene.bravo}"]`)).toBeFocused();
    await page.keyboard.press("?");
    for (const listed of roving) await expect(listed).toHaveAttribute("data-enabled", "true");
  }
);

boardTest(
  "the Board lists its own roving keys once: the List's are not registered while it shows",
  async ({ page, scene }) => {
    await page.setViewportSize({ width: 1280, height: 900 });
    await page.goto(`/projects/${scene.project}/issues`);
    await expect(page.locator("[data-issue-row]")).toHaveCount(1);
    await page.getByRole("button", { name: "Board" }).click();
    await expect(page.getByRole("region", { name: "Todo" }).getByRole("article")).toHaveCount(1);
    await focusThePage(page);

    await page.keyboard.press("?");
    const dialog = page.getByRole("dialog", { name: "Keyboard shortcuts" });
    await expect(dialog.getByRole("region", { name: "Board", exact: true })).toBeVisible();
    const project = dialog.getByRole("region", { name: "Project", exact: true });
    for (const label of ["Next issue", "Previous issue", "Open the focused issue"]) {
      await expect(project.getByRole("listitem").filter({ hasText: label })).toHaveCount(0);
    }
    await expect(dialog.getByRole("listitem").filter({ hasText: "Open issue" })).toHaveCount(1);
    await expect(
      project.getByRole("listitem").filter({ hasText: "Toggle List / Board" })
    ).toHaveCount(1);
  }
);
