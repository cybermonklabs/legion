/** @stack real reads seeded events through the history in Details, and routes a refused older
 *  page of the log */
import { ANSWER_LINES, CONTROL_LABELS } from "../web/src/features/issue-page/page-words";
import { PAGE_SIZE } from "../web/src/features/issue-page/show-more-fixture";
import { createIssue, createProject, getIssueEvents, patchIssue } from "./api";
import { frameAndTask } from "./focus";
import { gotoIssue } from "./issue-page";
import {
  historyEntries,
  historyNextPage,
  historyPanel,
  historyShowMore,
  historyShowMoreState,
  isOlderPageRead,
} from "./issue-page-m";
import { sql } from "./psql";
import { readsOf } from "./row-window";
import { sqlLiteral } from "./seed";
import { expect, test } from "./test";
import { asUser } from "./users";

// SLOW(>=2s): a cold history load waits for the Markdown renderer to draw the pull request link.
test("a history line for issue.pull_request_closed links the pull request and gives the reason", async ({
  browser,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: "Closed pull request" });
  const url = "https://github.com/acme/widgets/pull/42";
  const since = "2026-09-10T12:00:00Z";
  const actor = { kind: "system", id: "pull-request-close" };
  const payload = {
    repo: "acme/widgets",
    number: 42,
    url,
    rule: "done",
    status: "done",
    since,
    comment_id: 123,
    comment_url: `${url}#issuecomment-123`,
  };
  const inserted = await sql(`
    WITH bumped AS (
      UPDATE issues SET last_seq = last_seq + 1, last_event_at = now()
      WHERE key = ${sqlLiteral(issue.key)}
      RETURNING key, last_seq
    ), logged AS (
      INSERT INTO events (issue_key, seq, type, actor, payload, notify)
      SELECT key, last_seq, 'issue.pull_request_closed', ${sqlLiteral(JSON.stringify(actor))}::jsonb,
             ${sqlLiteral(JSON.stringify(payload))}::jsonb, false FROM bumped
      RETURNING id, type
    ), delivered AS (
      INSERT INTO event_delivery_state (id, published_at) SELECT id, now() FROM logged
    )
    SELECT type FROM logged
  `);
  expect(inserted).toBe("issue.pull_request_closed");

  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    await gotoIssue(page, `/issues/${issue.key}/activity`);
    const row = historyEntries(page).filter({ hasText: "closed pull request acme/widgets#42" });
    await expect(row).toHaveCount(1);
    await expect(row).toBeVisible();
    await expect(row).toContainText(`its issue had been done since ${since}`);
    await expect(row.getByRole("link", { name: "acme/widgets#42", exact: true })).toHaveAttribute(
      "href",
      url
    );
  } finally {
    await alice.close();
  }
});

const STATUS_MOVES = 205;

// SLOW(>=2s): 205 status moves written through the API, and the history read down to a refused
// older page of the log.
test("a refused older page of the history keeps the drawn entries and offers Retry; a live entry reads it no more, and Retry reads it", async ({
  browser,
}) => {
  test.setTimeout(120_000);
  await createProject({ key: "CORE", name: "Core" });
  const { key } = await createIssue({ project: "CORE", title: "A long history" });
  for (let index = 0; index < STATUS_MOVES; index += 1) {
    await patchIssue(key, { status: index % 2 === 0 ? "in_progress" : "testing" });
  }
  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    const olderPage = (url: URL) => isOlderPageRead(url, key);
    const olderReads = readsOf(page, (request) => olderPage(new URL(request.url())));
    await page.route(olderPage, (route) =>
      route.fulfill({ body: JSON.stringify({ error: "the log is down" }), status: 500 })
    );
    await gotoIssue(page, `/issues/${key}/activity`);
    const entries = historyEntries(page);
    await expect(entries).toHaveCount(PAGE_SIZE);
    for (let presses = 0; (await historyShowMoreState(page)) !== "reads"; presses += 1) {
      expect(
        presses,
        `${CONTROL_LABELS.show_more} never came to the log's older page`
      ).toBeLessThan(200 / PAGE_SIZE);
      await historyShowMore(page).click();
    }
    const drawn = await entries.count();
    expect(olderReads, "an older page was read before the press that needs it").toHaveLength(0);
    await historyNextPage(page).click();
    const failed = historyPanel(page).getByRole("alert");
    await expect(failed).toHaveText(ANSWER_LINES.history_unreadable);
    await expect(entries).toHaveCount(drawn);
    const refused = olderReads.length;
    expect(refused, "no older page was requested").toBeGreaterThan(0);

    await patchIssue(key, { status: "done" });
    const [live] = await getIssueEvents(key, { limit: 1, order: "desc" });
    await expect(historyPanel(page).locator(`[data-event-seq="${live?.seq}"]`)).toHaveCount(1);
    await frameAndTask(page);
    await page.waitForTimeout(1_000);
    expect(olderReads, "a live entry asked for the refused page again without Retry").toHaveLength(
      refused
    );
    await expect(failed).toHaveText(ANSWER_LINES.history_unreadable);

    await page.unroute(olderPage);
    await historyPanel(page)
      .getByRole("button", { exact: true, name: CONTROL_LABELS.retry })
      .click();
    await expect.poll(() => olderReads.length).toBeGreaterThan(refused);
    await expect(failed).toHaveCount(0);
    for (let presses = 0; (await historyShowMoreState(page)) !== "gone"; presses += 1) {
      expect(
        presses,
        `${CONTROL_LABELS.show_more} is still offered past the log's end`
      ).toBeLessThan(3);
      await historyShowMore(page).click();
    }
    await expect(historyPanel(page).locator('[data-event-seq="1"]')).toHaveCount(1);
  } finally {
    await alice.close();
  }
});
