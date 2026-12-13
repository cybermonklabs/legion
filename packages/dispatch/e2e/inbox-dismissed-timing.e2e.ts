/** @stack real times the real server's first Dismissed page over thousands of stored
 *  dismissals; follows the cursor and restores a row, on one worker in chromium-alone */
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
import {
  expectWindowBounds,
  type Opening,
  openDismissed,
  readWindow,
  row,
  WIDE,
} from "./dismissed-view";
import { chooseShow } from "./filters";
import { inboxList } from "./inbox-pane";
import { THREAD_SESSION } from "./inbox-threads";
import { median } from "./shard-split";
import { type BrowserContext, expect, type Page, test } from "./test";
import { asUser } from "./users";

/** Run on one worker in `chromium-alone` so the two medians measure the page, not other tests. */
const SLOWER_AT_MOST = 1.25;
/** Pairs loaded before the counted ones and left out of both medians: on CI's runners the first
 *  loads of each list run slower than the loads after them. */
const WARMUP_PAIRS = 4;
/** Pairs whose loads the two medians are taken over. Both counts are even, so each list goes first
 *  in as many pairs as it goes second. */
const COUNTED_PAIRS = 30;

/** Record the time from navigation until the first row is in the DOM. */
async function noteFirstRow(page: Page): Promise<void> {
  await page.addInitScript(() => {
    const watch = new MutationObserver(() => {
      if (document.querySelector("[data-inbox-row]") === null) return;
      document.documentElement.dataset.firstInboxRowAt = String(performance.now());
      watch.disconnect();
    });
    watch.observe(document, { childList: true, subtree: true });
  });
}

async function timedPage(context: BrowserContext): Promise<Page> {
  const page = await context.newPage();
  await page.setViewportSize(WIDE);
  await noteFirstRow(page);
  return page;
}

/** One list's line of the report: its counted loads, their first responses, then its warm-ups. */
function readingsLine(label: string, counted: readonly Opening[], warmups: readonly Opening[]) {
  const times = (openings: readonly Opening[]) =>
    openings.map(({ ms }) => ms.toFixed(1)).join(", ");
  const middle = median(counted.map(({ ms }) => ms));
  return `${label}: median ${middle.toFixed(1)} ms to the first row over ${times(counted)}; first response ${counted
    .map(({ bytes }) => bytes)
    .join(", ")} bytes; warm-up ${times(warmups)}`;
}

async function expectEmptyInbox(login: string): Promise<void> {
  const [{ total }, asks] = await Promise.all([
    listMyReplies({ kind: INBOX_THREAD_KINDS, state: "inbox" }, { login }),
    getInbox({ login }),
  ]);
  expect(total, `${login}'s Inbox thread total`).toBe(0);
  expect(asks, `${login}'s Inbox asks`).toHaveLength(0);
}

// The two readers' Inboxes are empty, so the loads differ only in the size of their Dismissed lists.
// SLOW(>=2s): 5,250 threads seeded and dismissed, 68 timed loads, three more pages and 30 selection steps.
test("the Dismissed view draws a window of its rows over thousands dismissed", async ({
  browser,
}, testInfo) => {
  test.setTimeout(300_000);
  await setLiveSessions([THREAD_SESSION]);
  await createProject({ key: "CORE", name: "Core" });
  const pile = await createIssue({ project: "CORE", title: "Mirror retries" });
  const short = await createIssue({ project: "CORE", title: "Lease handover" });
  // Each thread's other writer is a session, so neither person is in the other's threads.
  await seedDismissedThreads({ count: 5_000, issueKey: pile.key, prefix: "Mirror" });
  await seedDismissedThreads({ count: 250, issueKey: short.key, login: "bob", prefix: "Lease" });
  expect.soft(await countDismissedThreads("alice"), "alice's dismissed threads").toBe(5_000);
  expect.soft(await countDismissedThreads("bob"), "bob's dismissed threads").toBe(250);
  await expectEmptyInbox("alice");
  await expectEmptyInbox("bob");

  const alice = await asUser(browser, "alice");
  const bob = await asUser(browser, "bob");
  try {
    const page = await timedPage(alice);
    const bobPage = await timedPage(bob);
    // Each pair loads both lists, one load at a time, and the pairs alternate which list goes first,
    // so drift over the run and a load's place in its pair fall on both lists alike.
    const many: Opening[] = [];
    const few: Opening[] = [];
    for (let pair = 0; pair < WARMUP_PAIRS + COUNTED_PAIRS; pair += 1) {
      if (pair % 2 === 0) {
        many.push(await openDismissed(page));
        few.push(await openDismissed(bobPage));
      } else {
        few.push(await openDismissed(bobPage));
        many.push(await openDismissed(page));
      }
    }
    await bobPage.close();

    const manyMedian = median(many.slice(WARMUP_PAIRS).map(({ ms }) => ms));
    const fewMedian = median(few.slice(WARMUP_PAIRS).map(({ ms }) => ms));
    const report = [
      readingsLine("5,000 dismissed", many.slice(WARMUP_PAIRS), many.slice(0, WARMUP_PAIRS)),
      readingsLine("250 dismissed", few.slice(WARMUP_PAIRS), few.slice(0, WARMUP_PAIRS)),
      `ratio of the medians ${(manyMedian / fewMedian).toFixed(3)}, at most ${SLOWER_AT_MOST}`,
    ].join("\n");
    console.log(report);
    await testInfo.attach("dismissed-window-timings", { body: report, contentType: "text/plain" });

    expect(
      manyMedian,
      `the first row's median with 5,000 dismissed (${manyMedian.toFixed(1)} ms) is at most ${SLOWER_AT_MOST} times the median with 250 (${fewMedian.toFixed(1)} ms)`
    ).toBeLessThanOrEqual(SLOWER_AT_MOST * fewMedian);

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

    // The end of the loaded rows reads the first cursor once and loads 400 rows.
    const second = page.waitForResponse((response) => isDismissedPage(response, opened.cursor));
    await box.evaluate((scroller) => {
      scroller.scrollTop = scroller.scrollHeight;
    });
    const secondAnswer = (await (await second).json()) as MyRepliesResponse;
    await expect.poll(async () => (await readWindow(box)).loaded).toBe(400);
    expect(nextPages).toEqual([opened.cursor]);

    // Focusing Show more brings the end of the list into view, loading another page. Enter on
    // that same button then reads from the cursor the last page answered.
    const more = box.locator('[data-inbox-show-more="dismissed"]');
    const third = page.waitForResponse((response) =>
      isDismissedPage(response, secondAnswer.next_cursor ?? undefined)
    );
    await more.focus();
    const thirdAnswer = (await (await third).json()) as MyRepliesResponse;
    await expect.poll(async () => (await readWindow(box)).loaded).toBe(600);
    await expect(more).toHaveText("Show 200 more");
    const fourth = page.waitForResponse((response) =>
      isDismissedPage(response, thirdAnswer.next_cursor ?? undefined)
    );
    await page.keyboard.press("Enter");
    await fourth;
    await expect.poll(async () => (await readWindow(box)).loaded).toBe(800);
    expect(nextPages).toEqual([opened.cursor, secondAnswer.next_cursor, thirdAnswer.next_cursor]);

    // `j` from the first row to the 30th: the selected row is drawn and in view at each step.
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
    await chooseShow(page, "Inbox");
    await expect(row(page, back)).toBeVisible();
  } finally {
    await bob.close();
    await alice.close();
  }
});
