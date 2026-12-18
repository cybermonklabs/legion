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
 *  holds only rows that write nothing to it, and each of its rows holds that it wrote nothing
 *  (`watchSeedWrites`, `expectNoSeedWrites`); a row that writes keeps a seed of its own, outside
 *  any such block. */

import { resetDatabase } from "./reset";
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

/** The methods that write (`WRITE_METHODS` in `web/src/api/client.ts`). */
const WRITE_METHODS: Record<string, true> = { DELETE: true, PATCH: true, POST: true, PUT: true };

/** A write the seed already holds, which a page may send again because sending it moves nothing:
 *  a read mark the seed wrote, for one. */
export type RepeatedWrite = (method: string, path: string, body: unknown) => boolean;

/** Records each write `page` sends to the API or the sign-in routes beside it from now on, but
 *  those `repeats` names. Call it before the page's first load; `expectNoSeedWrites` fails the
 *  row on any it recorded. */
export function watchSeedWrites(page: Page, repeats: RepeatedWrite = () => false): string[] {
  const writes: string[] = [];
  page.on("request", (request) => {
    if (WRITE_METHODS[request.method()] !== true) return;
    const path = new URL(request.url()).pathname;
    if (!path.startsWith("/api/") && !path.startsWith("/auth/")) return;
    let body: unknown;
    try {
      body = request.postDataJSON();
    } catch {
      body = undefined;
    }
    if (repeats(request.method(), path, body)) return;
    writes.push(`${request.method()} ${path}`);
  });
  return writes;
}

/** Fails unless the row's page sent no write `watchSeedWrites` recorded: a row of a block seeded
 *  once writes nothing the block's later rows read. */
export function expectNoSeedWrites(writes: readonly string[]): void {
  expect(
    writes,
    "the writes this row's page sent to the seed every row of its block reads (e2e/block-seed.ts)"
  ).toEqual([]);
}
