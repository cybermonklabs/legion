/** The first page of an issue's Referenced by list, and the next, as today's header and the new
 *  page's Details draw them, against the same surface's rows of today's whole read, for a reader
 *  who may read every source and one who may not; the count the new page's Show more and its
 *  margin's control name only once a count's read has answered, after a remount too, from the
 *  pages held; Details opened again after its pages left the query cache, which reads up to the
 *  rows it was asked for, also when it is closed and opened again during that read, and offers
 *  Retry, which reads up to them, when a page of that read fails; and a count newer than the pages
 *  held, which Show more names, whose press past the held rows reads the pages again and goes
 *  when they hold no further row. What each step of the click waits for on the page's clock is
 *  e2e/referenced-by-clocks.e2e.ts's.
 *
 *  @stack real The server decides which of the issue's links the first page holds, for the surface
 *  that asks and the person reading: filtered and grouped by source as each surface draws them,
 *  ordered with ties broken as today's whole read breaks them, less the rows the access rule
 *  withholds from the reader, one page at a time, and the count of the rows its pages hold. */

import { CONTROL_LABELS } from "../web/src/features/issue-page/page-words";
import { PROPERTY_LABELS } from "../web/src/features/issue-page/property-labels";
import { showMoreName } from "../web/src/features/issue-page/show-more-fixture";
import { referencedByRowKey } from "../web/src/features/refs/referenced-by-keys";
import { createMessage, putProjectAccessPerson } from "./api";
import { holdRequests, untilRoutesSeeRequests } from "./held-press";
import { issueRead, openDetails, viewportAt } from "./issue-page";
import {
  COUNT_ROUTE,
  LIST_PANELS,
  LIST_SHOW_MORE,
  type ListSurface,
  listControl,
  PAGE_ROUTE,
  PAGE_ROWS,
  READERS,
  type Reader,
  type ReferencedBySeed,
  readerRows,
  seedReferencedBy,
  type WholeEdge,
  widthOf,
} from "./referenced-by-seed";
import { atRest, topsOf } from "./settled";
import {
  type Browser,
  expect,
  type Locator,
  type Page,
  type Request,
  type TestInfo,
  test,
} from "./test";
import { expectNothingLater, watchLoad } from "./traffic";
import { asUser } from "./users";

test.describe.configure({ mode: "serial" });

interface ListPage {
  readonly items?: readonly WholeEdge[];
}

function readsTheList(reference: string): (request: Request) => boolean {
  return (request) => {
    const url = new URL(request.url());
    if (url.searchParams.get("to") !== reference) return false;
    return (
      url.pathname === PAGE_ROUTE ||
      (url.pathname === "/api/v1/references" && !url.searchParams.has("kind"))
    );
  };
}

function readName(request: Request): string {
  const url = new URL(request.url());
  const surface = url.searchParams.get("surface");
  const offset = url.searchParams.get("offset") ?? "0";
  return url.pathname === PAGE_ROUTE
    ? `${request.method()} ${url.pathname} surface=${surface} offset=${offset}`
    : `${request.method()} ${url.pathname}${url.search}`;
}

async function pageKeys(request: Request, what: string): Promise<string[]> {
  const response = await request.response();
  if (response === null) throw new Error(`${what} got no answer`);
  expect(response.status(), `${what} answered ${response.status()}`).toBe(200);
  return (((await response.json()) as ListPage).items ?? []).map(referencedByRowKey);
}

function drawnTimes(panel: Locator): Promise<(string | null)[]> {
  return panel
    .locator("[data-reference-rows]")
    .evaluateAll((rows) =>
      rows.map((row) => row.querySelector(":scope > div time")?.getAttribute("datetime") ?? null)
    );
}

interface HeldCount {
  readonly count: Promise<unknown>;
  readonly release: () => void;
  readonly sent: () => boolean;
}

