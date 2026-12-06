/** @stack real
 *  the rows write an issue's due date through the page's PATCH and read the day Dispatch stored
 *  back from `GET /api/v1/issues/<key>`; a refused write is read back from the stored issue
 *  unchanged */

/*
 * The due date of an issue on both issue pages: a person
 * sets it, changes it and clears it, each write read back from Dispatch; and `DUE_DATE_INPUT` is
 * said in the pages' own sentence, with no Retry, and the page keeps the day it had.
 *
 * Both pages draw the control as the value of the `Due date` row of the sidebar, in Where it
 * sits directly after `All under it` (dispatch://INFRA-6758, the design's 11.2: the panel of
 * properties each page kept it behind is gone, and the sidebar's groups always show). Today's
 * page draws the row's value as a date box `Due date of <KEY>` and, while the issue has a day, a
 * clear control `Clear the due date of <KEY>`; the new page, inside its own words, draws a button
 * `None, Due date of <KEY>` or `<day>, Due date of <KEY>` whose press draws that box
 * (`DueDateControl.tsx`). Either box writes what was typed when it is left or Enter is pressed,
 * so each row fills the box and leaves it or presses Enter.
 *
 * A date box takes no string that is not a whole day, so the page cannot send Dispatch a day it
 * refuses; the refusal rows answer the issue's PATCH with Dispatch's own `400 DUE_DATE_INPUT`
 * through `page.route`, as Dispatch answers a day it does not take (`parseIssueDueDate`).
 */

import { PROPERTY_LABELS } from "../web/src/features/issue-page/page-structure";
import { CONTROL_LABELS } from "../web/src/features/issue-page/page-words";
import { createIssue, createProject, getIssue } from "./api";
import { gotoIssue, openDetails, phase } from "./issue-page";
import { detailsRow } from "./issue-page-h";
import { expect, type Page, type Response, test } from "./test";
import { type ApiRequests, watchApiRequests } from "./traffic";
import { asUser } from "./users";

const PROJECT = "DUE";
/** The day a row sets, and the day it changes it to. */
const DAY = "2026-12-03";
const CHANGED_DAY = "2026-12-10";
/** The sentence both pages say for `DUE_DATE_INPUT` (`features/issue/due-date-words.ts`), written
 *  out here, so a page that says other words, or none, fails the refusal rows. */
const DUE_DATE_INPUT_WORDS = "Dispatch takes a due date only as a day of the calendar.";
/** Dispatch's own message for a day it does not take (`parseIssueDueDate`), which names the field
 *  by its wire token and which neither page shows. */
const SERVER_REFUSAL = `due_date must be a calendar day "YYYY-MM-DD" from 0001-01-01 to 9999-12-31 (got "${CHANGED_DAY}")`;

/** The seed of a row of the new page: an issue of its own project, with `dueDate` or none. */
function seedIssue(dueDate: string | null): () => Promise<string> {
  return async () => {
    await createProject({ key: PROJECT, name: "Due dates" });
    const issue = await createIssue({ due_date: dueDate, project: PROJECT, title: "Due on a day" });
    expect(issue.due_date, `${issue.key} was created with another due date`).toBe(dueDate);
    return issue.key;
  };
}

/** The answer to the next write of `key` the page sends, `PATCH /api/v1/issues/<key>`. */
function nextWrite(page: Page, key: string): Promise<Response> {
  return page.waitForResponse(
    (response) =>
      response.request().method() === "PATCH" &&
      new URL(response.url()).pathname === `/api/v1/issues/${key}`
  );
}

/** Waits for `written`, the answer to one write, and holds it to have carried `body` and to have
 *  been taken. */
async function expectTaken(written: Promise<Response>, body: { due_date: string | null }) {
  const response = await written;
  expect(response.request().postDataJSON(), "the write carried another body").toEqual(body);
  expect(response.status(), "Dispatch did not take the write").toBe(200);
}

/** The writes of `key` the page has sent since `requests` began. */
function writesOf(requests: ApiRequests, key: string): number {
  return requests.requests.filter(
    (request) => request.method === "PATCH" && request.path === `/api/v1/issues/${key}`
  ).length;
}

