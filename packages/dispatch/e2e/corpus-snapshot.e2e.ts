/** Isolation and variant separation of snapshotted corpora across rows on one stack
 *  (`e2e/corpus-snapshot.ts`):
 *  - a write a row makes after restoring the review corpus is gone in the next row that restores
 *    it, and an activity feed read at the same `(created_at, last_seq)` is not served the earlier
 *    row's cached bytes (`forgetListAnswers`);
 *  - `seedThreads()` and `seedThreads({ resolved: true })` keep distinct snapshots on one stack,
 *    each holding its own records and none of the other's;
 *  - `seedAskToday(holds)` restores across two rows on one stack without keeping the first row's
 *    answer, keeping Dashboard's reply-thread card and the pictured ask block.
 *
 *  Each pair runs in `serial` mode so Playwright places it together on one worker and runs the
 *  second row right after the first (`e2e/shard-reporter.ts` keeps a `serial` describe on one
 *  leg). */
import { presetPath } from "../web/src/features/issue-page/issue-address";
import { answerAsk, baseUrl, createIssueArtifact, getAsk, userHeaders } from "./api";
import { lastCorpusOutcome } from "./corpus-snapshot";
import {
  ASK_TODAY,
  type AskTodaySeed,
  askTodayCorpusKey,
  type MainHolds,
  mainHolds,
  seedAskToday,
} from "./dashboard-seed";
import { countOf, nextFive, waitingOf } from "./dashboard-support";
import { documentEditor } from "./editor";
import { expectTimeout } from "./expect-timeout";
import { viewportAt } from "./issue-page";
import { withIssuePage } from "./issue-page-option";
import {
  expectRowsDrawn,
  loadThreads,
  pickChoice,
  seedThreads,
  threadRow,
  threadsCorpusKey,
  threadsList,
} from "./issue-page-threads";
import { REVIEW_CORPUS_KEY, seedReviewRoutes } from "./review-seed";
import { resetDatabase } from "./seed";
import { type Browser, expect, type Page, test } from "./test";
import { asUser, withAlice } from "./users";

const firstArtifact = "snapshot-isolation-first.md";
const secondArtifact = "snapshot-isolation-second.md";

test.describe("corpus snapshot isolation", () => {
  test.describe.configure({ mode: "serial" });

  // SLOW(>=2s): seeds the review corpus when this worker has no snapshot yet, restores it after a
  // reset, writes an artifact and loads the Activity tab.
  test("a write made after a restored review corpus lands in the restored issue's feed", async ({
    browser,
  }) => {
    let seed = await seedReviewRoutes({ boundMs: expectTimeout });
    // On a fresh worker the first call seeds and snapshots; reset and call again so this row
    // itself writes into a restored corpus and leaves the snapshot in place for the next row.
    if (lastCorpusOutcome(REVIEW_CORPUS_KEY) === "seeded") {
      await resetDatabase();
      seed = await seedReviewRoutes({ boundMs: expectTimeout });
    }
    expect(lastCorpusOutcome(REVIEW_CORPUS_KEY)).toBe("restored");

    await createIssueArtifact(seed.issue, {
      content: "# First isolation row\n\nThis document belongs to the first row alone.\n",
      name: firstArtifact,
    });

    await withAlice(browser, async (page) => {
      await page.goto(`/issues/${seed.issue}/activity`);
      const rows = page.getByRole("list", { name: "Issue activity" }).getByRole("listitem");
      await expect(rows.filter({ hasText: `added ${firstArtifact}` })).toHaveCount(1);
      await expect(rows.filter({ hasText: "added requirements.md" })).toHaveCount(1);
    });
  });

  // SLOW(>=2s): restores the review corpus again, writes another artifact at the same event
  // sequence and loads the Activity tab.
  test("the next row on the same stack restores the review corpus without the first row's write", async ({
    browser,
  }) => {
    const seed = await seedReviewRoutes({ boundMs: expectTimeout });
    expect(lastCorpusOutcome(REVIEW_CORPUS_KEY)).toBe("restored");

    // Adding one artifact moves the restored issue's `last_seq` to the same sequence the first row
    // reached, with the same `created_at`, so reading the Activity tab here proves both that the
    // first row's write is gone and that `listAnswers` forgot the feed the first row warmed.
    await createIssueArtifact(seed.issue, {
      content: "# Second isolation row\n\nThis document belongs to the second row alone.\n",
      name: secondArtifact,
    });

    await withAlice(browser, async (page) => {
      await page.goto(`/issues/${seed.issue}/activity`);
      const rows = page.getByRole("list", { name: "Issue activity" }).getByRole("listitem");
      await expect(rows.filter({ hasText: `added ${secondArtifact}` })).toHaveCount(1);
      await expect(rows.filter({ hasText: `added ${firstArtifact}` })).toHaveCount(0);
      await expect(rows.filter({ hasText: "added requirements.md" })).toHaveCount(1);
    });
  });
});
/** Opens a desktop page signed in as alice with the new issue page turned on, and closes her
 *  context once `check` returns. */
