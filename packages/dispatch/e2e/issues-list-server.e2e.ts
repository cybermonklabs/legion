/** Check c-server of the Issues list across projects at /issues: R
 *  reads `GET /api/v2/issues`, the route the list reads, through R's own signed-in browser context
 *  (`context.request`, which carries that context's session), with the assignee filter `me`, the
 *  label exclusion of L, and each order with and without each grouping, each to its last page as
 *  the list reads its pages: the first from the start, each later one after the position of the
 *  next-to-last row read before it (`readListPages`); then the same with C named as the project
 *  filter. Each read is compared with what the client computes from the reference read,
 *  `GET /api/v1/issues` with no page bound as alice, who sees every project (`referenceIssues`,
 *  `expectedEntries` in `e2e/issues-list-seed.ts`).
 *
 *  It runs on the harness, and on the local instance `bun run dispatch:local` starts, with the
 *  command that instance prints to run a spec (`DISPATCH_E2E_REUSE_SERVERS=1` and its ports),
 *  naming `e2e/issues-list-server.e2e.ts --project=chromium`.
 *  @stack real the server's list applies the assignee filter, the label exclusion, each order and
 *  grouping and the reader's visibility to every page, total and group it answers */
import {
  controlSet,
  type ListGrouping,
  type ListSort,
} from "../web/src/features/issues-list/list-declaration";
import { listIssuesV2 } from "./api";
import {
  expectedEntries,
  expectedIssues,
  LIST_LABEL,
  LIST_PAGE,
  LIST_PROJECTS,
  LIST_READER,
  type ListShape,
  listQuery,
  readListPages,
  referenceIssues,
  rowKeys,
  SHOWN_PROJECTS,
  seedIssuesList,
} from "./issues-list-seed";
import { expect, test } from "./test";

test.use({ signedIn: LIST_READER });

/** The four orders the list sends, and its groupings: none and the three. */
const SORTS: readonly ListSort[] = controlSet.sort.options.map(({ value }) => value);
const GROUPS: readonly ListGrouping[] = controlSet.group.options.map(({ value }) => value);

/** The reads of step 1, each under every order and grouping. */
const FILTERS: readonly { name: string; shape: ListShape }[] = [
  { name: "no filter", shape: {} },
  { name: "the assignee me", shape: { assignee: "me" } },
  { name: "the label exclusion of L", shape: { nolabel: [LIST_LABEL] } },
];

/** Every list of step 1: each filter in each order, with and without each grouping. */
const LISTS = FILTERS.flatMap((filter) =>
  SORTS.flatMap((sort) =>
    GROUPS.map((group) => ({
      name: `${filter.name}, sort=${sort}, group=${group}`,
      shape: { ...filter.shape, group, sort },
    }))
  )
);

// SLOW(>=2s): the seed writes 350 issues through the API, and the row reads 48 lists to their
// last pages.
test("each read of R through its signed-in context, joined over its pages, is the reference read's issues of A and B for that filter, order and grouping, each once", async ({
  context,
}) => {
  test.setTimeout(5 * 60_000);
  const seed = await seedIssuesList();
  // Step 3: the whole list once, with no page bound, as a credential that sees every project.
  const reference = await referenceIssues(seed);
  const everything = expectedIssues(reference, {}, seed).length;
  expect(everything, "R's whole list spans more than one page").toBeGreaterThan(LIST_PAGE);

  for (const { name, shape } of LISTS) {
    const expected = rowKeys(expectedEntries(reference, shape, seed));
    // What decides this read's scope: it lists rows, a filter narrows what no filter lists, and
    // C holds issues it would list were C shown, so a read that let C in would differ.
    expect(expected.length, `${name}: R's list holds rows`).toBeGreaterThan(0);
    if (shape.assignee !== undefined || shape.nolabel !== undefined) {
      expect(expected.length, `${name}: the filter narrows the list`).toBeLessThan(everything);
    }
    expect(
      expectedIssues(reference, shape, seed, [LIST_PROJECTS.c]).length,
      `${name}: C holds issues the list would show were C seen`
    ).toBeGreaterThan(0);

    const { items, pages } = await readListPages(shape, context.request);
    const keys = items.map((issue) => issue.key);
    expect(new Set(keys).size, `${name}: each issue once`).toBe(keys.length);
    expect(keys, `${name}: the pages joined, in order`).toEqual(expected);
    for (const page of pages) {
      expect(page.total, `${name}: the total counts R's list alone`).toBe(expected.length);
      expect(page.visible_projects, `${name}: the projects R sees`).toEqual([...SHOWN_PROJECTS]);
    }
  }
});

// SLOW(>=2s): the seed writes 350 issues through the API, and the row reads 96 pages.
test("R's reads with C named as the project filter answer no issue of C and count none, and R's totals count none of C", async ({
  context,
}) => {
  const seed = await seedIssuesList();
  const reference = await referenceIssues(seed);
  for (const { name, shape } of LISTS) {
    const hidden = await listIssuesV2(listQuery({ ...shape, project: [LIST_PROJECTS.c] }), {
      via: context.request,
    });
    expect(hidden.items ?? [], `${name}, project=C: no issue of C`).toEqual([]);
    expect(hidden.total, `${name}, project=C: a total of none`).toBe(0);
    expect(hidden.visible_projects, `${name}, project=C: the projects R sees`).toEqual([
      ...SHOWN_PROJECTS,
    ]);

    const shown = await listIssuesV2(listQuery(shape), { via: context.request });
    expect(shown.total, `${name}: the total counts none of C`).toBe(
      expectedIssues(reference, shape, seed).length
    );
  }
});
