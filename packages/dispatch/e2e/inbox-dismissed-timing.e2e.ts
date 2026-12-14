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
import { sql } from "./psql";
import { median } from "./shard-split";
import { type BrowserContext, expect, type Page, test } from "./test";
import { asUser } from "./users";

/** Run on one worker in `chromium-alone` so the two medians measure the page, not other tests. */
const SLOWER_AT_MOST = 1.25;
/** Pairs loaded before the counted ones and left out of both medians: on CI's runners the first
 *  loads of each list run slower than the loads after them. */
const WARMUP_PAIRS = 6;
/** Pairs whose loads the two medians are taken over. Both counts are even, so each list goes first
 *  in as many pairs as it goes second. */
const COUNTED_PAIRS = 32;

/** Start and end, in ms from navigation, of each read the first row can wait on, from the page's
 *  own resource timings, so a reading that grew shows which read grew with it: the landing a cold
 *  load reads, and the reads the page falls back to where the landing fails; null for a read with
 *  no finished resource timing when the load is read. */
type ReadTimes = Readonly<
  Record<"landing" | "whoami" | "inbox" | "dismissed", readonly [number, number] | null>
>;

/** One timed load of one list. */
interface Reading {
  readonly list: "5,000" | "250";
  readonly opening: Opening;
  readonly pair: number;
  readonly reads: ReadTimes;
  readonly second: boolean;
}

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

function readTimes(page: Page): Promise<ReadTimes> {
  return page.evaluate(() => {
    const entries = performance
      .getEntriesByType("resource")
      .filter((entry) => entry instanceof PerformanceResourceTiming);
    const ran = (matches: (url: URL) => boolean): [number, number] | null => {
      const entry = entries.find((each) => matches(new URL(each.name)));
      return entry === undefined ? null : [entry.startTime, entry.responseEnd];
    };
    return {
      dismissed: ran(
        (url) =>
          url.pathname === "/api/v1/me/replies" &&
          url.searchParams.get("state") === "dismissed" &&
          !url.searchParams.has("cursor")
      ),
      inbox: ran((url) => url.pathname === "/api/v1/inbox"),
      landing: ran((url) => url.pathname === "/api/v1/landing"),
      whoami: ran((url) => url.pathname === "/auth/whoami"),
    };
  });
}

function countedOf(readings: readonly Reading[], list: Reading["list"]): Reading[] {
  return readings.filter((reading) => reading.list === list && reading.pair >= WARMUP_PAIRS);
}

/** One list's line of the report: its counted loads, their first pages, then its warm-ups. */
function listLine(readings: readonly Reading[], list: Reading["list"]): string {
  const counted = countedOf(readings, list);
  const warmups = readings.filter(
    (reading) => reading.list === list && reading.pair < WARMUP_PAIRS
  );
  const times = (of: readonly Reading[]) =>
    of.map(({ opening }) => opening.ms.toFixed(1)).join(", ");
  const middle = median(counted.map(({ opening }) => opening.ms));
  // A reading is a whole number of tenths of a millisecond, Chromium's clock step for a page that is
  // not cross-origin isolated, so the median of an even count is exact at two places and a reader
  // can recompute it from the readings listed.
  return `${list} dismissed: median ${middle.toFixed(2)} ms to the first row over ${times(counted)}; first page ${counted
    .map(({ opening }) => opening.bytes)
    .join(", ")} bytes; warm-up ${times(warmups)}`;
}

function readingLine({ list, opening, pair, reads, second }: Reading): string {
  const span = (times: readonly [number, number] | null) =>
    times === null ? "none" : `${times[0].toFixed(1)}-${times[1].toFixed(1)}`;
  return `pair ${pair + 1}${pair < WARMUP_PAIRS ? " (warm-up)" : ""}, ${second ? "second" : "first"}: ${list} dismissed ${opening.ms.toFixed(1)} ms to the first row; landing ${span(reads.landing)}, whoami ${span(reads.whoami)}, Inbox asks ${span(reads.inbox)}, Dismissed page ${span(reads.dismissed)} ms`;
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
// SLOW(>=2s): 5,250 threads seeded and dismissed, 76 timed loads, three more pages and 30 selection steps.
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
  // Vacuumed and analyzed before the first load, so the planner reads both lists with statistics
  // that hold the seeded rows, and the seed's writes count toward no automatic vacuum or analyze.
  await sql("vacuum (analyze) comments, user_threads");

  const alice = await asUser(browser, "alice");
  const bob = await asUser(browser, "bob");
  try {
    const page = await timedPage(alice);
    const bobPage = await timedPage(bob);
    // Each pair loads both lists, one load at a time, and the pairs alternate which list goes first,
    // so drift over the run and a load's place in its pair fall on both lists alike.
    const readings: Reading[] = [];
    const lists: readonly (readonly [Reading["list"], Page])[] = [
      ["5,000", page],
      ["250", bobPage],
    ];
    const swapped = [...lists].reverse();
    for (let pair = 0; pair < WARMUP_PAIRS + COUNTED_PAIRS; pair += 1) {
      for (const [place, [list, target]] of (pair % 2 === 0 ? lists : swapped).entries()) {
        const opening = await openDismissed(target);
        readings.push({ list, opening, pair, reads: await readTimes(target), second: place === 1 });
        // Off the view at once, so its socket, timers and reading pane run through no other load.
        await target.goto("about:blank");
      }
    }
    await bobPage.close();

    const manyMedian = median(countedOf(readings, "5,000").map(({ opening }) => opening.ms));
    const fewMedian = median(countedOf(readings, "250").map(({ opening }) => opening.ms));
    const report = [
      listLine(readings, "5,000"),
      listLine(readings, "250"),
      `ratio of the medians ${manyMedian / fewMedian}, at most ${SLOWER_AT_MOST}`,
      ...readings.map(readingLine),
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