async function withThreadsPage(
  browser: Browser,
  check: (page: Page) => Promise<void>
): Promise<void> {
  const context = await asUser(browser, "alice");
  try {
    await withIssuePage(context, "alice");
    const page = await context.newPage();
    await page.setViewportSize(viewportAt(1440));
    await check(page);
  } finally {
    await context.close();
  }
}

/** Opens today's Dashboard for `seed.key` and asserts that the unread reply-thread card
 *  (`seed.records.thread`) is drawn under Waiting on you, as `e2e/ask-body-today.e2e.ts` reads
 *  it. */
async function expectDashboardReplyThreadCard(page: Page, seed: AskTodaySeed): Promise<void> {
  await page.goto(presetPath(seed.key, "dashboard"));
  const waiting = waitingOf(page.locator("#issue-dashboard-panel"));
  const count = countOf(waiting);
  await expect(count).toHaveText(/^\d+$/);
  const total = Number(await count.innerText());
  for (let drawn = 5; drawn < total; drawn += 5) await nextFive(waiting).click();
  const card = waiting.getByTestId(`dashboard-item-thread-${seed.records.thread}`);
  await expect(card).toBeVisible();
  await expect(card.locator("[data-ask-body]")).toHaveCount(1);
  await expect(card).toContainText("Which orders work for the next batch?");
  await expect(card).toContainText(seed.plannerName);
}

/** Opens the spec's pictured ask block and asserts that the uploaded image (`rollout.png`) is
 *  drawn with decoded bytes after the reset and restore. */
async function expectPicturedAskBlock(page: Page, seed: AskTodaySeed): Promise<void> {
  await page.goto(seed.blockPath);
  const frame = documentEditor(page).locator(`[data-dispatch-ask-block="${ASK_TODAY.blockId}"]`);
  const picture = frame.getByRole("img", { name: ASK_TODAY.picture });
  await expect(picture).toBeVisible();
  await expect
    .poll(() =>
      picture.evaluate(
        (node) => node instanceof HTMLImageElement && node.complete && node.naturalWidth > 0
      )
    )
    .toBe(true);
}

