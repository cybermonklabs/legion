/** The server decides which rows of an issue's links the first page of its Referenced by list
 *  holds, for the surface that asks and for the person reading, out of every link the issue
 *  holds: filtered and grouped by source as each surface draws them, ordered with ties broken as
 *  today's whole read breaks them, one page at a time, and the count of the rows its pages hold.
 *  These rows read that page and the next as today's header and the new page's Details draw them,
 *  against the same surface's rows of today's whole read, and the time each step of the click
 *  takes on the page's own clock with the processor slowed four times, so the reads and their
 *  answers are the server's own. */

import { PROPERTY_LABELS } from "../web/src/features/issue-page/page-structure";
import { CONTROL_LABELS } from "../web/src/features/issue-page/page-words";
import { showMoreName } from "../web/src/features/issue-page/show-more-fixture";
import { armActClocks, installActClocks, readActClocks, readCountTime } from "./act-clocks";
import { openIssueDetails } from "./issue-details";
import { gotoIssue, openDetails, viewportAt } from "./issue-page";
import { marginSection } from "./issue-page-h";
import {
  COUNT_ROUTE,
  LIST_PANELS,
  LIST_SHOW_MORE,
  type ListSurface,
  PAGE_ROUTE,
  PAGE_ROWS,
  type ReferencedBySeed,
  rowKey,
  seedReferencedBy,
  surfaceRows,
  type WholeEdge,
  wholeList,
} from "./referenced-by-seed";
import {
  type Browser,
  expect,
  type Locator,
  type Page,
  type Request,
  type TestInfo,
  test,
} from "./test";
import { expectLoadSettled, watchApiRequests } from "./traffic";
import { asUser } from "./users";

// Serial: the clock rows read 200 ms on the page's own clock, and two rows of this file at once
// on one machine would each slow the other's page past what the row measures.
test.describe.configure({ mode: "serial" });

/** Root R43's limit on each of the click's three clocks. */
const CLOCK_LIMIT_MS = 200;

/** The new page's Show more once the count has answered: "Show more (N left)". */
const COUNTED_SHOW_MORE = new RegExp(
  `^${CONTROL_LABELS.show_more} \\(\\d+ ${CONTROL_LABELS.show_more_left}\\)$`,
  "u"
);

/** One page of the list, as the page read answers it: today's edges in `items`. */
interface ListPage {
  readonly items?: readonly WholeEdge[];
}

/** The width the project reads at: a phone's for `iphone`, and 1440 px for `chromium`. */
function widthOf(testInfo: TestInfo): number {
  return testInfo.project.name === "iphone" ? 390 : 1440;
}

/** Slows the page's processor four times, as Lighthouse's mobile run does and as
 *  `e2e/issue-page-n-header.e2e.ts`'s reading of the header does, and answers the call that
 *  restores it. */
async function slowTheProcessor(page: Page): Promise<() => Promise<void>> {
  const cpu = await page.context().newCDPSession(page);
  await cpu.send("Emulation.setCPUThrottlingRate", { rate: 4 });
  return async () => {
    await cpu.send("Emulation.setCPUThrottlingRate", { rate: 1 });
    await cpu.detach();
  };
}

/** Whether `request` reads the rows of the list of what references `reference`: today's whole
 *  read (`GET /api/v1/references?to=<reference>`, which names no `kind`) or one page of the paged
 *  one. The count of the list reads no row, and the reads a page makes of a blocker's or a
 *  spec's own links name a `kind`. */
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

/** A read of the list as a row names it: its method, its route, and the surface and offset a
 *  page read names. */
function readName(request: Request): string {
  const url = new URL(request.url());
  const surface = url.searchParams.get("surface");
  const offset = url.searchParams.get("offset") ?? "0";
  return url.pathname === PAGE_ROUTE
    ? `${request.method()} ${url.pathname} surface=${surface} offset=${offset}`
    : `${request.method()} ${url.pathname}${url.search}`;
}

/** The rows the answer to `request`, one page of the list, holds, by their keys. */
async function pageKeys(request: Request, what: string): Promise<string[]> {
  const response = await request.response();
  if (response === null) throw new Error(`${what} got no answer`);
  expect(response.status(), `${what} answered ${response.status()}`).toBe(200);
  return (((await response.json()) as ListPage).items ?? []).map(rowKey);
}

/** The times the drawn rows of `panel` say, in their order: each row's own line's first time. */
function drawnTimes(panel: Locator): Promise<(string | null)[]> {
  return panel
    .locator("[data-reference-rows]")
    .evaluateAll((rows) =>
      rows.map((row) => row.querySelector(":scope > div time")?.getAttribute("datetime") ?? null)
    );
}

