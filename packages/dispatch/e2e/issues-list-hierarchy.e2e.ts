/** @stack real The API supplies the hierarchy, total, one board order and each opaque cursor. */
import { baseUrl, createIssue, createProject, patchIssue } from "./api";
import { openFilterPanel } from "./filters";
import {
  enableIssuesAcross,
  expectPage,
  isIssuesRead,
  type IssuePage,
  issuePageParams,
  PAGE_LIMIT,
  readIssueKeys,
} from "./issues-list-cursor";
import { sql } from "./psql";
import { expect, type Page, test } from "./test";
import { asUser } from "./users";

const EXCLUDED_LABEL = "skip-hierarchy";
const BOARD_QUERY = "open=true&sort=rank";

test.use({ signedIn: "bob" });

async function seedHierarchy() {
  await createProject({ key: "AA", name: "Alpha" });
  await createProject({ key: "BB", name: "Beta" });
  await createProject({ key: "CC", name: "Hidden projects" });
  const root = await createIssue({ project: "AA", title: "A root without an epic label" });
  const outside = await createIssue({ project: "AA", title: "Unrelated root" });
  const first = await createIssue({ project: "AA", title: "First child", parent: root.key });
  const branch = await createIssue({ project: "BB", title: "Wide branch", parent: root.key });
  const hidden = await createIssue({
    project: "CC",
    title: "Private intermediate",
    parent: root.key,
  });
  const excluded = await createIssue({
    project: "BB",
    title: "Grandchild with the excluded label",
    parent: first.key,
    labels: [EXCLUDED_LABEL],
  });
  const separated = await createIssue({
    project: "AA",
    title: "Visible below a private parent",
    parent: hidden.key,
  });
  const leaves: string[] = [];
  for (let i = 0; i < 300; i++) {
    const leaf = await createIssue({
      project: i % 2 === 0 ? "AA" : "BB",
      title: `Cross-project leaf ${i + 1}`,
      parent: branch.key,
    });
    leaves.push(leaf.key);
  }
  const deep = await createIssue({
    project: "AA",
    title: "Deep child with its own priority",
    parent: excluded.key,
    priority: 2,
  });
  await patchIssue(deep.key, { rank: { before: branch.key } });
  await patchIssue(excluded.key, { rank: { after: leaves.at(-1)! } });
  await patchIssue(root.key, { rank: { after: excluded.key } });
  await patchIssue(first.key, { rank: { after: root.key } });
  await sql("update projects set owner='alice', visibility='private' where key='CC'");

  return { root, outside, first, branch, hidden, excluded, separated, deep, leaves };
}

type ReadReceipt = {
  search: string;
  status: number;
  total: number;
  keys: string[];
  next: string | null;
};

async function readBrowserList(
  page: Page,
  filters: URLSearchParams,
  expected: readonly string[],
  start: () => Promise<unknown>,
  receipts: ReadReceipt[]
): Promise<void> {
  // Capture by page and request order before comparing the whole query. Selecting on the
  // expected filter would turn a wrong parameter into a timeout and hide the actual request.
  let response = page.waitForResponse(isIssuesRead);
  await start();
  let cursor: string | undefined;
  let depth = 0;
  for (;;) {
    const received = await response;
    const url = new URL(received.url());
    expect(received.status(), url.search).toBe(200);
    const answer = (await received.json()) as IssuePage;
    receipts.push({
      search: url.search,
      status: received.status(),
      total: answer.total,
      keys: (answer.items ?? []).map(({ key }) => key),
      next: answer.next_cursor,
    });
    const expectedParams = issuePageParams(filters, cursor);
    expectedParams.sort();
    url.searchParams.sort();
    expect(url.searchParams.toString()).toBe(expectedParams.toString());
    expectPage(answer, expected, depth);
    if (answer.next_cursor === null) break;
    depth += PAGE_LIMIT;
    cursor = answer.next_cursor;
    response = page.waitForResponse(isIssuesRead);
    const next = page.getByRole("button", { name: "Show more", exact: true });
    await next.click();
  }
  await expect(
    page.getByText(`${expected.length} open issues in board order.`, { exact: true })
  ).toBeVisible();
  const table = page.getByRole("table", { name: "Issues across projects" });
  await expect(table).toHaveAttribute("aria-rowcount", String(expected.length + 1));
  const final = expected.at(-1);
  if (!final) throw new Error("Hierarchy fixture unexpectedly has no rows");
  await page.getByTestId("issues-across-scroll").evaluate((element) => {
    element.scrollTop = element.scrollHeight;
  });
  await expect(table.locator(`[data-issue-row="${final}"]`)).toBeVisible();
}

