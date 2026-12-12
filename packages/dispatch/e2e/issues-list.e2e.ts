/** Check c-list of the Issues list across projects at /issues: R reads
 *  each view of `/issues` to its end a page at a time, then the view all without L, grouped by
 *  project in the one board order, through a reload and back and forward; and the list's empty,
 *  loading and error states with the retry. The rows, the seed and the reference order are
 *  `e2e/issues-list-seed.ts`'s.
 *  @stack real the server answers each page of the list, filtered, grouped and ordered as its
 *  parameters ask, and holds back every issue of a project the reader may not see */
import { setTimeout as sleep } from "node:timers/promises";

import { MAX_ISSUE_PAGE_LIMIT } from "@legion/contracts/dispatch-api-constants";

import type { ListView } from "../web/src/features/issues-list/list-declaration";
import { listIssuesV2 } from "./api";
import {
  addressOf,
  expectedEntries,
  expectedIssues,
  expectRowShows,
  LIST_LABEL,
  LIST_PAGE,
  LIST_PROJECTS,
  LIST_READER,
  type ListReads,
  listEmpty,
  listError,
  listLoading,
  listQuery,
  listRetry,
  listRow,
  listRows,
  pickListControl,
  readList,
  referenceIssues,
  rowKeys,
  scrollListToTop,
  seedIssuesList,
  watchListReads,
} from "./issues-list-seed";
import { expect, type Page, test } from "./test";
import { watchApiRequests } from "./traffic";

test.use({ signedIn: LIST_READER });

/** The view's address: the bare `/issues` for all, whose view is the default. */
function viewAddress(view: ListView): string {
  return view === "all" ? "/issues" : `/issues?view=${view}`;
}

/** Holds that each read of the list since `from` names a page bound at most the server's maximum
 *  and answers fewer than every issue the deployment holds, and that the reads of `list` cover
 *  every page of its `rows` rows, each by its place in the list's chain of pages. */
function expectPagesRead(reads: ListReads, from: number, rows: number, everyIssue: number): void {
  const sent = reads.all.slice(from);
  expect(sent.length, "the list read its rows").toBeGreaterThan(0);
  for (const read of sent) {
    const bound = read.url.searchParams.get("limit");
    expect(bound, `${read.url.search} names a page bound`).not.toBeNull();
    expect(
      Number(bound),
      `${read.url.search} names a bound of at most ${MAX_ISSUE_PAGE_LIMIT}`
    ).toBeLessThanOrEqual(MAX_ISSUE_PAGE_LIMIT);
    expect(
      read.page?.items?.length ?? 0,
      `${read.url.search} answered fewer than every issue`
    ).toBeLessThan(everyIssue);
  }
  const list = sent[0]?.list;
  const places = [...new Set(sent.filter((read) => read.list === list).map((read) => read.place))];
  expect(
    places.sort((left, right) => (left ?? -1) - (right ?? -1)),
    "the list read each of its pages"
  ).toEqual(Array.from({ length: Math.ceil(rows / LIST_PAGE) }, (_, place) => place));
}

/** Holds that the address names the label exclusion and the grouping, and the default view and
 *  order, which the address leaves out. */
function expectStepTwoAddress(page: Page): void {
  const address = addressOf(page);
  expect(address.getAll("nolabel"), "the address holds the label exclusion").toEqual([LIST_LABEL]);
  expect(address.get("group"), "the address holds the grouping").toBe("project");
  expect(address.get("view") ?? "all", "the address holds the view all").toBe("all");
  expect(address.get("sort") ?? "rank", "the address holds the one board order").toBe("rank");
}