test.describe("threads corpus variants", () => {
  test.describe.configure({ mode: "serial" });

  let plainIssue = "";
  let plainRemark = "";

  // SLOW(>=2s): seeds the plain threads corpus when this worker has no snapshot yet, restores it
  // after a reset, and reads Waiting on me in the Threads view.
  test("seedThreads() restores its own records without the resolved question", async ({
    browser,
  }) => {
    const key = threadsCorpusKey();
    let seed = await seedThreads();
    if (lastCorpusOutcome(key) === "seeded") {
      await resetDatabase();
      seed = await seedThreads();
    }
    expect(lastCorpusOutcome(key)).toBe("restored");
    expect(seed.asks.resolved).toBeNull();
    plainIssue = seed.key;
    plainRemark = seed.comments.remark;

    await withThreadsPage(browser, async (page) => {
      await loadThreads(page, seed.key);
      await expectRowsDrawn(page, "All");
      await pickChoice(page, "waiting");
      await expect(threadRow(page, seed.comments.remark)).toBeVisible();
      await expect(threadsList(page)).not.toContainText(
        "Does a resolved question keep its place in Waiting on me?"
      );
    });
  });

  // SLOW(>=2s): seeds the resolved-question variant on the same stack, restores it after a reset,
  // and reads that it holds the resolved question and none of the plain variant's records.
  test("seedThreads({ resolved: true }) on the same stack holds the resolved question and none of the plain variant's records", async ({
    browser,
  }) => {
    const key = threadsCorpusKey({ resolved: true });
    let seed = await seedThreads({ resolved: true });
    if (lastCorpusOutcome(key) === "seeded") {
      await resetDatabase();
      seed = await seedThreads({ resolved: true });
    }
    expect(lastCorpusOutcome(key)).toBe("restored");
    expect(seed.asks.resolved).not.toBeNull();
    expect(seed.key).not.toBe(plainIssue);
    expect(seed.comments.remark).not.toBe(plainRemark);

    // The plain variant's issue from the row before is absent once this variant is restored.
    const plainRead = await fetch(new URL(`/api/v1/issues/${plainIssue}`, baseUrl), {
      headers: await userHeaders("alice"),
    });
    expect(plainRead.status).toBe(404);

    await withThreadsPage(browser, async (page) => {
      await loadThreads(page, seed.key);
      await expectRowsDrawn(page, "All");
      await pickChoice(page, "waiting");
      await expect(threadRow(page, seed.asks.resolved ?? "")).toBeVisible();
      await expect(threadRow(page, seed.comments.remark)).toBeVisible();
      await expect(threadRow(page, plainRemark)).toHaveCount(0);
    });
  });
});

test.describe("ask-today corpus restore", () => {
  test.describe.configure({ mode: "serial" });

  let holds: MainHolds | undefined;
  test.beforeAll(async () => {
    holds = await mainHolds();
  });

  // SLOW(>=2s): seeds the ask-today corpus when this worker has no snapshot yet, restores it
  // after a reset, reads Dashboard's reply-thread card and the pictured ask block, and answers an
  // open ask.
  test("the ask-today corpus restores with Dashboard's reply-thread card and the pictured ask block", async ({
    browser,
  }) => {
    if (holds === undefined) throw new Error("The server probe did not run");
    const key = askTodayCorpusKey(holds);
    let seed = await seedAskToday(holds);
    if (lastCorpusOutcome(key) === "seeded") {
      await resetDatabase();
      seed = await seedAskToday(holds);
    }
    expect(lastCorpusOutcome(key)).toBe("restored");

    await withAlice(browser, async (page) => {
      await page.setViewportSize(viewportAt(1440));
      await expectDashboardReplyThreadCard(page, seed);
      await expectPicturedAskBlock(page, seed);
    });

    await answerAsk(seed.asks.inWords, {
      expected_edited_at: null,
      selected: [],
      text: "Answered in the first restore row.",
    });
    expect((await getAsk(seed.asks.inWords)).ask.state).toBe("answered");
  });

  // SLOW(>=2s): restores the ask-today corpus a second time on the same stack and reads that the
  // first row's answer is gone and Dashboard's reply-thread card and picture still draw.
  test("the next row on the same stack restores the ask-today corpus again without the first row's answer", async ({
    browser,
  }) => {
    if (holds === undefined) throw new Error("The server probe did not run");
    const key = askTodayCorpusKey(holds);
    const seed = await seedAskToday(holds);
    expect(lastCorpusOutcome(key)).toBe("restored");
    expect((await getAsk(seed.asks.inWords)).ask.state).toBe("open");

    await withAlice(browser, async (page) => {
      await page.setViewportSize(viewportAt(1440));
      await expectDashboardReplyThreadCard(page, seed);
      await expectPicturedAskBlock(page, seed);
    });
  });
});