async function holdTheCount(page: Page): Promise<HeldCount> {
  const released = Promise.withResolvers<void>();
  const counted = Promise.withResolvers<unknown>();
  let sent = false;
  await page.route(
    (url) => url.pathname === COUNT_ROUTE,
    async (route) => {
      sent = true;
      const response = await route.fetch();
      counted.resolve((await response.json()).count);
      await released.promise;
      await route.fulfill({ response });
    }
  );
  return { count: counted.promise, release: () => released.resolve(), sent: () => sent };
}

async function firstPageAndNext(
  browser: Browser,
  testInfo: TestInfo,
  seeded: ReferencedBySeed,
  surface: ListSurface,
  login: Reader
): Promise<void> {
  const rows = await readerRows(seeded, login, surface);
  const what = `${surface}'s list as ${login} at ${widthOf(testInfo)} px`;
  const context = await asUser(browser, login);
  try {
    const page = await context.newPage();
    await page.setViewportSize(viewportAt(widthOf(testInfo)));
    const traffic = await watchLoad(page);
    const held = await holdTheCount(page);
    const control = await listControl(page, seeded, surface);
    const pageReads = watchPageReads(page);
    const firstRead = page.waitForRequest(readsTheList(seeded.reference));
    await control.click();

    const first = await firstRead;
    expect(
      readName(first),
      `${what}: the first read the click on Referenced by sends is not the first page of the surface's rows; a read of every link answers the whole list at once`
    ).toBe(`GET ${PAGE_ROUTE} surface=${surface} offset=0`);

    expect(
      await pageKeys(first, `${what}'s first page`),
      `${what}: the first page is not the first ${PAGE_ROWS} rows the surface draws of today's whole read, less the rows withheld from the reader`
    ).toEqual(rows.slice(0, PAGE_ROWS).map(referencedByRowKey));

    const panel = page.locator(LIST_PANELS[surface]);
    await expect(panel.locator("[data-reference-rows]")).toHaveCount(PAGE_ROWS);
    await expect
      .poll(() => drawnTimes(panel), { message: `${what} draws other rows than its first page` })
      .toEqual(rows.slice(0, PAGE_ROWS).map((edge) => edge.created_at));
    const more = panel.locator(LIST_SHOW_MORE[surface]);
    await expect.poll(held.sent, { message: `${what}: the list sent no count read` }).toBe(true);
    await expect(
      more,
      `${what}: Show more names a count before the count's read answers`
    ).toHaveText(CONTROL_LABELS.show_more);
    await expect(
      control,
      `${what}: the control of Referenced by names a count before the count's read answers`
    ).toHaveText(PROPERTY_LABELS.referenced_by);
    held.release();
    expect(await held.count, `${what}: the count is not the rows the surface's list holds`).toBe(
      rows.length
    );
    await expect(control).toHaveText(`${PROPERTY_LABELS.referenced_by} (${rows.length})`);
    await expect(
      more,
      surface === "details"
        ? `${what}: Show more does not name the count less the rows drawn`
        : `${what}: today's header's Show more names a count`
    ).toHaveText(
      surface === "details" ? showMoreName(rows.length - PAGE_ROWS) : CONTROL_LABELS.show_more
    );
    await expectNothingLater(page, traffic, () => expect(more).toBeVisible());
    expect(pageReads, `${what} read a page the reader did not ask for`).toEqual(
      pageReadsAt(surface, [0])
    );

    const nextRead = page.waitForRequest(readsPageAt(PAGE_ROWS));
    await more.click();
    const next = await nextRead;
    expect(readName(next), `${what}: the press read another page than the next`).toBe(
      pageReadsAt(surface, [PAGE_ROWS])[0]
    );
    expect(
      await pageKeys(next, `${what}'s next page`),
      `${what}: the next page is not rows 21 to 40 of the surface's rows of today's whole read`
    ).toEqual(rows.slice(PAGE_ROWS, 2 * PAGE_ROWS).map(referencedByRowKey));
    await expect(panel.locator("[data-reference-rows]")).toHaveCount(2 * PAGE_ROWS);
    await expect
      .poll(() => drawnTimes(panel), {
        message: `${what}: the press drew other rows than 21 to 40`,
      })
      .toEqual(rows.slice(0, 2 * PAGE_ROWS).map((edge) => edge.created_at));
    if (surface === "details") {
      await expect(more).toHaveText(showMoreName(rows.length - 2 * PAGE_ROWS));
    }
  } finally {
    await context.close();
  }
}

