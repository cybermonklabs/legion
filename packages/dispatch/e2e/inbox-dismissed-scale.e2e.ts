/** @stack real the real server's first Dismissed page over thousands of stored dismissals:
 *  draws a window of its rows, follows the cursor and restores a row */
import { INBOX_THREAD_KINDS } from "@legion/contracts/dispatch-api-constants";

import type { MyRepliesResponse } from "../web/src/api/types";
import { setLiveSessions } from "./agents";
import { createIssue, createProject, getInbox, listMyReplies } from "./api";
import {
  countDismissedThreads,
  dismissedPageQuery,
  isDismissedPage,
  seedDismissedThreads,
} from "./dismissed-seed";
import { expectWindowBounds, openDismissed, readWindow, row, WIDE } from "./dismissed-view";
import { insertItemsAt } from "./hand-written-rows";
import { pressDone } from "./inbox-filter";
import { inboxList } from "./inbox-pane";
import { THREAD_SESSION } from "./inbox-threads";
import { databaseUrl, sqlAt } from "./psql";
import { expect, test } from "./test";
import { asUser } from "./users";

async function expectEmptyInbox(login: string): Promise<void> {
  const [{ total }, asks] = await Promise.all([
    listMyReplies({ kind: INBOX_THREAD_KINDS, state: "inbox" }, { login }),
    getInbox({ login }),
  ]);
  expect(total, `${login}'s Inbox thread total`).toBe(0);
  expect(asks, `${login}'s Inbox asks`).toHaveLength(0);
}

// SLOW(>=2s): 5,000 threads seeded and dismissed, three more pages and 30 selection steps.
test("the Dismissed view draws a window of its rows over thousands dismissed", async ({
  browser,
}) => {
  test.setTimeout(300_000);
  await setLiveSessions([THREAD_SESSION]);
  await createProject({ key: "CORE", name: "Core" });
  const pile = await createIssue({ project: "CORE", title: "Mirror retries" });
  const database = databaseUrl();
  await test.step("seed and dismiss 5,000 reply threads", () =>
    seedDismissedThreads({ count: 5_000, issueKey: pile.key, prefix: "Mirror" }, (...statements) =>
      insertItemsAt(
        database,
        "begin",
        ...statements.map((statement) =>
          statement.replace("from roots", "from roots where roots.body <> 'Mirror root 5000'")
        ),
        // The deferred comment-mark triggers plan their descendant queries at commit.
        "set local plan_cache_mode = force_generic_plan",
        "commit"
      )
    ));
  await test.step("analyze the Dismissed cursor tables", () =>
    sqlAt(database, [
      "vacuum (analyze) public.comments, public.comment_list_marks, public.user_threads",
    ]));
  expect.soft(await countDismissedThreads("alice"), "alice's dismissed threads").toBe(5_000);
  await expectEmptyInbox("alice");

  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    await page.setViewportSize(WIDE);
    const nextPages: string[] = [];
    page.on("request", (request) => {
      const cursor = dismissedPageQuery(request)?.get("cursor");
      if (cursor != null) nextPages.push(cursor);
    });
    const opened = await openDismissed(page);
    expect(opened.ids.length).toBeGreaterThan(0);
    expect(opened.ids.length).toBeLessThanOrEqual(200);
    expect(opened.cursor).toBeDefined();

    const box = inboxList(page);
    await expectWindowBounds(page, box, opened.ids);

    const second = page.waitForResponse((response) => isDismissedPage(response, opened.cursor));
    await box.evaluate((scroller) => {
      scroller.scrollTop = scroller.scrollHeight;
    });
    const secondAnswer = (await (await second).json()) as MyRepliesResponse;
    await expect.poll(async () => (await readWindow(box)).loaded).toBe(400);
    expect(nextPages).toEqual([opened.cursor]);

    const more = box.locator('[data-inbox-show-more="done"]');
    const third = page.waitForResponse((response) =>
      isDismissedPage(response, secondAnswer.next_cursor ?? undefined)
    );
    await more.focus();
    const thirdAnswer = (await (await third).json()) as MyRepliesResponse;
    await expect.poll(async () => (await readWindow(box)).loaded).toBe(600);
    await expect(more).toHaveText("Show more");
    const fourth = page.waitForResponse((response) =>
      isDismissedPage(response, thirdAnswer.next_cursor ?? undefined)
    );
    await page.keyboard.press("Enter");
    await fourth;
    await expect.poll(async () => (await readWindow(box)).loaded).toBe(800);
    expect(nextPages).toEqual([opened.cursor, secondAnswer.next_cursor, thirdAnswer.next_cursor]);

    await box.evaluate((scroller) => {
      scroller.scrollTop = 0;
    });
    const firstId = opened.ids[0] ?? "";
    await row(page, firstId).locator("time").first().click();
    await page.mouse.move(0, 0);
    await expect(row(page, firstId)).toHaveAttribute("data-inbox-selected", "true");
    for (let at = 1; at < 30; at += 1) {
      await page.keyboard.press("j");
      const id = opened.ids[at] ?? "";
      await expect(row(page, id)).toHaveAttribute("data-inbox-selected", "true");
      await expect
        .poll(
          () =>
            row(page, id).evaluate((node) => {
              const list = node.closest('[data-testid="inbox-list"]');
              if (list === null) return false;
              const sight = list.getBoundingClientRect();
              const drawn = node.getBoundingClientRect();
              return drawn.top >= sight.top && drawn.bottom <= sight.bottom;
            }),
          { message: `row ${at + 1}, the row in hand, is in view` }
        )
        .toBe(true);
    }

    const back = opened.ids[29] ?? "";
    await row(page, back).locator(`[data-inbox-dismiss="${back}"]`).click();
    await page.mouse.move(0, 0);
    await expect(row(page, back)).toHaveCount(0);
    await pressDone(page, "inbox");
    await expect(row(page, back)).toBeVisible();
  } finally {
    await alice.close();
  }
});
