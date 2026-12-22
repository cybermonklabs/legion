/** One seed for the rows of a `describe` block that only read it.
 *
 *  By default every row of the real-stack suite empties the database and seeds what it reads
 *  (`freshDatabase`, e2e/test.ts). Where a block's rows read one corpus and none of them writes to
 *  it, that seed is the same write in every row: `seedReviewRoutes` alone is 133 writes, and the
 *  accessibility rows paid it 31 times a run. Called inside a `test.describe`, `seedOncePerBlock`
 *  seeds once for the block instead:
 *
 *  - The block runs in `default` mode. In a fully parallel project (every project of
 *    e2e/playwright.config.ts) Playwright runs a `beforeAll` once for each row, since each row may
 *    run in a worker of its own; in `default` mode the block's rows run in order in one worker,
 *    which runs the hook once before the first of them. A row that fails ends its worker, and the
 *    rows after it run in a new worker, whose hook resets and seeds again; no row is skipped. The
 *    shard split keeps the block on one machine (e2e/shard-split.ts).
 *  - The block overrides `freshDatabase` with a fixture that resets nothing, and the hook empties
 *    the database (`resetDatabase`) once before it seeds.
 *  - Each row still opens a browser context and a page of its own. What the rows share is the
 *    database the seed wrote, never a page.
 *
 *  A row that writes to the seed changes what every later row of the block reads, so a block
 *  holds only rows that write nothing to it. Each of its rows guards its page with the guard on a
 *  shared corpus (`guardBlockSeed`; `guardCorpus`, e2e/corpus-guard.ts), which stops each write
 *  the page sends over HTTP, a document socket or the live socket before it reaches the seed, and
 *  fails on any it stopped (`expectSeedKept`). A row that writes keeps a seed of its own, outside
 *  any such block. */

import { type CorpusWrites, guardCorpus } from "./corpus-guard";
import { resetDatabase } from "./reset";
import type { SeededReadMarks } from "./review-routes";
import { expect, type Page, test } from "./test";

/** Seeds once for the rows of the `describe` it is called in, and answers a reader of the seed's
 *  value, which throws where a row reads it before the block's hook ran. */
export function seedOncePerBlock<T>(seed: () => Promise<T>): () => T {
  test.describe.configure({ mode: "default" });
  test.use({
    // Playwright refuses a first argument that is not a destructuring pattern.
    // biome-ignore lint/correctness/noEmptyPattern: the override takes no fixture.
    freshDatabase: async ({}, use) => {
      await use(undefined);
    },
  });
  let seeded: { readonly value: T } | undefined;
  test.beforeAll(async () => {
    await resetDatabase();
    seeded = { value: await seed() };
  });
  return () => {
    if (seeded === undefined) {
      throw new Error("seedOncePerBlock: a row read the seed before the block's hook wrote it");
    }
    return seeded.value;
  };
}

/** Installs the guard on a shared corpus on `page`, before its first load, for a row of a block
 *  seeded once: each write the page sends is stopped and recorded but a read mark exactly as
 *  `seeded` holds it, and every live view the page subscribes passes, as it does for any reader of
 *  the seed (the visual rows' guard passes only the views of its shot list instead). */
export function guardBlockSeed(page: Page, seeded: SeededReadMarks): Promise<CorpusWrites> {
  return guardCorpus(page, seeded, () => true);
}

/** Fails unless the guard stopped no write of the row's page: a row of a block seeded once writes
 *  nothing the block's later rows read. */
export function expectSeedKept(writes: CorpusWrites): void {
  expect(
    writes.stopped,
    "the writes this row's page sent to the seed every row of its block reads, which the guard " +
      "stopped (guardBlockSeed, e2e/block-seed.ts): a page of such a block must draw without " +
      "writing, and a read mark it writes as it draws belongs in the seed (isSeededReadMark, " +
      "e2e/corpus-guard.ts)"
  ).toEqual([]);
}
