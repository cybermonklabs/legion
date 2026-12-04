/** Job: Give no-browser-rows.test.ts a row callback declared in another module, which its scan
 *  follows an import to read. It is the callback of `cross-file-row-shape.fixture.ts`'s planted
 *  row, and of the row `row-callees.fixture.ts` declares with the title-first form of `test.fail`
 *  (the other title-first rows there pass a body the scan does not resolve). It binds no
 *  fixture.
 *
 * It is a neighbour rather than a second function of those fixtures because a program is what
 * makes the two readings alike: the scan resolves the import to this declaration and reads its
 * parameters here, where a reading of the importing file alone had nothing to read.
 *
 * Its name ends neither `.e2e.ts` nor `.test.ts`, so neither Playwright's `testMatch`
 * (e2e/playwright.config.ts) nor `bun test` collects it; it is imported, and the scan reads it
 * because the fixtures that import it are in the program.
 */

import { expect } from "@playwright/test";

/** Takes no fixture, so the row it is the callback of drives no browser. */
export async function offTheBrowserInAnotherFile(): Promise<void> {
  expect(await Promise.resolve("the layer that owns this claim")).toContain("claim");
}
