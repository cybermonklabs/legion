/** @stack real The Issues page reads the continued list page by page and draws each open issue once, in board order. */
import { createProject, patchIssue } from "./api";
import { holdRequests } from "./held-press";
import {
  described,
  everyRow,
  expectContinued,
  focusedRowKey,
  holdLiveEvents,
  isMoveOf,
  itemKeys,
  listReads,
  listRequests,
  openOrder,
  readToTheEnd,
  seedMany,
  summary,
  untilQuiet,
} from "./issues-list-page";
import { expect, type Page, type Request, test } from "./test";

test.use({ signedIn: "bob" });

const laterPage = (request: Request) => new URL(request.url()).searchParams.has("page_token");

function scrollToTheEnd(page: Page): Promise<void> {
  return page.getByTestId("issues-across-scroll").evaluate((element) => {
    element.scrollTop = element.scrollHeight;
  });
}

// SLOW(>=2s): it seeds 250 issues so that the list holds three pages, and moves one down and one up across a page boundary between page reads.
test("the page reads three pages of the continued list, each later page at the server's kept order while an issue moves down or up across a page boundary, and draws every issue once", async ({
  page,
}) => {
  test.setTimeout(300_000);
  await createProject({ key: "AA", name: "Alpha" });
  await seedMany("AA", 250, "Paged issue");
  const seeded = await openOrder();
  expect(seeded).toHaveLength(250);
  const events = await holdLiveEvents(page);
  const reads = listReads(page);
  await page.goto("/issues");
  await expect(summary(page)).toHaveText(/^Showing 100 of 250 open issues in board order/);
  await readToTheEnd(page, 250);
  await expectContinued(reads, 3);
  expect(await everyRow(page)).toEqual(seeded);

  for (const direction of ["down", "up"] as const) {
    reads.length = 0;
    await page.reload();
    await expect(summary(page)).toHaveText(/^Showing 100 of 250 open issues in board order/);
    const kept = await openOrder();
    events.hold();
    const pageTwo = await holdRequests(page, "GET", /\/api\/v2\/issues\?/, laterPage);
    await scrollToTheEnd(page);
    await expect.poll(() => pageTwo.count()).toBe(1);
    const [moved, rank, lands] =
      direction === "down"
        ? [kept[5], { after: kept[150] }, 150]
        : [kept[150], { before: kept[5] }, 5];
    if (moved === undefined) throw new Error("The seed is too short.");
    await patchIssue(moved, { rank });
    const settled = await openOrder();
    expect(settled.indexOf(moved), `the ${direction} move's place`).toBe(lands);

    const pageThree = await holdRequests(page, "GET", /\/api\/v2\/issues\?/, laterPage);
    await pageTwo.release();
    await expect(summary(page)).toHaveText(/^Showing 200 of 250 open issues in board order/);
    await expectContinued(reads, 2);
    expect(itemKeys((await reads[1]?.body) ?? ""), `page 2 after the ${direction} move`).toEqual(
      kept.slice(100, 200)
    );
    expect(await everyRow(page), `the rows of two pages after the ${direction} move`).toEqual(
      kept.slice(0, 200)
    );
    await scrollToTheEnd(page);
    await expect.poll(() => pageThree.count()).toBe(1);
    await pageThree.release();
    await expect(summary(page)).toHaveText(/^250 open issues in board order/);
    await expectContinued(reads, 3);
    expect(itemKeys((await reads[2]?.body) ?? ""), `page 3 after the ${direction} move`).toEqual(
      kept.slice(200)
    );
    expect(await everyRow(page), `the rows of three pages after the ${direction} move`).toEqual(
      kept
    );

    events.release();
    await expect.poll(() => everyRow(page), { timeout: 30_000 }).toEqual(settled);
    for (const { url } of reads) {
      expect(url.searchParams.get("offset")).toBeNull();
      expect(
        url.searchParams.get("continuation") === "true" || url.searchParams.has("page_token")
      ).toBe(true);
    }
  }
});

