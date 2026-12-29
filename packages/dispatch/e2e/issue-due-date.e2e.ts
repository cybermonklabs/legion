/** @stack real
 *  the rows write an issue's due date through the page's PATCH and read the day Dispatch stored
 *  back from `GET /api/v1/issues/<key>`; a refused write is read back from the stored issue
 *  unchanged */

import { CONTROL_LABELS } from "../web/src/features/issue-page/page-words";
import { PROPERTY_LABELS } from "../web/src/features/issue-page/property-labels";
import { createIssue, createProject, getIssue } from "./api";
import { PRESS_SQUARE } from "./design-audits";
import { issueDetailsRow, openIssueDetails } from "./issue-details";
import { gotoIssue, openDetails, openMenu, phase } from "./issue-page";
import { addControl, detailsRow } from "./issue-page-h";
import { withIssuePage } from "./issue-page-option";
import { expect, type Locator, type Page, type Response, test } from "./test";
import { type ApiRequests, watchApiRequests } from "./traffic";
import { asUser } from "./users";

const PROJECT = "DUE";
const DAY = "2026-12-03";
const CHANGED_DAY = "2026-12-10";
const DUE_DATE_INPUT_WORDS = "Dispatch takes a due date only as a day of the calendar.";
const SERVER_REFUSAL = `due_date must be a calendar day "YYYY-MM-DD" from 0001-01-01 to 9999-12-31 (got "${CHANGED_DAY}")`;

function seedIssue(dueDate: string | null): () => Promise<string> {
  return async () => {
    await createProject({ key: PROJECT, name: "Due dates" });
    const issue = await createIssue({ due_date: dueDate, project: PROJECT, title: "Due on a day" });
    expect(issue.due_date, `${issue.key} was created with another due date`).toBe(dueDate);
    return issue.key;
  };
}

function nextWrite(page: Page, key: string): Promise<Response> {
  return page.waitForResponse(
    (response) =>
      response.request().method() === "PATCH" &&
      new URL(response.url()).pathname === `/api/v1/issues/${key}`
  );
}

async function expectTaken(written: Promise<Response>, body: { due_date: string | null }) {
  const response = await written;
  expect(response.request().postDataJSON(), "the write carried another body").toEqual(body);
  expect(response.status(), "Dispatch did not take the write").toBe(200);
}

function writesOf(requests: ApiRequests, key: string): number {
  return requests.requests.filter(
    (request) => request.method === "PATCH" && request.path === `/api/v1/issues/${key}`
  ).length;
}

async function refuseDueDates(page: Page, key: string): Promise<void> {
  await page.route(`**/api/v1/issues/${key}`, (route) =>
    route.request().method() === "PATCH"
      ? route.fulfill({
          body: JSON.stringify({ code: "DUE_DATE_INPUT", error: SERVER_REFUSAL }),
          contentType: "application/json",
          status: 400,
        })
      : route.fallback()
  );
}

// SLOW(>=2s): three writes, each answered by the server and read back, and a reload between them.
test("the default issue page sets, changes and clears the due date in its header's Details", async ({
  browser,
}) => {
  await createProject({ key: PROJECT, name: "Due dates" });
  const issue = await createIssue({ project: PROJECT, title: "Due on a day" });
  expect(issue.due_date).toBeNull();

  const context = await asUser(browser, "alice");
  try {
    const page = await context.newPage();
    const requests = watchApiRequests(page);
    await page.goto(`/issues/${issue.key}`);
    await openIssueDetails(page);
    const row = issueDetailsRow(page, "due-date");
    await expect(row.locator("dt")).toHaveText("Due date");
    await expect(
      row.locator("xpath=preceding-sibling::div[1]"),
      "Details does not draw Due date directly after Repository"
    ).toHaveAttribute("data-testid", "issue-details-repository");
    const box = row.getByLabel(`Due date of ${issue.key}`, { exact: true });
    const clear = row.getByRole("button", {
      exact: true,
      name: `Clear the due date of ${issue.key}`,
    });
    await expect(box).toHaveValue("");
    await expect(clear, "an issue with no due date offers to clear it").toHaveCount(0);

    let written = nextWrite(page, issue.key);
    await box.fill(DAY);
    await box.press("Enter");
    await expectTaken(written, { due_date: DAY });
    expect((await getIssue(issue.key)).due_date).toBe(DAY);
    await expect(box).toHaveValue(DAY);
    await expect(clear).toBeVisible();

    written = nextWrite(page, issue.key);
    await box.fill(CHANGED_DAY);
    await box.blur();
    await expectTaken(written, { due_date: CHANGED_DAY });
    expect((await getIssue(issue.key)).due_date).toBe(CHANGED_DAY);
    await expect(box).toHaveValue(CHANGED_DAY);
    await page.reload();
    await expect(box).toHaveValue(CHANGED_DAY);

    written = nextWrite(page, issue.key);
    await clear.click();
    await expectTaken(written, { due_date: null });
    expect((await getIssue(issue.key)).due_date).toBeNull();
    await expect(box).toHaveValue("");
    await expect(clear).toHaveCount(0);
    expect(writesOf(requests, issue.key), "the page sent other than one write per action").toBe(3);
  } finally {
    await context.close();
  }
});

