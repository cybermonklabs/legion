/** Check c-controls of dispatch://INFRA-8202 ("the Issues list across projects at /issues"): the
 *  sidebar's Issues row opens `/issues`; each view, each filter, each grouping and each order is
 *  set with the page's own control, which writes it into the address and sends it to the server,
 *  and the rows are what the server answers for it; each such address opened directly as a new
 *  page shows the same rows; and a reload, back and forward keep them. Each row also runs at a
 *  phone's width (`@phone`), where the control row folds its controls. The seed and the page's
 *  hooks are `e2e/issues-list-seed.ts`'s.
 *  @stack real the server filters, groups and orders each page by the parameters the page's own
 *  controls write into the address, and holds back every issue of a project the reader may not
 *  see */
import type { IssueListV2Query } from "./api";
import {
  addressOf,
  type FilterLabel,
  LIST_LABEL,
  LIST_OTHER,
  LIST_PROJECTS,
  LIST_READER,
  type ListReads,
  type ListShape,
  listQuery,
  listRow,
  pickListControl,
  readAllPages,
  readList,
  rowKeys,
  seedIssuesList,
  viewChip,
  watchListReads,
  withGroups,
} from "./issues-list-seed";
import { openRail } from "./rail";
import { expect, type Page, test } from "./test";

test.use({ signedIn: LIST_READER });

/** The address's words, `name=value`, sorted: a default is in none of them. */
function wordsOf(page: Page): string[] {
  return [...addressOf(page)].map(([name, value]) => `${name}=${value}`).sort();
}

/** `query`'s parameters as `ListRead.list` names a list: `name=value`, sorted, joined by `&`. */
function identityOf(query: IssueListV2Query): string {
  const pairs: string[] = [];
  for (const [name, value] of Object.entries(query)) {
    for (const one of Array.isArray(value) ? value : [value]) pairs.push(`${name}=${String(one)}`);
  }
  return pairs.sort().join("&");
}

/** The rows the server gives `shape` (R's own read through `page`'s context, joined over its
 *  pages), as the list draws them. */
async function serverEntries(page: Page, shape: ListShape): Promise<string[]> {
  const { items } = await readAllPages(listQuery(shape), page.context().request);
  return withGroups(items, shape.group);
}

/**
 * Holds what a control set at `changedAt` must leave: the address holds exactly `words`; every
 * read of the list since names `shape`'s parameters and nothing else; and the rows, read to the
 * list's end, are the server's answer for `shape`, which differs from `before`'s answer, the list
 * the control changed. Then the address, opened directly as a new page, shows the same rows
 * through the same reads (step 3).
 */
async function expectListSet(
  page: Page,
  reads: ListReads,
  changedAt: number,
  shape: ListShape,
  words: readonly string[],
  before: ListShape
): Promise<void> {
  await expect
    .poll(() => wordsOf(page), "the address holds the control's value")
    .toEqual([...words].sort());
  const expected = await serverEntries(page, shape);
  expect(rowKeys(expected).length, "the server lists rows for the control").toBeGreaterThan(0);
  expect(
    rowKeys(expected),
    "the control changes what the server lists (it decides this row's scope)"
  ).not.toEqual(rowKeys(await serverEntries(page, before)));
  expect(await readList(page, reads), "the rows the control's list shows").toEqual(expected);
  const identity = identityOf(listQuery(shape));
  const sent = reads.since(changedAt);
  expect(sent.length, "the list read its rows").toBeGreaterThan(0);
  expect(
    [...new Set(sent.map((read) => read.list))],
    "every read since the control names its parameters"
  ).toEqual([identity]);

  const direct = await page.context().newPage();
  try {
    const directReads = watchListReads(direct);
    await direct.goto(page.url());
    expect(await readList(direct, directReads), "the rows of the address opened directly").toEqual(
      expected
    );
    expect(
      [...new Set(directReads.all.map((read) => read.list))],
      "the address opened directly reads the same list"
    ).toEqual([identity]);
  } finally {
    await direct.close();
  }
}

