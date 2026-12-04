/** Isolation and variant separation of snapshotted corpora across rows on one stack
 *  (`e2e/corpus-snapshot.ts`):
 *  - a write a row makes after restoring the review corpus is gone in the next row that restores
 *    it, and an activity feed read at the same `(created_at, last_seq)` is not served the earlier
 *    row's cached bytes (`forgetListAnswers`);
 *  - `seedThreads()` and `seedThreads({ resolved: true })` keep distinct snapshots on one stack,
 *    each holding its own records and none of the other's;
 *  - `seedAskToday(holds)` restores across two rows on one stack without keeping the first row's
 *    answer, keeping the reader's unread reply thread and the pictured ask block;
 *  - `seedWholeIssue()` restores across two rows on one stack with all six Verification check
 *    states intact and without keeping the first row's write, and falls back to the API seed when
 *    a restored check state differs.
 *
 *  Each pair runs in `serial` mode so Playwright places it together on one worker and runs the
 *  second row right after the first (`e2e/shard-reporter.ts` keeps a `serial` describe on one
 *  leg). */
import { blockNodeId, checkStanding } from "../web/src/features/issue-page/statement-rules";
import {
  answerAsk,
  createIssueArtifact,
  getArtifact,
  getAsk,
  getIssueResults,
  issueStatus,
  listMyReplies,
  recordCheckResult,
} from "./api";
import { dropCorpus, lastCorpusOutcome, snapshotCopyOf } from "./corpus-snapshot";
import {
  ASK_TODAY,
  type AskTodaySeed,
  askTodayCorpusKey,
  type MainHolds,
  mainHolds,
  seedAskToday,
} from "./dashboard-seed";
import { documentEditor } from "./editor";
import { expectTimeout } from "./expect-timeout";
import { seedWholeIssue, WHOLE_ISSUE_CORPUS_KEY, type WholeIssueSeed } from "./issue-layout-seed";
import { HEAD_SHA, wantedState } from "./issue-layout-seed-support";
import { checkStateOf } from "./issue-layout-seed-text";
import { onDesktopIssuePage, viewportAt } from "./issue-page";
import { openPreset } from "./issue-page-i";
import {
  expectRowsDrawn,
  loadThreads,
  pickChoice,
  seedThreads,
  threadRow,
  threadsCorpusKey,
  threadsList,
} from "./issue-page-threads";
import { asRecorder, verificationCardBoxes, verificationCards } from "./issue-page-v";
import { sql } from "./psql";
import { REVIEW_CORPUS_KEY, seedReviewRoutes } from "./review-seed";
import { resetDatabase, sqlLiteral } from "./seed";
import { expect, type Page, test } from "./test";
import { withAlice } from "./users";

const firstArtifact = "snapshot-isolation-first.md";
const secondArtifact = "snapshot-isolation-second.md";

/**
 * The corpus of `key` that `seed` writes, put back from its snapshot: each snapshot `drop` names
 * is dropped first, then the corpus is asked for, and where that call seeded and snapshotted it
 * (a worker with no snapshot of `key` yet), the database is reset and the corpus asked for again,
 * so the row itself writes into a restored corpus and leaves the snapshot in place for the next
 * row. Fails unless the last call restored it.
 */
async function restoredCorpus<Seed>(
  key: string,
  seed: () => Promise<Seed>,
  drop: readonly string[] = []
): Promise<Seed> {
  for (const dropped of drop) await dropCorpus(dropped);
  let seeded = await seed();
  if (lastCorpusOutcome(key) === "seeded") {
    await resetDatabase();
    seeded = await seed();
  }
  expect(lastCorpusOutcome(key)).toBe("restored");
  return seeded;
}