// SLOW(>=2s): three writes, each answered by the server and read back, and a second load between
test("the new issue page sets, changes and clears the due date in its Details row", async ({
  browser,
}) => {
  await phase(browser, seedIssue(null), async (page, key) => {
    const requests = watchApiRequests(page);
    await gotoIssue(page, `/issues/${key}/conversation`);
    await openDetails(page);
    const row = detailsRow(page, PROPERTY_LABELS.due_date);
    await expect(row).toHaveCount(1);
    await expect(
      row
        .locator("xpath=following-sibling::div[1]")
        .locator(":scope > div:first-child > span[data-page-chrome]"),
      "Details does not draw Due date directly before Blocked by"
    ).toHaveText(PROPERTY_LABELS.blocked_by);
    const box = row.getByLabel(`Due date of ${key}`, { exact: true });
    const none = row.getByRole("button", { exact: true, name: `None, Due date of ${key}` });
    const dayText = (day: string) =>
      row.getByRole("button", { exact: true, name: `${day}, Due date of ${key}` });
    await expect(none).toHaveText(CONTROL_LABELS.none);
    await expect(box, "the row draws its box before None is pressed").toHaveCount(0);

    await none.click();
    await expect(box).toBeFocused();
    let written = nextWrite(page, key);
    await box.fill(DAY);
    await box.press("Enter");
    await expectTaken(written, { due_date: DAY });
    expect((await getIssue(key)).due_date).toBe(DAY);
    await expect(dayText(DAY)).toHaveText(DAY);
    await expect(box, "the box stayed once its write landed").toHaveCount(0);

    await dayText(DAY).click();
    await expect(box).toHaveValue(DAY);
    written = nextWrite(page, key);
    await box.fill(CHANGED_DAY);
    await box.blur();
    await expectTaken(written, { due_date: CHANGED_DAY });
    expect((await getIssue(key)).due_date).toBe(CHANGED_DAY);
    await expect(dayText(CHANGED_DAY)).toHaveText(CHANGED_DAY);
    await gotoIssue(page, `/issues/${key}/conversation`);
    await openDetails(page);
    await expect(dayText(CHANGED_DAY)).toHaveText(CHANGED_DAY);

    await dayText(CHANGED_DAY).click();
    written = nextWrite(page, key);
    await row.getByRole("button", { exact: true, name: `Clear the due date of ${key}` }).click();
    await expectTaken(written, { due_date: null });
    expect((await getIssue(key)).due_date).toBeNull();
    await expect(none).toHaveText(CONTROL_LABELS.none);
    expect(writesOf(requests, key), "the page sent other than one write per action").toBe(3);
  });
});

test("the default issue page says DUE_DATE_INPUT in its own words and keeps its day", async ({
  browser,
}) => {
  await createProject({ key: PROJECT, name: "Due dates" });
  const issue = await createIssue({ due_date: DAY, project: PROJECT, title: "Due on a day" });
  expect(issue.due_date).toBe(DAY);

  const context = await asUser(browser, "alice");
  try {
    const page = await context.newPage();
    await refuseDueDates(page, issue.key);
    await page.goto(`/issues/${issue.key}`);
    await openIssueDetails(page);
    const header = page.getByTestId("issue-header");
    const row = issueDetailsRow(page, "due-date");
    const box = row.getByLabel(`Due date of ${issue.key}`, { exact: true });
    await expect(box).toHaveValue(DAY);

    const refused = nextWrite(page, issue.key);
    await box.fill(CHANGED_DAY);
    await box.press("Enter");
    const answer = await refused;
    expect(answer.request().postDataJSON()).toEqual({ due_date: CHANGED_DAY });
    expect(answer.status()).toBe(400);
    await expect(row.getByRole("alert")).toHaveText(DUE_DATE_INPUT_WORDS);
    await expect(page.getByText(SERVER_REFUSAL), "the page shows Dispatch's message").toHaveCount(
      0
    );
    await expect(header.getByRole("button", { name: "Retry" })).toHaveCount(0);
    await expect(box).toHaveValue(DAY);
    await expect(
      row.getByRole("button", { exact: true, name: `Clear the due date of ${issue.key}` })
    ).toBeVisible();
    expect((await getIssue(issue.key)).due_date).toBe(DAY);
  } finally {
    await context.close();
  }
});

