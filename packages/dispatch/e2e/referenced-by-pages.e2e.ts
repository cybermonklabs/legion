/** The first page of an issue's Referenced by list, and the next, as today's header and the new
 *  page's Details draw them, against the same surface's rows of today's whole read, for a reader
 *  who may read every source and one who may not; and the count the new page's Show more and its
 *  margin's control name only once the count's read answers. The time each step of the click
 *  takes is e2e/referenced-by-clocks.e2e.ts's.
 *
 *  @stack real The server decides which of the issue's links the first page holds, for the surface
 *  that asks and the person reading: filtered and grouped by source as each surface draws them,
 *  ordered with ties broken as today's whole read breaks them, less the rows the access rule
 *  withholds from the reader, one page at a time, and the count of the rows its pages hold. */

import { CONTROL_LABELS } from "../web/src/features/issue-page/page-words";
import { PROPERTY_LABELS } from "../web/src/features/issue-page/property-labels";
import { showMoreName } from "../web/src/features/issue-page/show-more-fixture";
import { referencedByRowKey } from "../web/src/features/refs/referenced-by-keys";
import { viewportAt } from "./issue-page";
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
    const held = surface === "details" ? await holdTheCount(page) : undefined;
    const control = await listControl(page, seeded, surface);
    const pageReads: Request[] = [];
    page.on("request", (request) => {
      if (new URL(request.url()).pathname === PAGE_ROUTE) pageReads.push(request);
    });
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
    if (held === undefined) {
      await expect(
        more,
        `${what}: Show more names a count, though the header reads none`
      ).toHaveText(CONTROL_LABELS.show_more);
    } else {
      await expect
        .poll(held.sent, { message: `${what}: the new page sent no count read` })
        .toBe(true);
      await expect(
        more,
        `${what}: Show more names a count before the count's read answers`
      ).toHaveText(CONTROL_LABELS.show_more);
      await expect(
        control,
        `${what}: the margin's control names a count before the count's read answers`
      ).toHaveText(PROPERTY_LABELS.referenced_by);
      held.release();
      expect(await held.count, `${what}: the count is not the rows the new page's list holds`).toBe(
        rows.length
      );
      await expect(more).toHaveText(showMoreName(rows.length - PAGE_ROWS));
      await expect(control).toHaveText(`${PROPERTY_LABELS.referenced_by} (${rows.length})`);
    }
    await expectNothingLater(page, traffic, () => expect(more).toBeVisible());
    expect(pageReads.map(readName), `${what} read a page the reader did not ask for`).toEqual([
      `GET ${PAGE_ROUTE} surface=${surface} offset=0`,
    ]);

    const nextRead = page.waitForRequest(
      (request) =>
        new URL(request.url()).pathname === PAGE_ROUTE &&
        new URL(request.url()).searchParams.get("offset") === String(PAGE_ROWS)
    );
    await more.click();
    const next = await nextRead;
    expect(readName(next), `${what}: the press read another page than the next`).toBe(
      `GET ${PAGE_ROUTE} surface=${surface} offset=${PAGE_ROWS}`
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
test("today's header opens Referenced by on its first page from one first-page read, and Show more reads the next @phone", async ({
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
