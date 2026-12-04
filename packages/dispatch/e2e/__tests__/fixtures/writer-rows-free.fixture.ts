/** Three of the six rows of `writer-rows.config.ts`, each a unit of its own, so the placement may
 *  put each on either leg; the third is skipped, which Playwright still lists, and still hands the
 *  leg it is placed on. The rows do nothing.
 *
 * Its name ends `.fixture.ts` and not `.e2e.ts` so the suite's own config never runs it (see
 * `no-browser-row.fixture.ts`), and `bun test` collects only `*.test.ts`.
 */
import { test } from "@playwright/test";

test("free row 1", () => {});

test("free row 2", () => {});

test.skip("a skipped row", () => {});