// SLOW(>=2s): it seeds 101 issues so the list holds two pages, then renames one issue and moves another through the API.
test("a title change on page one reads the list once and never page two, and a rank change reads the list again as it now stands", async ({
  page,
}) => {
  test.setTimeout(120_000);
  await createProject({ key: "AA", name: "Alpha" });
  await seedMany("AA", 101, "Quiet issue");
  const seeded = await openOrder();
  const [moved, renamed, last] = [seeded[1], seeded[2], seeded[100]];
  if (moved === undefined || renamed === undefined || last === undefined) {
    throw new Error("The seed is too short.");
  }
  const sent = listRequests(page);
  await page.goto("/issues");
  await expect(summary(page)).toHaveText(/^Showing 100 of 101 open issues in board order/);
  await readToTheEnd(page, 101);
  await untilQuiet(() => sent.length, 1_500);
  expect(sent.map((url) => url.searchParams.has("page_token"))).toEqual([false, true]);
  await page.getByTestId("issues-across-scroll").evaluate((element) => {
    element.scrollTop = 0;
  });
  const row = page.locator(`tr[data-issue-row="${renamed}"]`);
  await expect(row).toBeVisible();

  const beforeTitle = sent.length;
  await patchIssue(renamed, { title: "Renamed while the reader watches" });
  await expect(row).toContainText("Renamed while the reader watches");
  await untilQuiet(() => sent.length, 1_500);
  const titleReads = described(sent.slice(beforeTitle));
  expect(titleReads, "the list reads the title change takes").toHaveLength(1);
  expect(
    titleReads.filter((url) => url.includes("page_token=")),
    "page two reads"
  ).toEqual([]);
  await expect(summary(page)).toHaveText(/^101 open issues in board order/);

  const beforeRank = sent.length;
  await patchIssue(moved, { rank: { after: last } });
  const now = await openOrder();
  expect(now.at(-1)).toBe(moved);
  await expect.poll(() => everyRow(page), { timeout: 30_000 }).toEqual(now);
  await untilQuiet(() => sent.length, 1_500);
  const rankReads = sent.slice(beforeRank);
  expect(rankReads[0]?.searchParams.get("continuation"), "the first read after the move").toBe(
    "true"
  );
  expect(rankReads[0]?.searchParams.has("page_token")).toBe(false);
  expect(described(rankReads).length, "one read for each loaded page").toBeLessThanOrEqual(2);
  await expect(summary(page)).toHaveText(/^101 open issues in board order/);
});

// SLOW(>=2s): it seeds 101 issues so the last loaded row has a next page, and answers that page's read as expired.
test("Shift+J on the last loaded row keeps the focus on that row when its next page has expired, and the next Shift+J still moves it", async ({
  page,
}) => {
  test.setTimeout(120_000);
  await createProject({ key: "AA", name: "Alpha" });
  await seedMany("AA", 101, "Boundary issue");
  const seeded = await openOrder();
  const [edge, beyond] = [seeded[99], seeded[100]];
  if (edge === undefined || beyond === undefined) throw new Error("The seed is too short.");
  const sent = listRequests(page);
  const patches: unknown[] = [];
  page.on("request", (request) => {
    if (isMoveOf(edge)(request)) patches.push(request.postDataJSON());
  });
  const expired = Promise.withResolvers<void>();
  let refused = 0;
  await page.route(/\/api\/v2\/issues\?/, async (route) => {
    if (route.request().method() !== "GET" || !laterPage(route.request()) || refused > 0) {
      await route.fallback();
      return;
    }
    refused += 1;
    await expired.promise;
    await route.fulfill({
      body: JSON.stringify({
        code: "PAGE_TOKEN_EXPIRED",
        error:
          "this continued list expired 15 minutes after its first page: read the list again from its first page with continuation=true",
      }),
      contentType: "application/json",
      status: 410,
    });
  });
  await page.goto("/issues");
  await expect(summary(page)).toHaveText(/^Showing 100 of 101 open issues in board order/);
  const row = page.locator(`tr[data-issue-row="${edge}"]`);
  await scrollToTheEnd(page);
  await expect(row).toBeVisible();
  await row.focus();
  await page.keyboard.press("Shift+J");
  await expect.poll(() => refused, { message: "the next page's read" }).toBe(1);
  const restartFrom = sent.length;
  expired.resolve();
  await expect
    .poll(() => sent.slice(restartFrom).some((url) => url.searchParams.has("continuation")), {
      message: "a new continued list from its first page",
    })
    .toBe(true);
  await expect(summary(page)).toBeVisible();
  await expect
    .poll(() => focusedRowKey(page), { message: "the focus after the list restarted" })
    .toBe(edge);
  expect(patches).toEqual([]);

  const next = page.locator(`tr[data-issue-row="${beyond}"]`);
  if ((await next.count()) === 0) {
    await page.keyboard.press("Shift+J");
    await expect(next, "the row a Shift+J on the last loaded row reads").toBeAttached();
    await expect.poll(() => focusedRowKey(page)).toBe(edge);
    expect(patches).toEqual([]);
  }
  const moved = page.waitForRequest(isMoveOf(edge));
  await page.keyboard.press("Shift+J");
  expect((await moved).postDataJSON()).toEqual({ rank: { after: beyond } });
  await expect.poll(openOrder).toEqual([...seeded.slice(0, 99), beyond, edge]);
  expect(patches).toHaveLength(1);
});