// SLOW(>=2s): fifty links seeded, then two readers each load the issue and read two pages.
test("today's header opens Referenced by on its first page from one first-page read, names its count only once the count answers, and Show more reads the next @phone", async ({
  browser,
}, testInfo) => {
  test.setTimeout(60_000);
  const seeded = await seedReferencedBy();
  for (const login of READERS) await firstPageAndNext(browser, testInfo, seeded, "header", login);
});

// SLOW(>=2s): fifty links seeded, then two readers each load the issue and read two pages.
test("the new page's References opens Referenced by on its first page from one first-page read, names its count only once the count answers, and Show more reads the next @phone", async ({
  browser,
}, testInfo) => {
  test.setTimeout(60_000);
  const seeded = await seedReferencedBy();
  for (const login of READERS) await firstPageAndNext(browser, testInfo, seeded, "details", login);
});

const QUERY_CACHE_LIFETIME_MS = 5 * 60_000;

interface AlicesDetails {
  readonly drawn: Locator;
  readonly more: Locator;
  readonly page: Page;
  readonly panel: Locator;
  readonly rows: readonly WholeEdge[];
  readonly seeded: ReferencedBySeed;
}

async function asAliceInDetails(
  browser: Browser,
  testInfo: TestInfo,
  run: (details: AlicesDetails) => Promise<void>
): Promise<void> {
  const seeded = await seedReferencedBy();
  const rows = await readerRows(seeded, "alice", "details");
  expect(rows.length, "the seed gives alice no third page").toBeGreaterThan(2 * PAGE_ROWS);
  const context = await asUser(browser, "alice");
  try {
    const page = await context.newPage();
    await page.setViewportSize(viewportAt(widthOf(testInfo)));
    const panel = page.locator(LIST_PANELS.details);
    await run({
      drawn: panel.locator("[data-reference-rows]"),
      more: panel.locator(LIST_SHOW_MORE.details),
      page,
      panel,
      rows,
      seeded,
    });
  } finally {
    await context.close();
  }
}

async function readEveryPage(
  { drawn, more, rows }: Pick<AlicesDetails, "drawn" | "more" | "rows">,
  each?: (shown: number) => Promise<void>
): Promise<void> {
  for (let shown = PAGE_ROWS; shown < rows.length; shown += PAGE_ROWS) {
    await expect(drawn).toHaveCount(shown);
    await each?.(shown);
    await more.click();
  }
  await expect(drawn).toHaveCount(rows.length);
}

function readsPageAt(offset: number): (request: Request) => boolean {
  return (request) => {
    const url = new URL(request.url());
    return (
      url.pathname === PAGE_ROUTE && (url.searchParams.get("offset") ?? "0") === String(offset)
    );
  };
}

function readsAPage(request: Request): boolean {
  return new URL(request.url()).pathname === PAGE_ROUTE;
}

function watchPageReads(page: Page): string[] {
  const reads: string[] = [];
  page.on("request", (request) => {
    if (readsAPage(request)) reads.push(readName(request));
  });
  return reads;
}

function pageReadsAt(surface: ListSurface, offsets: readonly number[]): string[] {
  return offsets.map((offset) => `GET ${PAGE_ROUTE} surface=${surface} offset=${offset}`);
}

async function closeAndEvict(page: Page, control: Locator, panel: Locator): Promise<void> {
  await control.click();
  await expect(panel, "closing the list left its section drawn").toHaveCount(0);
  await page.clock.fastForward(QUERY_CACHE_LIFETIME_MS + 10_000);
}

interface CountsOneAbove {
  readonly sent: () => number;
  readonly stop: () => void;
}

async function countsOneAbove(page: Page): Promise<CountsOneAbove> {
  let sent = 0;
  let above = true;
  await page.route(
    (url) => url.pathname === COUNT_ROUTE,
    async (route) => {
      sent += 1;
      if (!above) {
        await route.fallback();
        return;
      }
      const response = await route.fetch();
      const answer = (await response.json()) as { readonly count: number };
      await route.fulfill({ json: { ...answer, count: answer.count + 1 }, response });
    }
  );
  return {
    sent: () => sent,
    stop: () => {
      above = false;
    },
  };
}