/** Opens `address` and waits until its list has drawn and read what it shows. */
async function openList(page: Page, reads: ListReads, address: string): Promise<void> {
  await page.goto(address);
  await expect(page.locator("[data-issue-key]").first()).toBeVisible();
  await reads.settled();
}

// SLOW(>=2s): the seed writes 350 issues through the API at 8 writes in flight.
test("the sidebar's Issues row opens /issues, and is the row shown selected there @phone", async ({
  page,
}) => {
  const seed = await seedIssuesList();
  await page.goto("/");
  await openRail(page);
  const rail = page
    .getByRole("dialog", { name: "Navigation" })
    .or(page.getByRole("complementary", { name: "Navigation" }));
  const issues = rail.getByRole("link", { name: /^Issues\b/ });
  await expect(issues).not.toHaveAttribute("aria-current", "page");
  await issues.click();
  await expect(page).toHaveURL(/\/issues$/);
  await expect(listRow(page, seed.a1)).toBeVisible();
  await openRail(page);
  await expect(issues).toHaveAttribute("aria-current", "page");
});

// SLOW(>=2s): the seed writes 350 issues, and each view is read to its end twice.
test("each view chip writes its view into the address and sends its filter, and the address opened directly shows the same rows @phone", async ({
  page,
}) => {
  test.setTimeout(5 * 60_000);
  await seedIssuesList();
  const reads = watchListReads(page);
  await openList(page, reads, "/issues");
  await expect(viewChip(page, "All")).toHaveAttribute("aria-pressed", "true");
  let before: ListShape = { view: "all" };
  for (const [name, view] of [
    ["Mine", "mine"],
    ["Triage", "triage"],
    ["Pinned", "pinned"],
    ["All", "all"],
  ] as const) {
    const changedAt = Date.now();
    await viewChip(page, name).click();
    await expect(viewChip(page, name)).toHaveAttribute("aria-pressed", "true");
    const words = view === "all" ? [] : [`view=${view}`];
    await expectListSet(page, reads, changedAt, { view }, words, before);
    before = { view };
  }
});

/** Each filter, the option its control offers, the address word it writes and the list it sets,
 *  from the bare address. */
const FILTERS: readonly {
  label: FilterLabel;
  option: string;
  word: string;
  shape: ListShape;
}[] = [
  {
    label: "Project",
    option: LIST_PROJECTS.b,
    shape: { project: [LIST_PROJECTS.b] },
    word: `project=${LIST_PROJECTS.b}`,
  },
  {
    label: "Status",
    option: "In progress",
    shape: { status: ["in_progress"] },
    word: "status=in_progress",
  },
  { label: "Priority", option: "P0", shape: { priority: ["0"] }, word: "priority=0" },
  {
    label: "Has label",
    option: LIST_LABEL,
    shape: { label: [LIST_LABEL] },
    word: `label=${LIST_LABEL}`,
  },
  {
    label: "Does not have label",
    option: LIST_LABEL,
    shape: { nolabel: [LIST_LABEL] },
    word: `nolabel=${LIST_LABEL}`,
  },
  {
    label: "Assignee",
    option: LIST_OTHER,
    shape: { assignee: LIST_OTHER },
    word: `assignee=${LIST_OTHER}`,
  },
];

for (const filter of FILTERS) {
  // SLOW(>=2s): the seed writes 350 issues, and the filtered list is read to its end twice.
  test(`the ${filter.label} filter writes ${filter.word} into the address and sends it to the server, and the address opened directly shows the same rows @phone`, async ({
    page,
  }) => {
    test.setTimeout(3 * 60_000);
    await seedIssuesList();
    const reads = watchListReads(page);
    await openList(page, reads, "/issues");
    const changedAt = Date.now();
    await pickListControl(page, filter.label, filter.option);
    await expectListSet(page, reads, changedAt, filter.shape, [filter.word], { view: "all" });
  });
}

