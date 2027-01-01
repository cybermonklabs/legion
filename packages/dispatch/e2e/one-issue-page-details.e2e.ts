/** @stack real the issue and the comments of its conversation are written through the API */

import { CONTROL_LABELS } from "../web/src/features/issue-page/page-words";
import { createIssue, createProject } from "./api";
import { detailsControl, marginShell, viewportAt } from "./issue-page";
import { historyHeading, historyPanel } from "./issue-page-m";
import { expect, type Locator, type Page, test } from "./test";
import { comment } from "./tree-arrivals";

const LINES = 40;

async function seed(): Promise<string> {
  await createProject({ key: "DET", name: "Details by its addresses" });
  const { key } = await createIssue({ project: "DET", title: "The history in Details" });
  for (let line = 1; line <= LINES; line += 1) {
    await comment(key, `dispatch://${key}`, `Line ${line} of the log.`, false);
  }
  return key;
}

function row(page: Page, line: number): Locator {
  return page
    .getByTestId("tree-tab")
    .getByRole("treeitem", { includeHidden: true })
    .filter({ hasText: new RegExp(`Line ${line} of the log\\.`) });
}

async function topOf(target: Locator): Promise<number> {
  return target.evaluate((element) => element.getBoundingClientRect().top);
}

/** The open tab's words, from its tab in the row or from the one control that names it. */
async function openTab(page: Page): Promise<string> {
  const tabs = page.getByTestId("issue-tabs");
  const selected = tabs.getByRole("tab", { includeHidden: true, selected: true });
  const named = (await selected.isVisible()) ? selected : tabs.locator("[data-tabs-menu]");
  return (await named.innerText()).replace(/\s*\d+$/, "").trim();
}

async function wholeHistoryInView(page: Page, what: string): Promise<void> {
  await expect(marginShell(page), `${what} opened no Details`).toBeVisible();
  await expect(
    historyHeading(page),
    `${what} left the history's heading out of view`
  ).toBeInViewport();
  await expect(
    marginShell(page).getByRole("button", { exact: true, name: CONTROL_LABELS.show_history }),
    `${what} drew the newest history only`
  ).toHaveCount(0);
}

for (const width of [390, 1440]) {
  // SLOW(>=2s): a conversation of forty comments, read twice, with Details opened by a key and by an address.
  test(`at ${width} px t v and /activity open the whole history in Details over the open tab, which keeps its place, and Back shuts it`, async ({
    page,
  }) => {
    const key = await seed();
    await page.setViewportSize(viewportAt(width));
    await page.goto(`/issues/${key}/conversation?conversation=tree&issue_page=new`);
    await expect(row(page, LINES)).toHaveCount(1);
    if (await marginShell(page).isVisible()) {
      await page.getByTestId("details-close").click();
      await expect(marginShell(page)).toBeHidden();
    }
    const middle = row(page, LINES / 2);
    await middle.evaluate((element) => element.scrollIntoView({ block: "center" }));
    await detailsControl(page).evaluate((control) => control.focus({ preventScroll: true }));
    const before = await topOf(middle);
    expect(await openTab(page)).toBe("Conversation");

    await page.keyboard.press("t");
    await page.keyboard.press("v");
    await expect(page).toHaveURL(new RegExp(`/issues/${key}/activity\\?`));
    await wholeHistoryInView(page, "t v");
    await expect(historyPanel(page), "t v did not focus the history").toBeFocused();
    expect(await openTab(page), "t v changed the open tab").toBe("Conversation");
    expect(Math.abs((await topOf(middle)) - before), "t v moved the body").toBeLessThanOrEqual(1);

    await page.goBack();
    await expect(page).toHaveURL(new RegExp(`/issues/${key}/conversation\\?`));
    await expect(marginShell(page), "Back left Details open").toBeHidden();
    expect(await openTab(page), "Back changed the open tab").toBe("Conversation");
    expect(Math.abs((await topOf(middle)) - before), "Back moved the body").toBeLessThanOrEqual(1);

    await page.goto(`/issues/${key}/activity?issue_page=new`);
    await wholeHistoryInView(page, "a load of /activity");
    expect(await openTab(page), "a load of /activity opened no Dashboard").toBe("Dashboard");
    await expect(page).toHaveURL(new RegExp(`/issues/${key}/activity\\?issue_page=new$`));
  });
}
