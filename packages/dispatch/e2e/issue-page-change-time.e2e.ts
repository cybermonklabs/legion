/** The server decides each write and each refusal of Graph's changes and answers each move, and
 *  the block index places each new block, so these rows time Graph's changes against the real
 *  stack. */

import type { Page } from "@playwright/test";

import { phase } from "./issue-page";
import {
  END_MS,
  endReading,
  installChangeClock,
  type KeyReading,
  newRowUnder,
  pairOrder,
  pairTest,
  type RowPair,
  runLine,
  spreadOf,
  summaryLine,
  timeKey,
  untilQuiet,
} from "./issue-page-change-time";
import { DESKTOP, PHONE } from "./issue-page-g";
import {
  caretInARow,
  caretRowReadId,
  focusOn,
  landOn,
  readRow,
  watchNodeRequests,
} from "./issue-page-r";
import { ROW_MS } from "./issue-page-t-rows";
import { seedLargestShape } from "./issue-page-t-scale";
import { settledValue } from "./settled";
import { expect, test } from "./test";
import { type ApiRequests, watchApiRequests } from "./traffic";

/**
 * How long Graph's outline takes to draw a change after its key press, on an issue at the largest
 * issue's shape (`seedLargestShape`, `e2e/issue-page-t-scale.ts`), read by the page's own clock
 * (`e2e/issue-page-change-time.ts`). A row prints one line for each run and one summary line for
 * each width, attaches every reading as JSON, and asserts only that each run reached its end
 * frame: it holds no time to a bound.
 *
 * The claim of these rows is a wall-clock time, so the file runs in `chromium-alone`, with the
 * machine to itself (`clockSpecNames`, `e2e/configurations.ts`): `bun run e2e --
 * --project=chromium-alone e2e/issue-page-change-time.e2e.ts --workers=1`. Its rows read a clock
 * of their own and never reach the guard of `e2e/main-thread-hold.ts`, so what holds them to one
 * worker is that command, as for `e2e/agent-workspace-timing.e2e.ts`.
 *
 * The indent row signs alice in with the new page on (`phase`, `e2e/issue-page.ts`), makes two
 * prose rows under the issue's first post with that post's New row under, and times an Indent by
 * Tab of the lower row (B) under the upper one (A), with the caret in B's text: five runs at 1440
 * by 900 and then five at 390 by 844, each width from a landing of its own, with no processor
 * slowdown and no answer held. Each run starts from a page that has gone quiet (`untilQuiet`),
 * and after each, untimed, Shift+Tab puts B back right after A.
 */

/** The words the two new rows are typed with, each unique in its store. */
const NEW_ROWS = ["Change time, the first new row.", "Change time, the second new row."] as const;

/** How many runs each width takes. */
const RUNS = 5;

/**
 * Times `RUNS` Indents of B under A at the page's present width, each from a quiet page with the
 * caret in B's text, and puts B back right after A after each. `label` starts each line of the
 * log and names the run in a failure.
 */
async function timeIndents(
  page: Page,
  traffic: ApiRequests,
  pair: RowPair,
  label: string
): Promise<KeyReading[]> {
  const beside = { ...pair, shape: "beside" };
  await expect
    .poll(() => endReading(page, pairTest, beside), {
      message: `${label}: B does not stand right after A, at A's level`,
      timeout: END_MS,
    })
    .toBe(true);
  const readings: KeyReading[] = [];
  for (let run = 1; run <= RUNS; run += 1) {
    const what = `${label} run ${run}`;
    await focusOn(readRow(page, pair.below).first(), `${what}: B`);
    await page.keyboard.press("Enter");
    await expect
      .poll(() => caretRowReadId(page), { message: `${what}: Enter puts no caret in B's text` })
      .toBe(pair.below);
    await untilQuiet(traffic, `${what}, before the Tab`);
    const reading = await timeKey(page, "Tab", pairTest, { ...pair, shape: "indented" }, what);
    readings.push(reading);
    console.log(runLine(label, run, reading));

    // Untimed: B back right after A with the caret in its text, the caret out of it, and the
    // page quiet again.
    await page.keyboard.press("Shift+Tab");
    await expect
      .poll(() => endReading(page, pairTest, beside), {
        message: `${what}: Shift+Tab does not put B back right after A`,
        timeout: END_MS,
      })
      .toBe(true);
    await expect
      .poll(() => caretRowReadId(page), { message: `${what}: Shift+Tab takes the caret out of B` })
      .toBe(pair.below);
    await page.keyboard.press("Escape");
    await expect
      .poll(() => caretInARow(page), { message: `${what}: Escape leaves the caret in B's text` })
      .toBe(false);
    await untilQuiet(traffic, `${what}, after Shift+Tab`);
  }
  console.log(summaryLine(label, readings));
  return readings;
}

// SLOW(>=2s): an issue at the largest issue's shape seeded through the server, three landings in
// Graph, two new rows typed and placed through the block index, and ten Indents and ten
// Shift+Tabs, each run waited out to a 2 s quiet window.
test("an indent: the time from the key press to the row drawn, and the redraw after the answer", async ({
  browser,
}, testInfo) => {
  test.setTimeout(ROW_MS);
  await phase(browser, seedLargestShape, async (page, seeded) => {
    await installChangeClock(page);
    const key = seeded.key;
    const post = seeded.posts[0];
    const sent = watchNodeRequests(page, key);
    const traffic = watchApiRequests(page);

    // The two rows, each first among the post's children of the issue's own fragment as it is
    // made, so the one made second stands above: the page's order names A and B.
    await landOn(page, key, post, "the first post");
    const first = await newRowUnder(page, sent, NEW_ROWS[0], "the first post");
    await focusOn(readRow(page, post).first(), "the first post");
    const second = await newRowUnder(page, sent, NEW_ROWS[1], "the first post");
    for (const id of [first, second]) {
      await expect(
        readRow(page, id).first(),
        `Graph draws no row of the new block ${id}`
      ).toBeVisible({ timeout: END_MS });
    }
    const pair = await settledValue("the two new rows' order", () =>
      pairOrder(page, [first, second])
    );

    for (const size of [DESKTOP, PHONE]) {
      const width = `${size.width}x${size.height}`;
      await page.setViewportSize(size);
      await landOn(page, key, post, `the first post at ${width}`);
      const readings = await timeIndents(page, traffic, pair, `change-time indent ${width}`);
      await testInfo.attach(`change-time indent ${width}.json`, {
        body: JSON.stringify(
          {
            answerToDrawn: spreadOf(readings.map((reading) => reading.answerToDrawn)),
            change: "indent",
            issue: key,
            pressToDrawn: spreadOf(readings.map((reading) => reading.pressToDrawn)),
            rows: pair,
            runs: readings,
            width,
          },
          null,
          2
        ),
        contentType: "application/json",
      });
    }
  });
});