test("the new issue page says DUE_DATE_INPUT in its own words and keeps its day", async ({
  browser,
}) => {
  await phase(browser, seedIssue(DAY), async (page, key) => {
    await refuseDueDates(page, key);
    await gotoIssue(page, `/issues/${key}/conversation`);
    await openDetails(page);
    const row = detailsRow(page, PROPERTY_LABELS.due_date);
    const box = row.getByLabel(`Due date of ${key}`, { exact: true });
    const day = row.getByRole("button", { exact: true, name: `${DAY}, Due date of ${key}` });
    await expect(day).toHaveText(DAY);

    await day.click();
    await expect(box).toHaveValue(DAY);
    const refused = nextWrite(page, key);
    await box.fill(CHANGED_DAY);
    await box.press("Enter");
    const answer = await refused;
    expect(answer.request().postDataJSON()).toEqual({ due_date: CHANGED_DAY });
    expect(answer.status()).toBe(400);
    await expect(row.getByRole("alert")).toHaveText(DUE_DATE_INPUT_WORDS);
    await expect(page.getByText(SERVER_REFUSAL), "the page shows Dispatch's message").toHaveCount(
      0
    );
    await expect(row.getByRole("button", { name: CONTROL_LABELS.retry })).toHaveCount(0);
    await expect(day).toHaveText(DAY);
    expect((await getIssue(key)).due_date).toBe(DAY);
  });
});

async function missedPresses(control: Locator, side: number): Promise<string[]> {
  await control.scrollIntoViewIfNeeded();
  return control.evaluate((node, side) => {
    const box = node.getBoundingClientRect();
    const across = Math.max(box.width, side) / 2 - 1;
    const down = Math.max(box.height, side) / 2 - 1;
    const corner = Number.parseFloat(getComputedStyle(node).borderTopLeftRadius) || 0;
    const missed: string[] = [];
    for (let dy = -down; dy <= down; dy += 1) {
      for (const dx of Math.abs(dy) > down - corner ? [0] : [-across, 0, across]) {
        const hit = document.elementFromPoint(
          box.left + box.width / 2 + dx,
          box.top + box.height / 2 + dy
        );
        if (!node.contains(hit)) missed.push(`${dx},${dy}`);
      }
    }
    return missed;
  }, side);
}

for (const version of ["new", "default"] as const) {
  // SLOW(>=2s): a second browser context with a touch screen loads the issue page from cold.
  test(`on a touch screen 1366 px wide, the × beside the due date of the ${version} issue page takes every press in 44 by 44 px, and none of the date box's`, async ({
    browser,
  }) => {
    const key = await seedIssue(DAY)();
    const context = await asUser(browser, "alice", {
      hasTouch: true,
      viewport: { height: 900, width: 1366 },
    });
    try {
      if (version === "new") await withIssuePage(context, "alice");
      const page = await context.newPage();
      const row =
        version === "new"
          ? detailsRow(page, PROPERTY_LABELS.due_date)
          : issueDetailsRow(page, "due-date");
      if (version === "new") {
        await gotoIssue(page, `/issues/${key}/conversation`);
        await openDetails(page);
        await row.getByRole("button", { exact: true, name: `${DAY}, Due date of ${key}` }).tap();
      } else {
        await page.goto(`/issues/${key}`);
        await openIssueDetails(page);
      }
      const box = row.getByLabel(`Due date of ${key}`, { exact: true });
      const clear = row.getByRole("button", { exact: true, name: `Clear the due date of ${key}` });
      await expect(box).toHaveValue(DAY);
      expect(await missedPresses(clear, PRESS_SQUARE), "presses the × does not take").toEqual([]);
      expect(await missedPresses(box, 0), "presses the date box loses to the ×").toEqual([]);
    } finally {
      await context.close();
    }
  });
}

// SLOW(>=2s): the menu is opened twice, around a write answered by the server and read back.
test("Add on the new issue page lists Due date and opens its box", async ({ browser }) => {
  await phase(browser, seedIssue(null), async (page, key) => {
    await gotoIssue(page, `/issues/${key}/conversation`);
    await openDetails(page);
    const row = detailsRow(page, PROPERTY_LABELS.due_date);
    const box = row.getByLabel(`Due date of ${key}`, { exact: true });
    const entry = openMenu(page).getByRole("menuitem", {
      exact: true,
      name: PROPERTY_LABELS.due_date,
    });
    const parentEntry = openMenu(page).getByRole("menuitem", {
      exact: true,
      name: PROPERTY_LABELS.parent,
    });
    await expect(box, "the row draws its box before Add opens it").toHaveCount(0);

    await addControl(page).click();
    await expect(parentEntry).toBeVisible();
    await expect(entry, "Add does not list Due date for an issue without one").toHaveCount(1);
    await entry.click();
    await expect(box, "Due date in Add opened no box").toBeFocused();
    await expect(box).toHaveValue("");

    const written = nextWrite(page, key);
    await box.fill(DAY);
    await box.press("Enter");
    await expectTaken(written, { due_date: DAY });
    expect((await getIssue(key)).due_date).toBe(DAY);
    await expect(
      row.getByRole("button", { exact: true, name: `${DAY}, Due date of ${key}` })
    ).toHaveText(DAY);

    await addControl(page).click();
    await expect(parentEntry).toBeVisible();
    await expect(entry, "Add lists Due date for an issue that has one").toHaveCount(0);
  });
});