// SLOW(>=2s): the seed writes 950 issues through the API at 8 writes in flight, and the row reads
// four views and the filtered list to their ends, a page at a time, the filtered one three times.
test("R reads each view of /issues to its end a page at a time, and the view all without L grouped by project in the board order through a reload and back and forward", async ({
  page,
}) => {
  test.setTimeout(10 * 60_000);
  const seed = await seedIssuesList({ hidden: 50, shown: 897 });
  const reference = await referenceIssues(seed);
  await page.setViewportSize({ height: 1800, width: 1440 });
  const requests = watchApiRequests(page);
  const reads = watchListReads(page);

  await test.step("step 1: each view, read to its last page", async () => {
    const claimed = seed.issues.find(
      (issue) => issue.holder !== undefined && issue.project !== LIST_PROJECTS.c
    );
    if (claimed === undefined) throw new Error("the seed claimed no shown issue");
    for (const view of ["mine", "triage", "pinned", "all"] as const) {
      const from = reads.all.length;
      await page.goto(viewAddress(view));
      if (view === "all") {
        // A row shows its status, key, title, labels, project, holder and age: the seed's first
        // session claim is among the first rows of the board order.
        await expectRowShows(listRow(page, claimed.key), claimed);
      }
      const shown = await readList(page, reads);
      const expected = expectedEntries(reference, { view }, seed);
      // What decides this view's scope: it holds rows, and C holds issues it would list if R
      // could see C.
      expect(expected.length, `the view ${view} holds issues of A and B`).toBeGreaterThan(0);
      expect(
        expectedIssues(reference, { view }, seed, [LIST_PROJECTS.c]).length,
        `C holds issues the view ${view} would list`
      ).toBeGreaterThan(0);
      expect(shown, `the rows of the view ${view}`).toEqual(expected);
      expectPagesRead(reads, from, rowKeys(expected).length, seed.issues.length);
    }
    // Every list read went out under `/api/v2/issues`, as the page's requests record it.
    expect(requests.requests.filter((request) => request.route === "/api/v2/issues").length).toBe(
      reads.all.length
    );
  });

  await test.step("step 2: the view all without L, grouped by project, in the board order", async () => {
    await pickListControl(page, "Does not have label", LIST_LABEL);
    await expect.poll(() => addressOf(page).getAll("nolabel")).toEqual([LIST_LABEL]);
    await reads.settled();
    // The reads of the list this step sets start here: the label exclusion's own first read,
    // which carries no grouping yet, is before it. The order is the one board order already,
    // the bare address's.
    const from = Date.now();
    await pickListControl(page, "Group by", "Project");
    await expect.poll(() => addressOf(page).get("group")).toBe("project");
    const shape = { group: "project", nolabel: [LIST_LABEL], sort: "rank" } as const;
    const expected = expectedEntries(reference, shape, seed);
    expect(expected.slice(0, 1), "the list starts with A's group").toEqual([
      `group:${LIST_PROJECTS.a}`,
    ]);
    expect(expected, "the list holds B's group").toContain(`group:${LIST_PROJECTS.b}`);

    expectStepTwoAddress(page);
    expect(await readList(page, reads), "the rows before the reload").toEqual(expected);

    const reloadedAt = Date.now();
    await page.reload();
    expectStepTwoAddress(page);
    expect(await readList(page, reads), "the rows after the reload").toEqual(expected);
    expect(
      [...new Set(reads.since(reloadedAt).map((read) => read.place))].sort(
        (a, b) => (a ?? -1) - (b ?? -1)
      ),
      "the reload read every page again"
    ).toEqual(
      Array.from({ length: Math.ceil(rowKeys(expected).length / LIST_PAGE) }, (_, at) => at)
    );

    // Back and forward: out of the list to the issue of its first row, back to the list,
    // forward to the issue and back to the list again. The read above left the list at its end,
    // where the list draws no first row, so the list goes back to its top before the click.
    const first = rowKeys(expected)[0] as string;
    await scrollListToTop(page);
    await listRow(page, first).getByRole("link").first().click();
    await expect(page).toHaveURL(new RegExp(`/issues/${first}$`));
    await page.goBack();
    expectStepTwoAddress(page);
    expect(await readList(page, reads), "the rows after going back").toEqual(expected);
    await page.goForward();
    await expect(page).toHaveURL(new RegExp(`/issues/${first}$`));
    await page.goBack();
    expectStepTwoAddress(page);
    expect(await readList(page, reads), "the rows after back and forward").toEqual(expected);

    const sent = reads.since(from);
    expect(sent.length, "the list read its rows").toBeGreaterThan(0);
    for (const read of sent) {
      const query = read.url.searchParams;
      expect(
        query.getAll("without_label"),
        `${read.url.search} carries the label exclusion`
      ).toEqual([LIST_LABEL]);
      expect(query.get("group"), `${read.url.search} carries the grouping`).toBe("project");
      expect(query.get("sort"), `${read.url.search} carries the order`).toBe(listQuery(shape).sort);
      expect(
        (read.page?.items ?? [])
          .filter((issue) => (issue.labels ?? []).includes(LIST_LABEL))
          .map((issue) => issue.key),
        `${read.url.search} answered no issue with L`
      ).toEqual([]);
    }
  });
});

// SLOW(>=2s): one list read is held 2 s, and a failed read is retried twice by the page before
// it shows the error.
test("the list shows its empty state, its loading state while its read is held 2 s, and its error state, whose retry shows the rows", async ({
  page,
}) => {
  const seed = await seedIssuesList({ hidden: 5, labelled: 10, pins: false, shown: 30 });

  // A view with no rows: R pinned nothing.
  expect(
    (await listIssuesV2(listQuery({ view: "pinned" }), { via: page.context().request })).total,
    "R has pinned nothing"
  ).toBe(0);
  await page.goto(viewAddress("pinned"));
  await expect(listEmpty(page)).toBeVisible();
  await expect(listRows(page)).toHaveCount(0);

  // A load whose list read the harness holds for 2 s.
  let held = 0;
  await page.route(
    (url) => url.pathname === "/api/v2/issues",
    async (route) => {
      held += 1;
      // c-list step 3 asks for a read the harness holds for 2 s, so the loading
      // state must stand that long before the answer; no event can stand in for the hold.
      await sleep(2_000);
      await route.fallback();
    },
    { times: 1 }
  );
  await page.goto("/issues");
  await expect(listLoading(page)).toBeVisible();
  await expect(listRows(page)).toHaveCount(0);
  await expect(listRow(page, seed.a1)).toBeVisible();
  await expect(listLoading(page)).toHaveCount(0);
  expect(held, "the harness held the list's read").toBe(1);

  // A load whose list reads the harness answers 500 until the retry.
  let failing = true;
  let failed = 0;
  await page.route(
    (url) => url.pathname === "/api/v2/issues",
    async (route) => {
      if (!failing) return route.fallback();
      failed += 1;
      return route.fulfill({
        json: { code: "INTERNAL", message: "the harness answered 500" },
        status: 500,
      });
    }
  );
  await page.goto("/issues");
  await expect(listError(page)).toBeVisible();
  await expect(listRows(page)).toHaveCount(0);
  expect(failed, "the harness failed the list's reads").toBeGreaterThan(0);
  failing = false;
  await listRetry(page).click();
  await expect(listRow(page, seed.a1)).toBeVisible();
  await expect(listError(page)).toHaveCount(0);
});