// SLOW(>=2s): the seed writes 350 issues, and R's own issues are read to their end twice under
// each grouping.
test("each grouping writes its group into the address and sends it to the server, and the address opened directly shows the same rows @phone", async ({
  page,
}) => {
  test.setTimeout(5 * 60_000);
  await seedIssuesList();
  const reads = watchListReads(page);
  // From R's own issues: they span every project R sees, every status and every priority, over
  // more than one page.
  await openList(page, reads, "/issues?view=mine");
  let before: ListShape = { view: "mine" };
  for (const [option, group] of [
    ["Project", "project"],
    ["Status", "status"],
    ["Priority", "priority"],
    ["Nothing", "none"],
  ] as const) {
    const changedAt = Date.now();
    await pickListControl(page, "Group by", option);
    const shape: ListShape = { group, view: "mine" };
    const words = group === "none" ? ["view=mine"] : ["view=mine", `group=${group}`];
    await expectListSet(page, reads, changedAt, shape, words, before);
    before = shape;
  }
});

// SLOW(>=2s): the seed writes 350 issues, and R's own issues are read to their end twice in each
// order.
test("each order writes its sort into the address and sends it to the server, and the address opened directly shows the same rows @phone", async ({
  page,
}) => {
  test.setTimeout(5 * 60_000);
  await seedIssuesList();
  const reads = watchListReads(page);
  await openList(page, reads, "/issues?view=mine");
  let before: ListShape = { view: "mine" };
  for (const [option, sort] of [
    ["Priority", "priority"],
    ["Last updated", "-updated"],
    ["Created", "-created"],
    ["Board order", "rank"],
  ] as const) {
    const changedAt = Date.now();
    await pickListControl(page, "Sort by", option);
    const shape: ListShape = { sort, view: "mine" };
    const words = sort === "rank" ? ["view=mine"] : ["view=mine", `sort=${sort}`];
    await expectListSet(page, reads, changedAt, shape, words, before);
    before = shape;
  }
});

// SLOW(>=2s): the seed writes 350 issues, and the list is read to its end at each of six stops.
test("a reload keeps the list's address and rows, and back and forward walk three control changes @phone", async ({
  page,
}) => {
  test.setTimeout(5 * 60_000);
  await seedIssuesList();
  const reads = watchListReads(page);
  await openList(page, reads, "/issues");

  /** Holds that the page stands on `shape` with `words` in its address and shows the server's
   *  rows for it. */
  const expectAt = async (shape: ListShape, words: readonly string[]) => {
    await expect.poll(() => wordsOf(page)).toEqual([...words].sort());
    expect(await readList(page, reads)).toEqual(await serverEntries(page, shape));
  };
  const mine: ListShape = { view: "mine" };
  const grouped: ListShape = { group: "project", view: "mine" };
  const ordered: ListShape = { group: "project", sort: "-created", view: "mine" };

  await viewChip(page, "Mine").click();
  await expectAt(mine, ["view=mine"]);
  await pickListControl(page, "Group by", "Project");
  await expectAt(grouped, ["view=mine", "group=project"]);
  await pickListControl(page, "Sort by", "Created");
  await expectAt(ordered, ["view=mine", "group=project", "sort=-created"]);

  await page.reload();
  await expectAt(ordered, ["view=mine", "group=project", "sort=-created"]);
  await page.goBack();
  await expectAt(grouped, ["view=mine", "group=project"]);
  await page.goBack();
  await expectAt(mine, ["view=mine"]);
  await expect(viewChip(page, "Mine")).toHaveAttribute("aria-pressed", "true");
  await page.goForward();
  await expectAt(grouped, ["view=mine", "group=project"]);
  await page.goForward();
  await expectAt(ordered, ["view=mine", "group=project", "sort=-created"]);
});
