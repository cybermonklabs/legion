/** `bun e2e/visual-seed.ts <path>`: empties this stack's database, writes the review corpus into
 *  it, and saves the ids that corpus made as JSON at `<path>`.
 *
 *  It runs on the HOST, under `bun`, inside the stack `e2e/harness-up.ts` started: `e2e/seed.ts`
 *  and `e2e/delivery-seed.ts` reach the `psql` binary (`e2e/psql.ts`), and the pinned Playwright
 *  image carries none. The container that takes the shots reads this file instead of seeding -
 *  `DISPATCH_E2E_VISUAL_SEED` names it there - so the visual specs import nothing that reaches
 *  `./psql`. `e2e/visual-run.sh` is what runs the two halves in order.
 *
 *  One seed serves the whole run: the rows of `e2e/visual.e2e.ts` reset nothing and seed
 *  nothing, so the corpus every baseline was taken against is the corpus this entry wrote
 *  once.
 *
 *  ONE DAY. Every row it writes, `seededAt`, and the date each row's page shows must fall on one
 *  day of `VISUAL_TIME_ZONE`.
 *  Both visual projects draw their pages in that zone (`e2e/visual-day.ts`).
 *  Each row holds its page's date `PAGE_CLOCK_LEAD_MS` after the write ends.
 *  If the span from the write's start to that instant crosses into the next day, this seed waits
 *  until that day starts and writes the corpus again once.
 *  The seed takes seconds, so a second crossing fails the seed by name. */
import { writeFileSync } from "node:fs";

import { sql } from "./psql";
import type { ReviewSeed, VisualSeed } from "./review-routes";
import { seedReviewRoutes } from "./review-seed";
import { resetDatabase } from "./seed";
import { calendarDay, dayCrossing, PAGE_CLOCK_LEAD_MS, VISUAL_TIME_ZONE } from "./visual-day";

const path = process.argv[2];
if (path === undefined) {
  console.error("usage: bun e2e/visual-seed.ts <path to write the seed JSON to>");
  process.exit(2);
}

// No Playwright row runs this seed, so no expect timeout applies; 15 s is far above the 230 ms
// the Inbox was read settling in (the sampler e2e/workspace.ts cites), so only a seed that does
// not settle fails it.
const seedBoundMs = 15_000;

interface CorpusWrite {
  /** The instant just before the database was emptied. */
  readonly start: Date;
  readonly seed: ReviewSeed;
  /** The instant the last of the corpus was written, which is `seededAt`. */
  readonly end: Date;
  /** The date every row's page holds: `PAGE_CLOCK_LEAD_MS` after `end` (e2e/visual.e2e.ts). */
  readonly pageDate: Date;
  /** The first instant of the next day of `VISUAL_TIME_ZONE`, when the span from `start` to
   *  `pageDate` crosses into it. */
  readonly crossing: Date | undefined;
}

/** Empties the database and writes the corpus as today. */
async function writeCorpus(): Promise<CorpusWrite> {
  const start = new Date();
  await resetDatabase();
  const seed = await seedReviewRoutes({ boundMs: seedBoundMs });
  const end = new Date();
  const pageDate = new Date(end.getTime() + PAGE_CLOCK_LEAD_MS);
  const crossing = dayCrossing(start, pageDate, VISUAL_TIME_ZONE);
  return { crossing, end, pageDate, seed, start };
}

/** The span a write and the pages that read it cover, as a sentence's clause. */
function spanOf(write: CorpusWrite): string {
  return (
    `from ${write.start.toISOString()} to ${write.end.toISOString()}, and each row's page holds ` +
    `its date at ${write.pageDate.toISOString()}, ${PAGE_CLOCK_LEAD_MS / 1000} s after the write`
  );
}

let corpus = await writeCorpus();
if (corpus.crossing !== undefined) {
  const midnight = corpus.crossing;
  console.error(
    `e2e/visual-seed.ts wrote the review corpus ${spanOf(corpus)}, which crosses ` +
      `${midnight.toISOString()}, where the next day of ${VISUAL_TIME_ZONE} starts: a page ` +
      `would head the corpus's rows "Yesterday". Waiting until ${midnight.toISOString()} to ` +
      "write the corpus again on that day."
  );
  // A wait on the computed instant the day turns, not on a span someone chose: the corpus is
  // written again only once its day has started. The loop keeps waiting should the timer end a
  // moment before the wall clock reaches that instant.
  while (Date.now() < midnight.getTime()) await Bun.sleep(midnight);
  corpus = await writeCorpus();
  if (corpus.crossing !== undefined) {
    console.error(
      `e2e/visual-seed.ts wrote the review corpus again ${spanOf(corpus)}, which still ` +
        `crosses ${corpus.crossing.toISOString()}, where the next day of ${VISUAL_TIME_ZONE} ` +
        "starts. A write that takes seconds cannot cross two days, so this seed stops here " +
        "rather than leave a page to head the corpus's rows with the wrong day."
    );
    process.exit(1);
  }
  console.error(
    `e2e/visual-seed.ts wrote the review corpus again ${spanOf(corpus)}, all on ` +
      `${calendarDay(corpus.start, VISUAL_TIME_ZONE)} in ${VISUAL_TIME_ZONE}.`
  );
}

// Refresh planner statistics before the visual rows start: the harness database starts from an
// unanalysed template, so without ANALYZE the ask backlink count inside GET /api/v1/inbox scans
// block tuples in a nested loop for 5 to 7 s per read until autovacuum catches up.
await sql("ANALYZE");

// A write that fails is the whole run's failure and not the container's: without this file every
// row of the visual spec skips itself, and the run would pass having compared nothing. So the
// message names the path and the status is non-zero.
try {
  // `seededAt` is what lets every row pin its page clock to a fixed moment just after this
  // corpus was written, so a relative label reads the same whatever the run's own pace
  // (e2e/visual.e2e.ts says why that matters, and why a mask does not do it). It is the end of
  // the last write, the instant the day check above counted the rows' pages from. Typed as
  // `VisualSeed`, which requires it, so the rows that read it never have to ask.
  const written: VisualSeed = { ...corpus.seed, seededAt: corpus.end.toISOString() };
  writeFileSync(path, `${JSON.stringify(written, null, 2)}\n`);
} catch (error) {
  console.error(`e2e/visual-seed.ts could not write the seed to ${path}: ${String(error)}`);
  process.exit(1);
}
console.error(`e2e/visual-seed.ts wrote the review corpus's ids to ${path}`);