async function remountByLinkAndBack(
  page: Page,
  panel: Locator,
  seeded: ReferencedBySeed
): Promise<void> {
  const away = panel.locator(`a[href^="/issues/${seeded.citing}"]`).first();
  await expect(away, "the list draws no link to the issue that cites it").toBeVisible();
  const here = page.url();
  await away.click();
  await expect.poll(() => page.url(), { message: "the list's link left no page" }).not.toBe(here);
  await page.goBack();
  await expect.poll(() => page.url(), { message: "Back did not return to the issue" }).toBe(here);
  await issueRead(page);
  await openDetails(page);
  await expect(panel, "the remount kept Referenced by open").toHaveCount(0);
}

// SLOW(>=2s): fifty links seeded, every page read with the count's read held, a remount by a link and Back.
test("the new page's Show more names no number after a remount with every page held, until the count's read answers", async ({
  browser,
}, testInfo) => {
  test.setTimeout(60_000);
  await asAliceInDetails(browser, testInfo, async ({ drawn, more, page, panel, rows, seeded }) => {
    const held = await holdTheCount(page);
    const control = await listControl(page, seeded, "details");
    await control.click();
    await expect.poll(held.sent, { message: "the new page sent no count read" }).toBe(true);
    await readEveryPage({ drawn, more, rows }, (shown) =>
      expect(
        more,
        `with ${shown} rows drawn, Show more names a number before the count's read answers`
      ).toHaveText(CONTROL_LABELS.show_more)
    );

    await remountByLinkAndBack(page, panel, seeded);
    const reads = watchPageReads(page);
    await control.click();
    await expect(drawn).toHaveCount(PAGE_ROWS);
    await expect(
      more,
      "after a remount with every page held, Show more names a number before the count's read answers"
    ).toHaveText(CONTROL_LABELS.show_more);
    held.release();
    await expect(more, "Show more does not name the count's answer").toHaveText(
      showMoreName(rows.length - PAGE_ROWS)
    );
    expect(reads, "the remount lost the pages held: the list read a page again").toEqual([]);
  });
});

// SLOW(>=2s): fifty links seeded, every page read, a message that cites the issue while every later read is held, a remount by a link and Back.
test("the new page's Show more names a count that answered at once after a remount with every page held, while a later count read is held", async ({
  browser,
}, testInfo) => {
  test.setTimeout(60_000);
  await asAliceInDetails(browser, testInfo, async ({ drawn, more, page, panel, rows, seeded }) => {
    const control = await listControl(page, seeded, "details");
    await control.click();
    await expect(drawn).toHaveCount(PAGE_ROWS);
    await expect(more, "Show more does not name the count's answer").toHaveText(
      showMoreName(rows.length - PAGE_ROWS)
    );
    await readEveryPage({ drawn, more, rows });
    const held = await holdTheCount(page);
    const pages = await holdRequests(page, "GET", /reference-rows/u, readsAPage);
    await createMessage(seeded.citing, {
      body: `A later message of the citing issue reads ${seeded.reference}.`,
    });
    await expect
      .poll(held.sent, { message: "the message that cites the issue sent no later count read" })
      .toBe(true);
    await expect
      .poll(pages.count, { message: "the message that cites the issue read no page again" })
      .toBeGreaterThan(0);
    const pagesBefore = pages.count();

    await remountByLinkAndBack(page, panel, seeded);
    await control.click();
    await expect(
      drawn,
      "with every page read held, the remount drew no rows from the pages held"
    ).toHaveCount(PAGE_ROWS);
    await expect(
      more,
      "after a remount with every page held, Show more does not name the count that answered and that the client still holds"
    ).toHaveText(showMoreName(rows.length - PAGE_ROWS));
    expect(pages.count(), "the remount lost the pages held: the list read a page again").toBe(
      pagesBefore
    );
    held.release();
    await expect(more, "Show more does not name the later count once it answers").toHaveText(
      showMoreName(rows.length + 1 - PAGE_ROWS)
    );
    await pages.release();
  });
});

