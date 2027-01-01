/** What the click on Referenced by waits for on the page's own clock, as the foot of today's
 *  page and of the new page draw the list, for a reader who may read every source and one who may
 *  not, at 1440 px and at 390 px. With the answer to the first page held, 200 ms bring the list's
 *  region and send the read. The answer goes as soon as both are there, and from that moment 200 ms
 *  bring the rows, so a wait that the page starts at the click counts against the rows as well.
 *
 *  The clock stands still from before the click, and this file alone moves it. A wait for the
 *  browser or the server moves no clock. Once a limit is spent, the page has 15 s of real time to
 *  draw what it owes, and only the time limit of the whole test ends the other waits, so a slow
 *  machine makes a row slower long before it makes it red. The rows therefore see a delay that the
 *  page's code sets, and not a drawing that costs more of the processor. What the click reads and
 *  draws is e2e/referenced-by-pages.e2e.ts's.
 *
 *  @stack real The rows are drawn from the real server's answer to the first page's read. */

import { holdRequests, untilRoutesSeeRequests } from "./held-press";
import { viewportAt } from "./issue-page";
import { CLOCK_LEAD_MS, pauseClock } from "./page-clock";
import {
  LIST_PANEL,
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
const STEP_MS = 20;
const DRAWN_MS = 15_000;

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
      { message, timeout: DRAWN_MS }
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
    const panel = page.locator(LIST_PANEL);
    const answer = await holdRequests(page, "GET", new RegExp(`${PAGE_ROUTE}\\?`, "u"));
    await pauseClock(page, CLOCK_LEAD_MS);

    await control.click();
    for (let spent = 0; spent < LIMIT_MS; spent += STEP_MS) {
      await untilRoutesSeeRequests(page);
      if (answer.count() > 0 && (await panel.isVisible())) break;
      await page.clock.runFor(STEP_MS);
    }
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
test("the foot of today's page answers the click on Referenced by, sends its read and draws its rows within 200 ms each of the page's clock @phone", async ({
  browser,
}, testInfo) => {
  const seeded = await seedReferencedBy();
  for (const login of READERS) await holdTheLimits(browser, testInfo, seeded, "header", login);
});

// SLOW(>=2s): fifty links seeded, then two readers each load the issue and click.
test("the foot of the new page answers the click on Referenced by, sends its read and draws its rows within 200 ms each of the page's clock @phone", async ({
  browser,
}, testInfo) => {
  const seeded = await seedReferencedBy();
  for (const login of READERS) await holdTheLimits(browser, testInfo, seeded, "details", login);
});