async function selectRoots(page: Page): Promise<void> {
  const filter = await openFilterPanel(page);
  await filter.getByRole("button", { name: "Roots only", exact: true }).click();
  await page.keyboard.press("Escape");
}

async function selectParent(page: Page, key: string, subtree: boolean): Promise<void> {
  const filter = await openFilterPanel(page);
  const form = filter.getByRole("form", { name: "Parent filter", exact: true });
  const scope = form.getByRole("button", { name: "Whole subtree", exact: true });
  if ((await scope.getAttribute("aria-pressed")) !== String(subtree)) await scope.click();
  await form.getByRole("searchbox", { name: "Parent", exact: true }).fill(key);
  await form.getByRole("button", { name: "Set parent", exact: true }).click();
  await page.keyboard.press("Escape");
}

async function excludeLabel(page: Page): Promise<void> {
  const filter = await openFilterPanel(page);
  await filter.getByRole("button", { name: "Does not have label", exact: true }).click();
  await page.getByRole("combobox", { name: "Label name", exact: true }).fill(EXCLUDED_LABEL);
  await page.getByRole("option", { name: `Add label "${EXCLUDED_LABEL}"`, exact: true }).click();
  await page.keyboard.press("Escape");
}

// SLOW(>=2s): writes the 300-row branch through the API and walks the real cursor on every list.
test("hierarchy: Roots, Direct children and Whole subtree use the reader's tree on every page @phone", async ({
  page,
  browser,
}, info) => {
  test.setTimeout(10 * 60_000);
  const tree = await seedHierarchy();
  const roots = [tree.outside.key, tree.separated.key, tree.root.key];
  const direct = [tree.branch.key, tree.first.key];
  const subtree = [
    tree.deep.key,
    tree.branch.key,
    ...tree.leaves,
    tree.excluded.key,
    tree.first.key,
  ];
  const filtered = subtree.filter((key) => key !== tree.excluded.key);
  expect(subtree).toHaveLength(304);
  expect(tree.root.labels ?? []).not.toContain("epic");
  expect(tree.deep.priority).toBe(2);
  const completeOwnerOrder = [
    ...subtree,
    tree.outside.key,
    tree.separated.key,
    tree.root.key,
    tree.hidden.key,
  ];
  const forms = {
    roots: { address: "/issues?roots=1", params: `${BOARD_QUERY}&roots=true`, keys: roots },
    direct: {
      address: `/issues?parent=${tree.root.key}`,
      params: `${BOARD_QUERY}&parent=${tree.root.key}`,
      keys: direct,
    },
    subtree: {
      address: `/issues?parent=${tree.root.key}&subtree=1`,
      params: `${BOARD_QUERY}&ancestor=${tree.root.key}`,
      keys: subtree,
    },
    filtered: {
      address: `/issues?parent=${tree.root.key}&subtree=1&without_label=${EXCLUDED_LABEL}`,
      params: `${BOARD_QUERY}&ancestor=${tree.root.key}&without_label=${EXCLUDED_LABEL}`,
      keys: filtered,
    },
  };
  const receipts: ReadReceipt[] = [];
  const apply = async (form: (typeof forms)[keyof typeof forms], start: () => Promise<unknown>) => {
    await readBrowserList(page, new URLSearchParams(form.params), form.keys, start, receipts);
    await expect(page).toHaveURL(new URL(form.address, baseUrl).href);
  };

  await enableIssuesAcross(page);
  await page.goto("/issues");
  const owner = await asUser(browser, "alice", { baseURL: baseUrl });
  try {
    await test.step("roots expose the child below a private parent without exposing that ancestor", async () => {
      await apply(forms.roots, () => selectRoots(page));
      const answer = await page.request.get(
        `${baseUrl}/api/v2/issues?${forms.roots.params}&limit=100`
      );
      expect(answer.status()).toBe(200);
      const row = ((await answer.json()) as IssuePage).items?.find(
        (issue) => issue.key === tree.separated.key
      );
      expect(row?.key).toBe(tree.separated.key);
      expect(row?.parent ?? null).toBeNull();
      expect(row?.ancestors ?? []).toEqual([]);
    });
    await test.step("direct children and all four subtree pages follow separate server filters", async () => {
      await apply(forms.direct, () => selectParent(page, tree.root.key, false));
      await apply(forms.subtree, () => selectParent(page, tree.root.key, true));
    });
    await test.step("the last hierarchy control clears its alternative", async () => {
      await apply(forms.roots, () => selectRoots(page));
      await apply(forms.subtree, () => selectParent(page, tree.root.key, true));
    });
    await test.step("label exclusion keeps the deep child's own board place", async () => {
      await apply(forms.filtered, () => excludeLabel(page));
    });
    await test.step("direct addresses, reload, back and forward restore the hierarchy", async () => {
      for (const form of Object.values(forms)) {
        const opened = await page.context().newPage();
        try {
          await readBrowserList(
            opened,
            new URLSearchParams(form.params),
            form.keys,
            () => opened.goto(form.address),
            receipts
          );
          await readBrowserList(
            opened,
            new URLSearchParams(form.params),
            form.keys,
            () => opened.reload(),
            receipts
          );
        } finally {
          await opened.close();
        }
      }
      for (const [navigate, form] of [
        [() => page.goBack(), forms.subtree],
        [() => page.goBack(), forms.roots],
        [() => page.goForward(), forms.subtree],
        [() => page.goForward(), forms.filtered],
      ] as const) {
        await navigate();
        await expect(page).toHaveURL(new URL(form.address, baseUrl).href);
        await expect(
          page.getByText(new RegExp(`${form.keys.length} open issues in board order\\.$`))
        ).toBeVisible();
      }
    });
    await test.step("each signed page equals the independent unrestricted rank and hierarchy reference", async () => {
      const reference = await owner.request.get(`${baseUrl}/api/v1/issues?order=rank`);
      expect(reference.status()).toBe(200);
      const full = (await reference.json()) as { key: string }[];
      expect(Array.isArray(full)).toBe(true);
      expect(full).toHaveLength(completeOwnerOrder.length);
      expect(new Set(full.map(({ key }) => key))).toEqual(new Set(completeOwnerOrder));
      for (const form of Object.values(forms)) {
        expect(full.flatMap(({ key }) => (form.keys.includes(key) ? [key] : []))).toEqual(
          form.keys
        );
        expect(await readIssueKeys(page.request, new URLSearchParams(form.params))).toEqual(
          form.keys
        );
      }
      const ownerSubtree = await readIssueKeys(
        owner.request,
        new URLSearchParams(forms.subtree.params)
      );
      expect(ownerSubtree).toHaveLength(subtree.length + 2);
      expect(ownerSubtree).toContain(tree.hidden.key);
      expect(ownerSubtree).toContain(tree.separated.key);
      expect(
        ownerSubtree.filter((key) => key !== tree.hidden.key && key !== tree.separated.key)
      ).toEqual(subtree);
    });
  } finally {
    await info.attach("hierarchy browser cursor pages", {
      body: JSON.stringify({ forms, receipts }, null, 2),
      contentType: "application/json",
    });
    await owner.close();
  }
});