// SLOW(>=2s): fifty links seeded, two pages read, the page's clock run past the query cache's lifetime, the list opened again.
test("the new page's Details opened again after its pages left the query cache reads up to the rows it was asked for, and no page after", async ({
  browser,
}, testInfo) => {
  test.setTimeout(60_000);
  await asAliceInDetails(browser, testInfo, async ({ drawn, more, page, panel, seeded }) => {
    const traffic = await watchLoad(page);
    const control = await listControl(page, seeded, "details");
    await control.click();
    await expect(drawn).toHaveCount(PAGE_ROWS);
    await more.click();
    await expect(drawn).toHaveCount(2 * PAGE_ROWS);
    await closeAndEvict(page, control, panel);

    const reads = watchPageReads(page);
    const first = await holdRequests(page, "GET", /reference-rows/u, readsPageAt(0));
    await control.click();
    await expect
      .poll(first.count, { message: "opened again, the list read no first page" })
      .toBe(1);
    await expect(
      panel.getByText("Loading references…"),
      "opened again, the list drew rows its query cache still held"
    ).toBeVisible();
    await expect(drawn).toHaveCount(0);
    await first.release();
    await expect(
      drawn,
      `opened again after its pages left the query cache, Details draws other than the ${2 * PAGE_ROWS} rows it was asked for`
    ).toHaveCount(2 * PAGE_ROWS);
    await expectNothingLater(page, traffic, () => expect(drawn).toHaveCount(2 * PAGE_ROWS));
    expect(
      reads,
      "opened again, the list read other pages than those up to the rows it was asked for"
    ).toEqual(pageReadsAt("details", [0, PAGE_ROWS]));
  });
});

// SLOW(>=2s): fifty links seeded, three pages read, the page's clock run past the query cache's lifetime, the list closed and opened again while its second page's read is held.
test("the new page's Details closed and opened again while its refill's read of the second page is out reads up to the rows it was asked for from that read's answer, and no page after", async ({
  browser,
}, testInfo) => {
  test.setTimeout(60_000);
  await asAliceInDetails(browser, testInfo, async ({ drawn, more, page, panel, rows, seeded }) => {
    const asked = Math.min(rows.length, 3 * PAGE_ROWS);
    const traffic = await watchLoad(page);
    const control = await listControl(page, seeded, "details");
    await control.click();
    await expect(drawn).toHaveCount(PAGE_ROWS);
    await more.click();
    await expect(drawn).toHaveCount(2 * PAGE_ROWS);
    await more.click();
    await expect(drawn).toHaveCount(asked);
    await closeAndEvict(page, control, panel);

    const reads = watchPageReads(page);
    const second = await holdRequests(page, "GET", /reference-rows/u, readsPageAt(PAGE_ROWS));
    await control.click();
    await expect
      .poll(second.count, { message: "opened again, the list's refill read no second page" })
      .toBe(1);
    await control.click();
    await expect(panel, "closing the list left its section drawn").toHaveCount(0);
    await control.click();
    await expect(panel).toBeVisible();
    await second.release();
    await expect(
      drawn,
      `opened again while its refill's second page was out, Details draws other than the ${asked} rows it was asked for`
    ).toHaveCount(asked);
    await expectNothingLater(page, traffic, () => expect(drawn).toHaveCount(asked));
    expect(
      reads,
      "opened again during its refill, the list read other pages than those up to the rows it was asked for"
    ).toEqual(pageReadsAt("details", [0, PAGE_ROWS, 2 * PAGE_ROWS]));
  });
});