test.describe("corpus snapshot isolation", () => {
  test.describe.configure({ mode: "serial" });

  // SLOW(>=2s): seeds the review corpus when this worker has no snapshot yet, restores it after a
  // reset, writes an artifact and loads the Activity tab.
  test("a write made after a restored review corpus lands in the restored issue's feed", async ({
    browser,
  }) => {
    // Drop any snapshot an earlier spec on this worker left behind so this pair runs on a fresh
    // snapshot and cannot expire between the two rows (review's maxAgeMs is 60 s).
    const seed = await restoredCorpus(
      REVIEW_CORPUS_KEY,
      () => seedReviewRoutes({ boundMs: expectTimeout }),
      [REVIEW_CORPUS_KEY]
    );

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

/** Fails unless the reader's unread replies on `seed.key` list the reply thread
 *  `seed.records.thread`: the read the seed itself waits on (`awaitUnread`,
 *  `e2e/dashboard-seed.ts`). A row reads it before it opens any page, since the thread's card on
 *  the Dashboard marks the thread read once it is on screen (`useMarkThreadRead`). */
async function expectUnreadReplyThread(seed: AskTodaySeed): Promise<void> {
  const unread = (await listMyReplies({ issue: seed.key, state: "unread" })).rows ?? [];
  expect(
    unread.map((row) => row.thread_id),
    `${seed.key}'s unread replies do not list the reply thread ${seed.records.thread}`
  ).toContain(seed.records.thread);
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
    // Drop both variants' snapshots an earlier spec on this worker may hold so the pair runs on
    // fresh ones and neither expires before the second row restores.
    const seed = await restoredCorpus(key, () => seedThreads(), [
      key,
      threadsCorpusKey({ resolved: true }),
    ]);
    expect(seed.asks.resolved).toBeNull();
    plainIssue = seed.key;
    plainRemark = seed.comments.remark;

    await onDesktopIssuePage(browser, async (page) => {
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
    const seed = await restoredCorpus(key, () => seedThreads({ resolved: true }));
    expect(seed.asks.resolved).not.toBeNull();
    expect(seed.key).not.toBe(plainIssue);
    expect(seed.comments.remark).not.toBe(plainRemark);

    // The plain variant's issue from the row before is absent once this variant is restored.
    expect(await issueStatus(plainIssue)).toBe(404);

    await onDesktopIssuePage(browser, async (page) => {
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
  // after a reset, reads the reader's unread reply thread and the pictured ask block, and answers
  // an open ask.
  test("the ask-today corpus restores with the reader's unread reply thread and the pictured ask block", async ({
    browser,
  }) => {
    if (holds === undefined) throw new Error("The server probe did not run");
    const probed = holds;
    const key = askTodayCorpusKey(probed);
    // Drop any snapshot an earlier spec on this worker left behind so this pair runs on a fresh
    // snapshot and cannot expire between the two rows.
    const seed = await restoredCorpus(key, () => seedAskToday(probed), [key]);
    await expectUnreadReplyThread(seed);

    await withAlice(browser, async (page) => {
      await page.setViewportSize(viewportAt(1440));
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
  // first row's answer is gone, the reader's reply thread is unread and the picture still draws.
  test("the next row on the same stack restores the ask-today corpus again without the first row's answer", async ({
    browser,
  }) => {
    if (holds === undefined) throw new Error("The server probe did not run");
    const key = askTodayCorpusKey(holds);
    const seed = await seedAskToday(holds);
    expect(lastCorpusOutcome(key)).toBe("restored");
    expect((await getAsk(seed.asks.inWords)).ask.state).toBe("open");
    await expectUnreadReplyThread(seed);

    await withAlice(browser, async (page) => {
      await page.setViewportSize(viewportAt(1440));
      await expectPicturedAskBlock(page, seed);
    });
  });
});

/** Opens the Verification view of `seed.key` and asserts that all six checks stand in the states
 *  `seedWholeIssue` seeds them in (`e2e/issue-layout-seed-text.ts`). */
async function expectWholeIssueCheckStates(page: Page, seed: WholeIssueSeed): Promise<void> {
  const verificationSlug = (await getArtifact(seed.verificationArtifactId)).slug;
  const expected = Object.fromEntries(
    seed.checks.all.map((block, index) => [
      blockNodeId(verificationSlug, block),
      wantedState(checkStateOf(index + 1), false),
    ])
  );
  await openPreset(page, seed.key, "verification");
  await expect
    .poll(() => verificationCardBoxes(page).count(), {
      message: "the Verification view draws no statement",
    })
    .toBeGreaterThan(0);
  await expect
    .poll(async () => {
      const checks = (await verificationCards(page)).flatMap((card) => card.checks);
      return Object.fromEntries(checks.map((check) => [check.id, check.state]));
    })
    .toEqual(expected);
}

test.describe("whole-issue corpus restore", () => {
  test.describe.configure({ mode: "serial" });

  // SLOW(>=2s): seeds the whole-issue corpus fresh on this worker, restores it after a reset,
  // reads the Verification view's six check states, and records a failing result on check 1.
  test("the whole-issue corpus restores with the Verification view's six check states", async ({
    browser,
  }) => {
    // Drop any snapshot an earlier spec on this worker left behind so this group runs on a fresh
    // snapshot and cannot expire before the following rows restore it.
    const seed = await restoredCorpus(WHOLE_ISSUE_CORPUS_KEY, seedWholeIssue, [
      WHOLE_ISSUE_CORPUS_KEY,
    ]);

    await onDesktopIssuePage(browser, async (page) => {
      await expectWholeIssueCheckStates(page, seed);
    });

    await recordCheckResult(
      seed.key,
      {
        check: seed.checks.passed,
        commit: HEAD_SHA,
        failed: 1,
        negative_control: "Removed the row's state and the run failed.",
        observed: "1 failed in the first restore row",
        role: "tester",
        run: "bun run e2e -- e2e/corpus-snapshot.e2e.ts",
        surface: "browser",
        verdict: "fail",
      },
      asRecorder
    );
    const afterWrite = (await getIssueResults(seed.key)).checks?.find(
      (check) => check.block_id === seed.checks.passed
    );
    expect(afterWrite?.results?.length).toBe(2);
    expect(afterWrite ? checkStanding(afterWrite).state : undefined).toBe("failed");
  });

  // SLOW(>=2s): restores the whole-issue corpus a second time on the same stack and reads that the
  // first row's check result is gone and all six check states stand as seeded.
  test("the next row on the same stack restores the whole-issue corpus without the first row's write", async ({
    browser,
  }) => {
    const seed = await seedWholeIssue();
    expect(lastCorpusOutcome(WHOLE_ISSUE_CORPUS_KEY)).toBe("restored");

    const restoredPassed = (await getIssueResults(seed.key)).checks?.find(
      (check) => check.block_id === seed.checks.passed
    );
    expect(restoredPassed?.results?.length).toBe(1);

    await onDesktopIssuePage(browser, async (page) => {
      await expectWholeIssueCheckStates(page, seed);
    });
  });

  // SLOW(>=2s): tampers with the held snapshot's `branch_commits` copy so the restored check 6
  // reads out of date, proving the guard fails and `seedWholeIssue` falls back to the API seed
  // with all six check states right.
  test("a restored whole-issue corpus whose check state differs falls back to the API seed", async ({
    browser,
  }) => {
    if (lastCorpusOutcome(WHOLE_ISSUE_CORPUS_KEY) === undefined) {
      await dropCorpus(WHOLE_ISSUE_CORPUS_KEY);
      await seedWholeIssue();
      await resetDatabase();
    }
    const branchCommitsCopy = await snapshotCopyOf(WHOLE_ISSUE_CORPUS_KEY, "branch_commits");
    expect(branchCommitsCopy).toBeDefined();
    const changed = await sql(
      `WITH updated AS (
         UPDATE ${branchCommitsCopy}
            SET on_branch = false, checked_at = now()
          WHERE sha = ${sqlLiteral(HEAD_SHA)}
         RETURNING 1
       ) SELECT count(*) FROM updated`
    );
    expect(changed).toBe("1");

    const seed = await seedWholeIssue();
    expect(lastCorpusOutcome(WHOLE_ISSUE_CORPUS_KEY)).toBe("reseeded");

    await onDesktopIssuePage(browser, async (page) => {
      await expectWholeIssueCheckStates(page, seed);
    });
  });
});
