/** Isolation of a snapshotted corpus across two rows on one stack (`e2e/corpus-snapshot.ts`):
 *  a write a row makes after restoring the review corpus is gone in the next row that restores it,
 *  and an activity feed read at the same `(created_at, last_seq)` is not served the earlier row's
 *  cached bytes (`forgetListAnswers`).
 *
 *  The two rows run in `serial` mode so Playwright places them together on one worker and runs the
 *  second right after the first (`e2e/shard-reporter.ts` keeps a `serial` describe on one leg). */
import { createIssueArtifact } from "./api";
import { lastCorpusOutcome } from "./corpus-snapshot";
import { expectTimeout } from "./expect-timeout";
import { REVIEW_CORPUS_KEY, seedReviewRoutes } from "./review-seed";
import { resetDatabase } from "./seed";
import { expect, test } from "./test";
import { withAlice } from "./users";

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