// SLOW(>=2s): fifty links seeded, two pages read, the page's clock run past the query cache's lifetime, the second page's read failing, then Retry.
test("the new page's Details opened again after its pages left the query cache, with its second page's read failing, says Referenced by unavailable with Retry, and Retry reads up to the rows it was asked for and no page after", async ({
  browser,
}, testInfo) => {
  test.setTimeout(60_000);
  await asAliceInDetails(browser, testInfo, async ({ drawn, more, page, panel, rows, seeded }) => {
    const traffic = await watchLoad(page);
    const control = await listControl(page, seeded, "details");
    await control.click();
    await expect(drawn).toHaveCount(PAGE_ROWS);
    await more.click();
    await expect(drawn).toHaveCount(2 * PAGE_ROWS);
    await closeAndEvict(page, control, panel);

    const second = readsPageAt(PAGE_ROWS);
    let failing = true;
    await page.route(/reference-rows/u, async (route) => {
      if (!failing || !second(route.request())) {
        await route.fallback();
        return;
      }
      await route.fulfill({
        json: { code: "REFERENCES_TIMEOUT", message: "the second page timed out" },
        status: 503,
      });
    });
    await untilRoutesSeeRequests(page);
    await control.click();
    const retry = panel.getByRole("button", { name: CONTROL_LABELS.retry });
    await expect(
      retry,
      "opened again with its second page's read failing, Details offers no Retry"
    ).toBeVisible();
    await expect(
      panel.getByText("Referenced by unavailable."),
      "opened again with its second page's read failing, Details draws no failure line"
    ).toBeVisible();
    await expect(drawn).toHaveCount(PAGE_ROWS);
    await expect(more, "Show more stands beside Retry").toHaveCount(0);

    failing = false;
    const reads = watchPageReads(page);
    await retry.click();
    await expect(
      drawn,
      `Retry drew other than the ${2 * PAGE_ROWS} rows Details was asked for`
    ).toHaveCount(2 * PAGE_ROWS);
    await expect(retry).toHaveCount(0);
    await expect(more).toHaveText(showMoreName(rows.length - 2 * PAGE_ROWS));
    await expectNothingLater(page, traffic, () => expect(drawn).toHaveCount(2 * PAGE_ROWS));
    expect(reads, "Retry read other pages than those up to the rows Details was asked for").toEqual(
      pageReadsAt("details", [PAGE_ROWS])
    );
  });
});

// SLOW(>=2s): fifty links seeded, every page read, a message that cites the issue while the pages' reads are held, one press past the held rows.
test("the new page's Show more names a newer count one row above the pages held, and its press past the held rows draws that row once the pages read again answer", async ({
  browser,
}, testInfo) => {
  test.setTimeout(60_000);
  await asAliceInDetails(browser, testInfo, async ({ drawn, more, page, rows, seeded }) => {
    const control = await listControl(page, seeded, "details");
    await control.click();
    await readEveryPage({ drawn, more, rows });
    await expect(more, "with every row drawn, Show more stays").toHaveCount(0);
    const pages = await holdRequests(page, "GET", /reference-rows/u, readsAPage);
    await createMessage(seeded.citing, {
      body: `A later message of the citing issue reads ${seeded.reference}.`,
    });
    await expect(
      control,
      "with the pages' reads held, the margin does not name the newer count"
    ).toHaveText(`${PROPERTY_LABELS.referenced_by} (${rows.length + 1})`);
    await expect(
      more,
      "with every held row drawn, Show more does not name the row the newer count has beyond them"
    ).toHaveText(showMoreName(1));
    await expect(drawn).toHaveCount(rows.length);
    await expect
      .poll(pages.count, { message: "the message sent no read of the pages" })
      .toBeGreaterThan(0);

    await more.click();
    await pages.release();
    await expect(
      drawn,
      "once the pages read again answered, the press drew no row for the message"
    ).toHaveCount(rows.length + 1);
    await expect(more).toHaveCount(0);
  });
});

