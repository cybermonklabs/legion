/** @stack real The Issues page reads the continued list page by page and draws each open issue once, in board order. */
import { createProject, patchIssue } from "./api";
import { holdRequests } from "./held-press";
import {
  everyRow,
  expectContinued,
  holdLiveEvents,
  itemKeys,
  listReads,
  openOrder,
  readToTheEnd,
  seedMany,
  summary,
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