/** A page signed in as alice at the project's width, with its processor slowed. */
async function alicesPage(
  browser: Browser,
  testInfo: TestInfo
): Promise<{
  page: Page;
  close: () => Promise<void>;
}> {
  const context = await asUser(browser, "alice");
  const page = await context.newPage();
  await page.setViewportSize(viewportAt(widthOf(testInfo)));
  const restore = await slowTheProcessor(page);
  return {
    close: async () => {
      await restore();
      await context.close();
    },
    page,
  };
}

/** Opens the list of `seeded` on `surface`: today's header's Details, or the new page's Details
 *  at `?issue_page=new`, then the control of the list, whose click is the act the rows read.
 *  Answers that control, once it is on screen and before it is pressed. */
async function listControl(
  page: Page,
  seeded: ReferencedBySeed,
  surface: ListSurface
): Promise<Locator> {
  const name = new RegExp(`^${PROPERTY_LABELS.referenced_by}`, "u");
  let control: Locator;
  if (surface === "header") {
    await page.goto(`/issues/${seeded.issue}`);
    await openIssueDetails(page);
    control = page.getByTestId("issue-header").getByRole("button", { name });
  } else {
    await gotoIssue(page, `/issues/${seeded.issue}?issue_page=new`);
    await openDetails(page);
    control = marginSection(page, "references").getByRole("button", { name });
  }
  await expect(control, `${surface} draws no control of Referenced by`).toBeVisible();
  return control;
}

/**
 * Opens `surface`'s list as alice and holds what c-first-page reads of it: the first read the
 * click sends is one page of that surface's rows, which is the row's first assertion; it answers
 * the first `PAGE_ROWS` rows the surface draws of today's whole read; the list draws them; no
 * other page is read while the page stands; and a press of the control under the rows reads the
 * next page and draws rows 21 to 40. On the new page the list's count answers beside the first
 * page, and the control names it once it has.
 */
async function firstPageAndNext(
  browser: Browser,
  testInfo: TestInfo,
  surface: ListSurface
): Promise<void> {
  const seeded = await seedReferencedBy();
  const rows = surfaceRows(await wholeList(seeded.reference, "alice"), seeded.issue, surface);
  const width = widthOf(testInfo);
  const { close, page } = await alicesPage(browser, testInfo);
  try {
    const traffic = watchApiRequests(page);
    if (surface === "details") await installActClocks(page, PAGE_ROUTE);
    const control = await listControl(page, seeded, surface);
    const pageReads: Request[] = [];
    page.on("request", (request) => {
      if (new URL(request.url()).pathname === PAGE_ROUTE) pageReads.push(request);
    });
    const firstRead = page.waitForRequest(readsTheList(seeded.reference));
    const countAnswer =
      surface === "details"
        ? page.waitForResponse((response) => new URL(response.url()).pathname === COUNT_ROUTE)
        : undefined;
    if (surface === "details") await armActClocks(page, LIST_PANELS.details, COUNTED_SHOW_MORE);
    await control.click();

    const first = await firstRead;
    expect(
      readName(first),
      `the first read the click on Referenced by sends is not the first page of ${surface}'s rows; a read of every link answers the whole list at once`
    ).toBe(`GET ${PAGE_ROUTE} surface=${surface} offset=0`);
    expect(
      await pageKeys(first, "the first page"),
      `the first page is not the first ${PAGE_ROWS} rows ${surface} draws of today's whole read`
    ).toEqual(rows.slice(0, PAGE_ROWS).map(rowKey));

    const panel = page.locator(LIST_PANELS[surface]);
    await expect(panel.locator("[data-reference-rows]")).toHaveCount(PAGE_ROWS);
    await expect
      .poll(() => drawnTimes(panel), { message: `${surface} draws other rows than its first page` })
      .toEqual(rows.slice(0, PAGE_ROWS).map((edge) => edge.created_at));
    const more = panel.locator(LIST_SHOW_MORE[surface]);
    if (surface === "details") {
      const count = await countAnswer;
      expect(
        ((await count?.json()) as { count?: number } | undefined)?.count,
        "the count is not the rows the new page's list holds"
      ).toBe(rows.length);
      await expect(more).toHaveText(showMoreName(rows.length - PAGE_ROWS));
      await expect(control).toHaveText(`${PROPERTY_LABELS.referenced_by} (${rows.length})`);
      const counted = await readCountTime(page, `the new page's count at ${width} px`);
      const said = `REFERENCED-BY-COUNT-TIME details ${width} ${Math.round(counted)}`;
      console.log(said);
      testInfo.annotations.push({ description: said, type: "count-time" });
    } else {
      await expect(more).toHaveText(CONTROL_LABELS.show_more);
    }
    // No page is read before the press: the page goes quiet with the first page alone read.
    await expectLoadSettled(traffic);
    expect(pageReads.map(readName), "the list read a page the reader did not ask for").toEqual([
      `GET ${PAGE_ROUTE} surface=${surface} offset=0`,
    ]);

    const nextRead = page.waitForRequest(
      (request) =>
        new URL(request.url()).pathname === PAGE_ROUTE &&
        new URL(request.url()).searchParams.get("offset") === String(PAGE_ROWS)
    );
    await more.click();
    const next = await nextRead;
    expect(readName(next), "the press read another page than the next").toBe(
      `GET ${PAGE_ROUTE} surface=${surface} offset=${PAGE_ROWS}`
    );
    expect(
      await pageKeys(next, "the next page"),
      `the next page is not rows 21 to 40 of ${surface}'s rows of today's whole read`
    ).toEqual(rows.slice(PAGE_ROWS, 2 * PAGE_ROWS).map(rowKey));
    await expect(panel.locator("[data-reference-rows]")).toHaveCount(2 * PAGE_ROWS);
    await expect
      .poll(() => drawnTimes(panel), {
        message: `${surface}'s press drew other rows than 21 to 40`,
      })
      .toEqual(rows.slice(0, 2 * PAGE_ROWS).map((edge) => edge.created_at));
    if (surface === "details") {
      await expect(more).toHaveText(showMoreName(rows.length - 2 * PAGE_ROWS));
    }
  } finally {
    await close();
  }
}