// SLOW(>=2s): fifty links seeded, the count's answers made one above the rows, every page read, one press past the held rows.
test("the new page's Show more under a count one row above every page held reads the pages and the count again once, and goes when they hold no further row, while the margin names the count read with them", async ({
  browser,
}, testInfo) => {
  test.setTimeout(60_000);
  await asAliceInDetails(browser, testInfo, async ({ drawn, more, page, rows, seeded }) => {
    const counts = await countsOneAbove(page);
    const reads = watchPageReads(page);
    const control = await listControl(page, seeded, "details");
    await control.click();
    await expect(drawn).toHaveCount(PAGE_ROWS);
    await expect(more).toHaveText(showMoreName(rows.length + 1 - PAGE_ROWS));
    await readEveryPage({ drawn, more, rows });
    await expect(
      more,
      "with every row drawn and the count one above them, Show more does not name that row"
    ).toHaveText(showMoreName(1));
    const readsBefore = reads.length;
    const countsBefore = counts.sent();
    counts.stop();

    const pagesHeld = pageReadsAt(
      "details",
      Array.from({ length: Math.ceil(rows.length / PAGE_ROWS) }, (_, index) => index * PAGE_ROWS)
    );
    await more.click();
    await expect
      .poll(() => reads.slice(readsBefore), {
        message: "the press read other pages than the pages held",
      })
      .toEqual(pagesHeld);
    await expect(more, "the pages read again hold no further row, yet Show more stays").toHaveCount(
      0
    );
    await expect
      .poll(counts.sent, { message: "the pages read again, the count was not read with them" })
      .toBeGreaterThan(countsBefore);
    await expect(drawn).toHaveCount(rows.length);
    await expect(control, "the margin does not name the count read with the pages").toHaveText(
      `${PROPERTY_LABELS.referenced_by} (${rows.length})`
    );
    expect(reads.slice(readsBefore), "the press read a page more than once").toEqual(pagesHeld);
  });
});

function linkOfRow(row: Locator): Locator {
  return row.locator("xpath=ancestor::*[@data-reference-card]").getByRole("link").first();
}

async function readAgainForAnAccessChange(page: Page, drawn: Locator): Promise<void> {
  const pages = await holdRequests(page, "GET", /reference-rows/u, readsAPage);
  await putProjectAccessPerson("PRIV", "bob@example.com", { login: "alice" });
  await expect(drawn, "the change of access dropped no row").toHaveCount(0);
  await pages.release();
}

// SLOW(>=2s): fifty links seeded, a list read again after a change of access.
test("the row of the new page's Referenced by that holds the keyboard focus has it again, where it stood on the screen, once the list is read again after a change of access @phone", async ({
  browser,
}, testInfo) => {
  test.setTimeout(60_000);
  await asAliceInDetails(browser, testInfo, async ({ drawn, page, seeded }) => {
    await (await listControl(page, seeded, "details")).click();
    await expect(drawn).toHaveCount(PAGE_ROWS);
    const link = linkOfRow(drawn.nth(PAGE_ROWS - 5));
    await link.focus();
    await expect(link).toBeInViewport();
    const before = await atRest("the page", () => topsOf(link));

    await readAgainForAnAccessChange(page, drawn);
    await expect(drawn).toHaveCount(PAGE_ROWS);
    await expect(link, "the focus did not come back to its row").toBeFocused();
    await expect
      .poll(() => topsOf(link), { message: "the row with the focus left its place on the screen" })
      .toEqual(before);
  });
});

// SLOW(>=2s): fifty links seeded, a list read again after a change of access.
test("the new page stays where its reader wheeled to, away from the row of Referenced by that holds the focus, once the list is read again after a change of access", async ({
  browser,
}, testInfo) => {
  test.setTimeout(60_000);
  await asAliceInDetails(browser, testInfo, async ({ drawn, more, page, rows, seeded }) => {
    await (await listControl(page, seeded, "details")).click();
    await readEveryPage({ drawn, more, rows });
    const link = linkOfRow(drawn.nth(4));
    await link.focus();
    await link.hover();
    await page.mouse.wheel(0, 1000);
    await expect(link, "the wheel did not leave the row with the focus").not.toBeInViewport();
    const theirs = () => topsOf(drawn.nth(PAGE_ROWS));
    const before = await atRest("the page", theirs);

    await readAgainForAnAccessChange(page, drawn);
    await expect(drawn).toHaveCount(rows.length);
    await expect(link, "the focus did not come back to its row").toBeFocused();
    await expect.poll(theirs, { message: "the page left the place of its reader" }).toEqual(before);
  });
});
