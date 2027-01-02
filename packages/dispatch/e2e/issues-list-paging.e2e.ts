/** @stack real The Issues page reads the continued list page by page and draws each open issue once, in board order. */
import { createProject, patchIssue } from "./api";
import { afterPress, holdRequests } from "./held-press";
import {
  everyRow,
  expectContinued,
  holdLiveEvents,
  isListRead,
  listReads,
  openOrder,
  readToTheEnd,
  seedMany,
  summary,
} from "./issues-list-page";
import { expect, test } from "./test";

test.use({ signedIn: "bob" });

// SLOW(>=2s): it seeds 250 issues so that the list holds three pages, and moves one across a page boundary between two page reads.
test("the page reads three pages of the continued list, draws every issue once in board order, and draws a row moved between two page reads once", async ({
  page,
}) => {
  test.setTimeout(240_000);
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

  reads.length = 0;
  await page.reload();
  await expect(summary(page)).toHaveText(/^Showing 100 of 250 open issues in board order/);
  const pageTwo = await holdRequests(page, "GET", /\/api\/v2\/issues\?/, (request) =>
    new URL(request.url()).searchParams.has("page_token")
  );
  events.hold();
  await page.getByTestId("issues-across-scroll").evaluate((element) => {
    element.scrollTop = element.scrollHeight;
  });
  await expect.poll(() => pageTwo.count()).toBe(1);
  const moved = seeded[5];
  const beside = seeded[150];
  if (moved === undefined || beside === undefined) throw new Error("The seed is too short.");
  await patchIssue(moved, { rank: { after: beside } });
  const settled = await openOrder();
  expect(settled.indexOf(moved)).toBe(150);
  const landed = page.waitForResponse(
    (response) => isListRead(new URL(response.url())) && response.url().includes("page_token=")
  );
  await pageTwo.release();
  await landed;
  await afterPress(page);
  const twoPages = await everyRow(page);
  expect(twoPages.filter((key) => key === moved)).toEqual([moved]);
  expect(new Set(twoPages).size).toBe(twoPages.length);

  events.release();
  await readToTheEnd(page, 250);
  await expect.poll(() => everyRow(page), { timeout: 30_000 }).toEqual(settled);
  expect(reads.map(({ url }) => url.searchParams.get("offset"))).toEqual(reads.map(() => null));
  for (const { url } of reads) {
    expect(
      url.searchParams.get("continuation") === "true" || url.searchParams.has("page_token")
    ).toBe(true);
  }
});