/**
 * Clicks `surface`'s control of the list as alice and reads root R43's three clocks of the click
 * on the page's own clock (`e2e/act-clocks.ts`): click to the panel drawn, click to the read of
 * the first page sent, and that read's answer to its rows drawn. Each is printed, kept as the
 * row's annotation, and held to 200 ms; on the new page the click to the count in Show more is
 * printed and kept too.
 */
async function threeClocks(
  browser: Browser,
  testInfo: TestInfo,
  surface: ListSurface
): Promise<void> {
  const seeded = await seedReferencedBy();
  const width = widthOf(testInfo);
  const { close, page } = await alicesPage(browser, testInfo);
  try {
    await installActClocks(page, PAGE_ROUTE);
    const control = await listControl(page, seeded, surface);
    await armActClocks(
      page,
      LIST_PANELS[surface],
      surface === "details" ? COUNTED_SHOW_MORE : undefined
    );
    await control.click();
    const what = `${surface}'s click on Referenced by at ${width} px`;
    const clocks = await readActClocks(page, what);
    const readings = {
      "answer-to-rows": clocks.rows - clocks.answered,
      "click-to-region": clocks.region - clocks.click,
      "click-to-send": clocks.sent - clocks.click,
    };
    const said = `REFERENCED-BY-CLOCKS ${surface} ${width} ${Object.entries(readings)
      .map(([name, ms]) => `${name} ${ms.toFixed(1)}`)
      .join(" ")}`;
    console.log(said);
    testInfo.annotations.push({ description: said, type: "act-clocks" });
    if (surface === "details") {
      const counted = await readCountTime(page, what);
      const countSaid = `REFERENCED-BY-COUNT-TIME details ${width} ${Math.round(counted)}`;
      console.log(countSaid);
      testInfo.annotations.push({ description: countSaid, type: "count-time" });
    }
    for (const [name, ms] of Object.entries(readings)) {
      expect
        .soft(ms, `${what}: ${name} took ${ms.toFixed(1)} ms, past R43's ${CLOCK_LIMIT_MS} ms`)
        .toBeLessThanOrEqual(CLOCK_LIMIT_MS);
    }
  } finally {
    await close();
  }
}

// SLOW(>=2s): fifty links written through the API, then one load of today's issue page and two
// reads of the list's pages, all with the processor slowed four times.
test("today's header opens Referenced by on its first page from one first-page read, and Show more reads the next @phone", async ({
  browser,
}, testInfo) => {
  test.setTimeout(180_000);
  await firstPageAndNext(browser, testInfo, "header");
});

// SLOW(>=2s): fifty links written through the API, then one load of the new issue page, two reads
// of the list's pages and one of its count, all with the processor slowed four times.
test("the new page's References opens Referenced by on its first page from one first-page read, and Show more reads the next @phone", async ({
  browser,
}, testInfo) => {
  test.setTimeout(180_000);
  await firstPageAndNext(browser, testInfo, "details");
});

// SLOW(>=2s): fifty links written through the API, then one load of today's issue page and one
// click read on the page's own clock, with the processor slowed four times.
test("today's header's click on Referenced by holds root R43's three clocks on its first page @phone", async ({
  browser,
}, testInfo) => {
  test.setTimeout(180_000);
  await threeClocks(browser, testInfo, "header");
});

// SLOW(>=2s): fifty links written through the API, then one load of the new issue page and one
// click read on the page's own clock, with the processor slowed four times.
test("the new page's click on Referenced by holds root R43's three clocks on its first page @phone", async ({
  browser,
}, testInfo) => {
  test.setTimeout(180_000);
  await threeClocks(browser, testInfo, "details");
});
