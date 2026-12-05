/** The other three rows of `writer-rows.config.ts`, in a `serial` `describe`, which the placement
 *  keeps on one leg as one unit (`groupOf`, e2e/shard-reporter.ts). The rows do nothing.
 *
 * Its name ends `.fixture.ts` and not `.e2e.ts` so the suite's own config never runs it (see
 * `no-browser-row.fixture.ts`), and `bun test` collects only `*.test.ts`.
 */
import { test } from "@playwright/test";

test.describe
  .serial("serial rows", () => {
    for (const row of [1, 2, 3]) {
      test(`serial row ${row}`, () => {});
    }
  });