/** Answers every write of `key` the page sends as Dispatch answers a day it does not take, and
 *  passes every other request of the issue on. */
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
    await openDetails(page);
    const row = detailsRow(page, PROPERTY_LABELS.due_date);
    await expect(row).toHaveCount(1);
    await expect(
      row.locator("xpath=preceding-sibling::div[1]"),
      "the sidebar does not draw Due date directly after All under it"
    ).toHaveAttribute("data-sidebar-row", "All under it");
    const box = row.getByLabel(`Due date of ${issue.key}`, { exact: true });
    const clear = row.getByRole("button", {
      exact: true,
      name: `Clear the due date of ${issue.key}`,
    });
    await expect(box).toHaveValue("");
    await expect(clear, "an issue with no due date offers to clear it").toHaveCount(0);

    // Set: the day typed into the box, then Enter.
    let written = nextWrite(page, issue.key);
    await box.fill(DAY);
    await box.press("Enter");
    await expectTaken(written, { due_date: DAY });
    expect((await getIssue(issue.key)).due_date).toBe(DAY);
    await expect(box).toHaveValue(DAY);
    await expect(clear).toBeVisible();

    // Change: another day typed into the box, then the box left.
    written = nextWrite(page, issue.key);
    await box.fill(CHANGED_DAY);
    await box.blur();
    await expectTaken(written, { due_date: CHANGED_DAY });
    expect((await getIssue(issue.key)).due_date).toBe(CHANGED_DAY);
    await expect(box).toHaveValue(CHANGED_DAY);
    // The page reads the changed day back from Dispatch.
    await page.reload();
    await expect(box).toHaveValue(CHANGED_DAY);

    // Clear: the box's own clear control.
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
// them.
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
      row.locator("xpath=preceding-sibling::div[1]"),
      "the sidebar does not draw Due date directly after All under it"
    ).toHaveAttribute("data-sidebar-row", "All under it");
    const box = row.getByLabel(`Due date of ${key}`, { exact: true });
    const none = row.getByRole("button", { exact: true, name: `None, Due date of ${key}` });
    const dayText = (day: string) =>
      row.getByRole("button", { exact: true, name: `${day}, Due date of ${key}` });
    await expect(none).toHaveText(CONTROL_LABELS.none);
    await expect(box, "the row draws its box before None is pressed").toHaveCount(0);

    // Set: None opens the box, the day is typed into it, then Enter.
    await none.click();
    await expect(box).toBeFocused();
    let written = nextWrite(page, key);
    await box.fill(DAY);
    await box.press("Enter");
    await expectTaken(written, { due_date: DAY });
    expect((await getIssue(key)).due_date).toBe(DAY);
    await expect(dayText(DAY)).toHaveText(DAY);
    await expect(box, "the box stayed once its write landed").toHaveCount(0);

    // Change: the day opens the box holding it, another day is typed into it, then it is left.
    await dayText(DAY).click();
    await expect(box).toHaveValue(DAY);
    written = nextWrite(page, key);
    await box.fill(CHANGED_DAY);
    await box.blur();
    await expectTaken(written, { due_date: CHANGED_DAY });
    expect((await getIssue(key)).due_date).toBe(CHANGED_DAY);
    await expect(dayText(CHANGED_DAY)).toHaveText(CHANGED_DAY);
    // The page reads the changed day back from Dispatch.
    await gotoIssue(page, `/issues/${key}/conversation`);
    await openDetails(page);
    await expect(dayText(CHANGED_DAY)).toHaveText(CHANGED_DAY);

    // Clear: the box's own clear control.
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
    await openDetails(page);
    const row = detailsRow(page, PROPERTY_LABELS.due_date);
    const box = row.getByLabel(`Due date of ${issue.key}`, { exact: true });
    await expect(box).toHaveValue(DAY);

    const refused = nextWrite(page, issue.key);
    await box.fill(CHANGED_DAY);
    await box.press("Enter");
    const answer = await refused;
    expect(answer.request().postDataJSON()).toEqual({ due_date: CHANGED_DAY });
    expect(answer.status()).toBe(400);
    // The refusal is said in its row, in the pages' sentence, and not in Dispatch's words.
    await expect(row.getByRole("alert")).toHaveText(DUE_DATE_INPUT_WORDS);
    await expect(page.getByText(SERVER_REFUSAL), "the page shows Dispatch's message").toHaveCount(
      0
    );
    // The same day sent again would be refused again, so the row offers no Retry.
    await expect(row.getByRole("button", { name: "Retry" })).toHaveCount(0);
    // The page and Dispatch both keep the day the issue had.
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
    // The refusal is said in its row, in the pages' sentence, and not in Dispatch's words.
    await expect(row.getByRole("alert")).toHaveText(DUE_DATE_INPUT_WORDS);
    await expect(page.getByText(SERVER_REFUSAL), "the page shows Dispatch's message").toHaveCount(
      0
    );
    // The same day sent again would be refused again, so the row offers no Retry.
    await expect(row.getByRole("button", { name: CONTROL_LABELS.retry })).toHaveCount(0);
    // The page and Dispatch both keep the day the issue had.
    await expect(day).toHaveText(DAY);
    expect((await getIssue(key)).due_date).toBe(DAY);
  });
});
