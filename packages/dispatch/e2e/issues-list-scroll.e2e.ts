/** The shared table keeps the reader's row when mounted rows grow, and across insertion and
 *  reorder. Rank failures change real row layout; no DOM size or scroll writer is replaced.
 *  @stack real the server supplies the ordered issues and delivers insertion and rank changes;
 *  only the delivery-rank response is held and failed to control the row-size transition */
import { createIssue, patchIssue } from "./api";
import {
  LIST_PROJECTS,
  LIST_READER,
  listQuery,
  listRow,
  readAllPages,
  readList,
  seedIssuesList,
  watchListReads,
} from "./issues-list-seed";
import { settledValue } from "./settled";
import { expect, type Page, test } from "./test";

test.use({ signedIn: LIST_READER });

interface Geometry {
  readonly bottom: number;
  readonly headerBottom: number;
  readonly offset: number;
  readonly rows: {
    readonly bottom: number;
    readonly height: number;
    readonly index: number;
    readonly key: string | null;
    readonly top: number;
  }[];
}

/** Reads rows in DOM order, retaining both list indexes and real viewport geometry. */
async function geometry(page: Page): Promise<Geometry> {
  return page.getByTestId("issues-table-scroll").evaluate((box) => {
    const bounds = box.getBoundingClientRect();
    // Only the header cells stick to the box's top: the `thead` box scrolls away with the rows.
    const header = [...box.querySelectorAll("thead th")].map(
      (cell) => cell.getBoundingClientRect().bottom
    );
    return {
      bottom: Math.min(bounds.bottom, window.innerHeight),
      headerBottom: header.length === 0 ? bounds.top : Math.max(...header),
      offset: box.scrollTop,
      rows: [...box.querySelectorAll<HTMLTableRowElement>("tbody > tr[data-index]")].map((row) => {
        const rect = row.getBoundingClientRect();
        return {
          bottom: rect.bottom,
          height: rect.height,
          index: Number(row.dataset.index),
          key: row.getAttribute("data-issue-key"),
          top: rect.top,
        };
      }),
    };
  });
}

/** Indexes, keys and row edges must agree: neither a missing row nor a visual gap is allowed. */
function expectOrderedWindow(snapshot: Geometry, expected: readonly string[]): void {
  expect(snapshot.rows.length).toBeGreaterThan(1);
  const first = snapshot.rows[0];
  if (first === undefined) throw new Error("no mounted issue rows");
  expect(snapshot.rows.map((row) => row.index)).toEqual(
    snapshot.rows.map((_, index) => first.index + index)
  );
  expect(snapshot.rows.map((row) => row.key)).toEqual(
    expected.slice(first.index, first.index + snapshot.rows.length)
  );
  for (let index = 1; index < snapshot.rows.length; index += 1) {
    const previous = snapshot.rows[index - 1]!;
    const row = snapshot.rows[index]!;
    expect(
      Math.abs(row.top - previous.bottom),
      `${row.key} follows ${previous.key}`
    ).toBeLessThanOrEqual(1);
  }
}

