/** What the click on Referenced by waits for on the page's own clock, as today's header and the
 *  new page's Details draw the list, for a reader who may read every source and one who may not,
 *  at 1440 px and at 390 px. With the answer to the first page held, 200 ms bring the list's
 *  region and send the read; from the moment the page has read the answer, 200 ms bring the rows.
 *
 *  The clock stands still from before the click, and this file alone moves it. A wait for the
 *  browser or the server moves no clock and has no limit here, so a slow machine makes a row
 *  slower and never red. The rows therefore see a delay that the page's code sets, and not a
 *  drawing that costs more of the processor. What the click reads and draws is
 *  e2e/referenced-by-pages.e2e.ts's.
 *
 *  @stack real The rows are drawn from the real server's answer to the first page's read. */

import { LIVE_SOCKET_SILENT_MS } from "../web/src/api/live-socket";
import { holdRequests } from "./held-press";
import { viewportAt } from "./issue-page";
import { pauseClock } from "./page-clock";
import {
  LIST_PANELS,
  type ListSurface,
  listControl,
  PAGE_ROUTE,
  PAGE_ROWS,
  READERS,
  type Reader,
  type ReferencedBySeed,
  seedReferencedBy,
  widthOf,
} from "./referenced-by-seed";
import { type Browser, expect, type Page, type TestInfo, test } from "./test";
import { asUser } from "./users";

const LIMIT_MS = 200;

const CLOCK_LEAD_MS = LIVE_SOCKET_SILENT_MS / 2;

declare global {
  interface Window {
    __tagsOfAnswersRead?: (string | null)[];
  }
}

async function keepTagsOfAnswersRead(page: Page): Promise<void> {
  await page.addInitScript(() => {
    const tags: (string | null)[] = [];
    window.__tagsOfAnswersRead = tags;
    const json = Response.prototype.json;
    Response.prototype.json = async function read(this: Response) {
      const answer: unknown = await json.call(this);
      tags.push(this.headers.get("etag"));
      return answer;
    };
  });
}

async function expectWithoutMoreTime<T>(
  page: Page,
  message: string,
  read: () => T | Promise<T>,
  wanted: T
): Promise<void> {
  await expect
    .poll(
      async () => {
        await page.clock.runFor(0);
        return read();
      },
      { message, timeout: 0 }
    )
    .toBe(wanted);
}

async function holdTheLimits(
  browser: Browser,
  testInfo: TestInfo,
  seeded: ReferencedBySeed,
  surface: ListSurface,
  login: Reader
): Promise<void> {
  const what = `${surface}'s list as ${login} at ${widthOf(testInfo)} px`;
  const context = await asUser(browser, login);
  try {
    const page = await context.newPage();
    await page.setViewportSize(viewportAt(widthOf(testInfo)));
    await page.clock.install();
    await keepTagsOfAnswersRead(page);
    const control = await listControl(page, seeded, surface);
    const panel = page.locator(LIST_PANELS[surface]);
    const answer = await holdRequests(page, "GET", new RegExp(`${PAGE_ROUTE}\\?`, "u"));
    await pauseClock(page, CLOCK_LEAD_MS);

    await control.click();
    await page.clock.runFor(LIMIT_MS);
    await expectWithoutMoreTime(
      page,
      `${what}: the click draws no region of the list within ${LIMIT_MS} ms`,
      () => panel.isVisible(),
      true
    );
    await expectWithoutMoreTime(
      page,
      `${what}: the click sends no read of the first page within ${LIMIT_MS} ms`,
      answer.count,
      1
    );

    const answered = page.waitForResponse(
      (response) => new URL(response.url()).pathname === PAGE_ROUTE,
      { timeout: 0 }
    );
    await answer.release();
    const tag = await (await answered).headerValue("etag");
    expect(tag, `${what}: the first page's answer has no tag to know it by`).not.toBeNull();
    await expect
      .poll(() => page.evaluate((sent) => window.__tagsOfAnswersRead?.includes(sent), tag), {
        message: `${what}: the page did not read the first page's answer`,
        timeout: 0,
      })
      .toBe(true);
    await page.clock.runFor(LIMIT_MS);
    await expectWithoutMoreTime(
      page,
      `${what}: the answer draws no ${PAGE_ROWS} rows within ${LIMIT_MS} ms`,
      () => panel.locator("[data-reference-rows]").count(),
      PAGE_ROWS
    );
  } finally {
    await context.close();
  }
}

// SLOW(>=2s): fifty links seeded, then two readers each load the issue and click.
test("today's header answers the click on Referenced by, sends its read and draws its rows within 200 ms each of the page's clock @phone", async ({
  browser,
}, testInfo) => {
  const seeded = await seedReferencedBy();
  for (const login of READERS) await holdTheLimits(browser, testInfo, seeded, "header", login);
});

// SLOW(>=2s): fifty links seeded, then two readers each load the issue and click.
test("the new page's References answers the click on Referenced by, sends its read and draws its rows within 200 ms each of the page's clock @phone", async ({
  browser,
}, testInfo) => {
  const seeded = await seedReferencedBy();
  for (const login of READERS) await holdTheLimits(browser, testInfo, seeded, "details", login);
});