// SLOW(>=2s): API seeding, a held rank read and real live insertion/reorder updates, followed by
// a complete read through the virtual list using its existing order and overlap assertions.
test("mounted row growth, insertion and reorder keep the reader's row and contiguous list order @phone", async ({
  page,
}, testInfo) => {
  await seedIssuesList({ claims: false, hidden: 0, labelled: 0, pins: false, shown: 80 });
  const reference = await readAllPages(listQuery({}), page.context().request);
  let expected = reference.items.map((issue) => issue.key);
  expect(expected).toHaveLength(83);
  const reads = watchListReads(page);
  const release = Promise.withResolvers<void>();
  let heldReads = 0;
  await page.route(
    (url) => url.pathname === "/api/v2/delivery-rank",
    async (route) => {
      heldReads += 1;
      await release.promise;
      await route.fulfill({
        json: { code: "NOT_FOUND", message: "no route for POST /api/v2/delivery-rank" },
        status: 404,
      });
    }
  );
  const snapshots: { stage: string; geometry: Geometry }[] = [];
  try {
    await page.goto("/issues");
    await expect(page.locator("[data-issue-key]").first()).toBeVisible();
    await reads.settled();
    await expect.poll(() => heldReads).toBeGreaterThan(0);
    await page.evaluate(() => document.fonts.ready.then(() => undefined));
    const initial = await settledValue("initial short rows", () => geometry(page));
    expectOrderedWindow(initial, expected);
    await page.getByTestId("issues-table-scroll").evaluate((box, rowHeight) => {
      box.scrollTop = 40 * rowHeight;
    }, initial.rows[0]!.height);
    const scrolled = await settledValue("scrolled short rows", () => geometry(page));
    expectOrderedWindow(scrolled, expected);
    expect(scrolled.rows[0]!.index).toBeGreaterThan(0);
    const middle = (scrolled.headerBottom + scrolled.bottom) / 2;
    const place = scrolled.rows.find((row) => row.top >= middle && row.bottom < scrolled.bottom);
    if (place?.key == null) throw new Error("no whole reader row in the middle of the box");
    const readerKey = place.key;
    // More than the overscan's twelve rows stand above the reader, so a correction that uses
    // stale short-row sizes can remove grown rows before their resize observations arrive.
    expect(scrolled.rows.filter((row) => row.index < place.index).length).toBeGreaterThan(12);
    const reader = listRow(page, readerKey);
    await reader.evaluate((row) => (row as HTMLElement).focus({ preventScroll: true }));
    // The row is settled and focused above; capture its DOM node to prove identity survives growth.
    const original = await reader.elementHandle();
    if (original === null) throw new Error("reader row missing");
    const before = await settledValue("reader's place before growth", () => geometry(page));
    const kept = before.rows.find((row) => row.key === readerKey);
    if (kept === undefined) throw new Error("reader row left before growth");
    snapshots.push({ geometry: before, stage: "before growth" });

    release.resolve();
    await expect(reader.getByRole("status")).toContainText("Rank not read");
    const grown = await settledValue("grown rows", () => geometry(page));
    snapshots.push({ geometry: grown, stage: "after growth" });
    expectOrderedWindow(grown, expected);
    const after = grown.rows.find((row) => row.key === readerKey);
    expect(after, "the reader's row remains mounted").toBeDefined();
    expect(after!.height, "the held failure grew the actual row").toBeGreaterThan(kept.height);
    expect(after!.index).toBe(kept.index);
    expect(Math.abs(after!.top - kept.top)).toBeLessThanOrEqual(1);
    expect(await reader.evaluate((row, old) => row === old, original)).toBe(true);
    expect(await reader.evaluate((row) => document.activeElement === row)).toBe(true);
    await testInfo.attach("shared table after growth", {
      body: await page.screenshot({ type: "png" }),
      contentType: "image/png",
    });

    const above = expected[kept.index - 2];
    if (above === undefined) throw new Error("no insertion place above the reader");
    const inserted = await createIssue({
      project: LIST_PROJECTS.a,
      title: "Inserted above the reader",
    });
    await patchIssue(inserted.key, { rank: { before: above } });
    expected = (await readAllPages(listQuery({}), page.context().request)).items.map(
      (issue) => issue.key
    );
    expect(expected).toHaveLength(84);
    await expect(listRow(page, inserted.key)).toHaveCount(1);
    await expect(reader).toHaveAttribute("data-index", String(expected.indexOf(readerKey)));
    await expect(reader.getByRole("status")).toContainText("Rank not read");
    await reads.settled();
    const insertion = await settledValue("inserted rows", () => geometry(page));
    snapshots.push({ geometry: insertion, stage: "after insertion" });
    expectOrderedWindow(insertion, expected);
    const afterInsertion = insertion.rows.find((row) => row.key === readerKey);
    expect(afterInsertion).toBeDefined();
    expect(Math.abs(afterInsertion!.top - kept.top)).toBeLessThanOrEqual(1);
    expect(await reader.evaluate((row, old) => row === old, original)).toBe(true);

    const moved = expected.at(-1);
    if (moved === undefined || moved === readerKey) {
      throw new Error("no row below the reader to reorder");
    }
    await patchIssue(moved, { rank: { before: above } });
    expected = (await readAllPages(listQuery({}), page.context().request)).items.map(
      (issue) => issue.key
    );
    expect(expected.indexOf(moved)).toBeLessThan(expected.indexOf(readerKey));
    await expect(listRow(page, moved)).toHaveCount(1);
    await expect(reader).toHaveAttribute("data-index", String(expected.indexOf(readerKey)));
    await expect(reader.getByRole("status")).toContainText("Rank not read");
    await reads.settled();
    const reordered = await settledValue("reordered rows", () => geometry(page));
    snapshots.push({ geometry: reordered, stage: "after reorder" });
    expectOrderedWindow(reordered, expected);
    const afterReorder = reordered.rows.find((row) => row.key === readerKey);
    expect(afterReorder).toBeDefined();
    expect(Math.abs(afterReorder!.top - kept.top)).toBeLessThanOrEqual(1);
    expect(await reader.evaluate((row, old) => row === old, original)).toBe(true);
    await testInfo.attach("shared table after insertion and reorder", {
      body: await page.screenshot({ type: "png" }),
      contentType: "image/png",
    });
    expect(await readList(page, reads)).toEqual(expected.map((key) => `row:${key}`));
  } finally {
    release.resolve();
    await testInfo.attach("shared table geometry", {
      body: JSON.stringify(snapshots, null, 2),
      contentType: "application/json",
    });
  }
});
