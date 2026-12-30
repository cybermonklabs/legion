/** @stack real The cross-project filters read and narrow the server list. */
import { ISSUE_LABEL_MAX } from "@legion/contracts/dispatch-api-constants";
import { baseUrl, createIssue, createProject, patchIssue, putIssueState } from "./api";
import { openFilterPanel, pickFromList } from "./filters";
import { sql } from "./psql";
import { expect, type Page, type Response, test } from "./test";
import { expectQueriesSettled, watchApiRequests } from "./traffic";
import { asUser, signIn } from "./users";

async function enableIssuesAcross(page: Page): Promise<void> {
  await page.setViewportSize({ width: 1440, height: 900 });
  await page.goto("/settings");
  await page
    .getByRole("region", { name: "Preview" })
    .getByRole("checkbox", { exact: true, name: "Issues across projects" })
    .check();
}

async function listRead(
  page: Page,
  address: string,
  filters: string,
  change: () => Promise<unknown>
): Promise<void> {
  const response = page.waitForResponse((answer) => {
    const url = new URL(answer.url());
    return url.pathname === "/api/v2/issues" && answer.request().method() === "GET";
  });
  await change();
  const read = await response;
  expect(read.status()).toBe(200);
  const expected = new URLSearchParams(`limit=100&offset=0&sort=rank&${filters}`);
  const actual = new URL(read.url()).searchParams;
  expected.sort();
  actual.sort();
  expect(String(actual)).toBe(String(expected));
  await expect(page).toHaveURL(new URL(address, page.url()).href);
}

async function pickFilter(page: Page, name: string, value: string): Promise<void> {
  const panel = await openFilterPanel(page);
  await pickFromList(panel.getByRole("button", { name, exact: true }), value);
  await page.keyboard.press("Escape");
}

// SLOW(>=2s): creates two projects and issues, enables the preview, and visits three views.
test("Triage and Pinned narrow the Issues list and All restores the open list", async ({
  page,
}) => {
  await createProject({ key: "AA", name: "Alpha" });
  await createProject({ key: "BB", name: "Beta" });
  const triage = await createIssue({ project: "AA", title: "Needs triage" });
  const todo = await createIssue({ project: "BB", title: "Ready to start" });
  await patchIssue(triage.key, { status: "triage" });
  await patchIssue(todo.key, { status: "todo" });
  await putIssueState(todo.key, { pinned: true }, { login: "alice" });
  await enableIssuesAcross(page);
  const rows = page
    .getByRole("table", { name: "Issues across projects" })
    .locator("[data-issue-row]");
  const view = page.getByRole("group", { name: "Issues view" });
  await listRead(page, "/issues", "open=true", () => page.goto("/issues"));
  await expect(rows).toHaveCount(2);

  await listRead(page, "/issues?view=triage", "status=triage", () =>
    view.getByRole("button", { name: "Triage", exact: true }).click()
  );
  await expect(rows).toHaveCount(1);
  await expect(rows.first()).toHaveAttribute("data-issue-row", triage.key);
  await expect(page.getByText("1 issue in board order.")).toBeVisible();
  const triageFilters = await openFilterPanel(page);
  const status = triageFilters.getByRole("button", { name: "Status", exact: true });
  await expect(status).toHaveAttribute("aria-disabled", "true");
  await status.press("Enter");
  await expect(status).toHaveAttribute("aria-expanded", "false");
  await status.click({ force: true });
  await expect(status).toHaveAttribute("aria-expanded", "false");
  await expect(page.getByRole("listbox")).toHaveCount(0);
  await expect(status).toBeFocused();
  await page.keyboard.press("Escape");

  await listRead(page, "/issues?view=pinned", "open=true&pinned=true", () =>
    view.getByRole("button", { name: "Pinned", exact: true }).click()
  );
  await expect(rows).toHaveCount(1);
  await expect(rows.first()).toHaveAttribute("data-issue-row", todo.key);
  await expect(page.getByText("1 open issue in board order.")).toBeVisible();

  await listRead(page, "/issues", "open=true", () =>
    view.getByRole("button", { name: "All", exact: true }).click()
  );
  await expect(rows).toHaveCount(2);

  await page.goBack();
  await expect(view.getByRole("button", { name: "Pinned", exact: true })).toHaveAttribute(
    "aria-pressed",
    "true"
  );
  await expect(rows).toHaveCount(1);
  await expect(rows.first()).toHaveAttribute("data-issue-row", todo.key);
  await page.goForward();
  await expect(view.getByRole("button", { name: "All", exact: true })).toHaveAttribute(
    "aria-pressed",
    "true"
  );
  await expect(rows).toHaveCount(2);
});

// SLOW(>=2s): seeds cross-project issues, applies five filters, and reloads the filtered address.
test("project, status, priority, label and search compose in the address and survive reload", async ({
  page,
}) => {
  await createProject({ key: "AA", name: "Alpha" });
  await createProject({ key: "BB", name: "Beta" });
  const selected = await createIssue({
    project: "BB",
    title: "Selected issue",
    priority: 1,
    labels: ["reviewable"],
  });
  await patchIssue(selected.key, { status: "todo" });
  await createIssue({ project: "BB", title: "Other issue", priority: 1 });
  await createIssue({
    project: "AA",
    title: "Selected in Alpha",
    priority: 1,
    labels: ["reviewable"],
  });
  await enableIssuesAcross(page);
  await listRead(page, "/issues", "open=true", () => page.goto("/issues"));
  const rows = page
    .getByRole("table", { name: "Issues across projects" })
    .locator("[data-issue-row]");
  await expect(rows).toHaveCount(3);

  let address = "project=BB";
  await listRead(page, `/issues?${address}`, `open=true&${address}`, () =>
    pickFilter(page, "Project", "BB · Beta")
  );
  address += "&status=todo";
  await listRead(page, `/issues?${address}`, address, () => pickFilter(page, "Status", "Todo"));
  address += "&priority=1";
  await listRead(page, `/issues?${address}`, address, () => pickFilter(page, "Priority", "P1"));
  const beforeLabel = page.url();
  const traffic = watchApiRequests(page);
  const tooLong = "x".repeat(ISSUE_LABEL_MAX + 1);
  address += "&label=reviewable";
  await listRead(page, `/issues?${address}`, address, async () => {
    const panel = await openFilterPanel(page);
    await panel.getByRole("button", { name: "Has label", exact: true }).click();
    const entry = page.getByRole("combobox", { name: "Label name", exact: true });
    await entry.fill(tooLong);
    await entry.press("Enter");
    await expect(entry).toHaveAttribute("aria-invalid", "true");
    await expect(entry).toHaveValue(tooLong);
    await expect(
      page.getByRole("option", { name: `Add label "${tooLong}"`, exact: true })
    ).toHaveCount(0);
    await expect(page).toHaveURL(beforeLabel);
    await entry.fill("reviewable");
    await page.getByRole("option", { name: 'Add label "reviewable"', exact: true }).click();
    await page.keyboard.press("Escape");
  });
  expect(
    traffic.requests.filter(({ path }) =>
      new URL(path, page.url()).searchParams.getAll("label").includes(tooLong)
    )
  ).toEqual([]);
  address += "&q=Selected+issue";
  await listRead(page, `/issues?${address}`, address, () =>
    page.getByRole("searchbox", { name: "Search issues", exact: true }).fill("Selected issue")
  );
  await expect(rows).toHaveCount(1);
  await expect(rows.first()).toHaveAttribute("data-issue-row", selected.key);

  await listRead(page, `/issues?${address}`, address, () => page.reload());
  await expect(rows).toHaveCount(1);
  await expect(rows.first()).toHaveAttribute("data-issue-row", selected.key);
});

// SLOW(>=2s): seeds three generations across two projects and switches hierarchy filters.
test("Roots only and direct Parent replace one another across projects", async ({ page }) => {
  await createProject({ key: "AA", name: "Alpha" });
  await createProject({ key: "BB", name: "Beta" });
  const root = await createIssue({ project: "AA", title: "Root" });
  const child = await createIssue({ project: "BB", title: "Child", parent: root.key });
  await createIssue({ project: "AA", title: "Grandchild", parent: child.key });
  await enableIssuesAcross(page);
  await listRead(page, "/issues", "open=true", () => page.goto("/issues"));
  const rows = page
    .getByRole("table", { name: "Issues across projects" })
    .locator("[data-issue-row]");
  await expect(rows).toHaveCount(3);
  const panel = await openFilterPanel(page);
  const roots = panel.getByRole("button", { name: "Roots only", exact: true });
  await listRead(page, "/issues?roots=1", "open=true&roots=true", () => roots.click());
  await expect(rows).toHaveCount(1);
  await expect(rows.first()).toHaveAttribute("data-issue-row", root.key);

  await panel.getByRole("searchbox", { name: "Parent", exact: true }).fill(root.key);
  await listRead(page, `/issues?parent=${root.key}`, `open=true&parent=${root.key}`, () =>
    panel.getByRole("button", { name: "Set parent", exact: true }).click()
  );
  await expect(rows).toHaveCount(1);
  await expect(rows.first()).toHaveAttribute("data-issue-row", child.key);

  await listRead(page, "/issues?roots=1", "open=true&roots=true", () => roots.click());
  await expect(rows).toHaveCount(1);
  await expect(rows.first()).toHaveAttribute("data-issue-row", root.key);
});

// SLOW(>=2s): writes 300 leaves and walks four real cursor pages on desktop and phone.
test("hierarchy: Roots, Direct children and Whole subtree use the reader's tree on every page @phone", async ({
  page,
  context,
  browser,
}, info) => {
  test.setTimeout(10 * 60_000);
  await createProject({ key: "AA", name: "Alpha" });
  await createProject({ key: "BB", name: "Beta" });
  await createProject({ key: "CC", name: "Private" });
  const root = await createIssue({ project: "AA", title: "Roadmap" });
  const outside = await createIssue({ project: "AA", title: "Payroll" });
  const first = await createIssue({ project: "AA", title: "Integrations", parent: root.key });
  const branch = await createIssue({ project: "BB", title: "Imports", parent: root.key });
  const hidden = await createIssue({ project: "CC", title: "Acquisition", parent: root.key });
  const excluded = await createIssue({
    project: "BB",
    title: "Old protocol",
    parent: first.key,
    labels: ["skip-hierarchy"],
  });
  const separated = await createIssue({ project: "AA", title: "Inventory", parent: hidden.key });
  const branchProjectLeaves: string[] = [];
  const otherProjectLeaves: string[] = [];
  for (let n = 1; n <= 300; n++) {
    const inBranchProject = n % 2 === 0;
    const leaf = await createIssue({
      project: inBranchProject ? "BB" : "AA",
      title: `Canopyfixture${n}`,
      parent: branch.key,
    });
    (inBranchProject ? branchProjectLeaves : otherProjectLeaves).push(leaf.key);
  }
  const deep = await createIssue({
    project: "AA",
    title: "Archive",
    parent: excluded.key,
    priority: 2,
  });
  await patchIssue(deep.key, { rank: { before: branch.key } });
  const lastLeaf = otherProjectLeaves.at(-1);
  if (lastLeaf === undefined) throw new Error("The hierarchy has no leaves outside the branch project.");
  await patchIssue(excluded.key, { rank: { after: lastLeaf } });
  await patchIssue(root.key, { rank: { after: excluded.key } });
  await patchIssue(first.key, { rank: { after: root.key } });
  await sql("update projects set owner='alice', visibility='private' where key='CC'");

  const subtree = [
    deep.key, branch.key, ...branchProjectLeaves, ...otherProjectLeaves, excluded.key, first.key,
  ];
  const completeOrder = [
    deep.key, branch.key, hidden.key, ...branchProjectLeaves,
    outside.key, separated.key, ...otherProjectLeaves, excluded.key, root.key, first.key,
  ];
  const ownerSubtree = [
    deep.key, branch.key, hidden.key, ...branchProjectLeaves,
    separated.key, ...otherProjectLeaves, excluded.key, first.key,
  ];
  expect(subtree).toHaveLength(304);
  expect(root.labels ?? []).not.toContain("epic");
  expect(deep.priority).toBe(2);
  const subAddress = `/issues?parent=${root.key}&subtree=1`;
  const forms = {
    roots: { address: "/issues?roots=1", query: "roots=true", keys: [outside.key, separated.key, root.key] },
    direct: {
      address: `/issues?parent=${root.key}`,
      query: `parent=${root.key}`,
      keys: [branch.key, first.key],
    },
    subtree: { address: subAddress, query: `ancestor=${root.key}`, keys: subtree },
    filtered: {
      address: `${subAddress}&without_label=skip-hierarchy`,
      query: `ancestor=${root.key}&without_label=skip-hierarchy`,
      keys: subtree.filter((key) => key !== excluded.key),
    },
  };
  const receipts: unknown[] = [];
  const table = page.getByRole("table", { name: "Issues across projects" });
  const traffic = watchApiRequests(page);
  const isList = (response: Response) =>
    response.request().method() === "GET" && new URL(response.url()).pathname === "/api/v2/issues";
  async function apply(form: (typeof forms)[keyof typeof forms], action: () => Promise<unknown>) {
    let reading = page.waitForResponse(isList);
    await action();
    let cursor: string | null = null;
    for (let start = 0; start < form.keys.length; start += 100) {
      const response = await reading;
      const url = new URL(response.url());
      const answer = await response.json();
      const keys = answer.items?.map(({ key }: { key: string }) => key);
      receipts.push({ query: url.search, status: response.status(), total: answer.total, keys, next: answer.next_cursor });
      expect(response.status()).toBe(200);
      const query = new URLSearchParams(`limit=100&open=true&sort=rank&${form.query}`);
      if (cursor === null) query.set("offset", "0");
      else query.set("cursor", cursor);
      query.sort();
      url.searchParams.sort();
      expect(url.searchParams.toString()).toBe(query.toString());
      expect(answer).toMatchObject({ total: form.keys.length, limit: 100 });
      expect(keys).toEqual(form.keys.slice(start, start + 100));
      cursor = answer.next_cursor;
      if (start + 100 >= form.keys.length) {
        expect(cursor).toBeNull();
      } else {
        expect(cursor).toEqual(expect.any(String));
        expect(cursor).not.toBe("");
        reading = page.waitForResponse(isList);
        await page.getByRole("button", { name: "Show more", exact: true }).click();
      }
    }
    await expect(page).toHaveURL(new URL(form.address, baseUrl).href);
    await expectQueriesSettled(page, traffic, () =>
      expect(table).toHaveAttribute("aria-rowcount", String(form.keys.length + 1))
    );
    await page.getByTestId("issues-across-scroll").evaluate((element) => {
      element.scrollTop = element.scrollHeight;
    });
    await expect(table.locator(`[data-issue-row="${form.keys.at(-1)}"]`)).toBeVisible();
    await expect(page.getByText(`${form.keys.length} open issues in board order.`, { exact: true })).toBeVisible();
  }

  const owner = await asUser(browser, "alice", { baseURL: baseUrl });
  try {
    const reference = await owner.request.get("/api/v1/issues?order=rank");
    expect(reference.status()).toBe(200);
    const complete = ((await reference.json()) as { key: string }[]).map(({ key }) => key);
    const persisted = (await sql(
      'select key from issues order by rank collate "C", created_at, key collate "C"'
    )).split("\n");
    await info.attach("stored board order", {
      body: JSON.stringify({ expected: completeOrder, persisted, v1: complete }),
      contentType: "application/json",
    });
    expect(completeOrder).toHaveLength(308);
    expect(persisted, "board order stored after the rank PATCHes").toEqual(completeOrder);
    expect(complete, "Alice's V1 board order after the rank PATCHes").toEqual(completeOrder);
    for (const form of Object.values(forms)) {
      expect(complete.filter((key) => form.keys.includes(key))).toEqual(form.keys);
    }

    await signIn(context, "bob");
    await page.goto("/settings");
    const preview = page.getByRole("region", { name: "Preview" });
    const preference = preview.getByRole("checkbox", { name: "Issues across projects", exact: true });
    await expect(preference).not.toBeChecked();
    await preview.locator("label").filter({ hasText: /^Issues across projects$/ }).click();
    await expect(preference).toBeChecked();
    await page.goto("/issues");
    await expect(table).toBeVisible();

    async function selectRoots() {
      const panel = await openFilterPanel(page);
      await panel.getByRole("button", { name: "Roots only", exact: true }).click();
      await page.keyboard.press("Escape");
    }
    await apply(forms.roots, selectRoots);
    const rootPage = await page.request.get(`/api/v2/issues?open=true&sort=rank&${forms.roots.query}`);
    expect(rootPage.status()).toBe(200);
    const detached = (await rootPage.json()).items.find(({ key }: { key: string }) => key === separated.key);
    expect(detached).toMatchObject({ key: separated.key, parent: null });
    expect(detached.ancestors ?? []).toEqual([]);
    expect((await page.request.get(`/api/v2/issues/${hidden.key}`)).status()).toBe(404);

    await apply(forms.direct, async () => {
      const panel = await openFilterPanel(page);
      await panel.getByRole("searchbox", { name: "Parent", exact: true }).fill(root.key);
      await panel.getByRole("button", { name: "Set parent", exact: true }).click();
      await page.keyboard.press("Escape");
    });
    await apply(forms.subtree, async () => {
      const panel = await openFilterPanel(page);
      await panel.getByRole("button", { name: "Whole subtree", exact: true }).click();
      await page.keyboard.press("Escape");
    });
    await apply(forms.roots, selectRoots);
    await apply(forms.subtree, async () => {
      const panel = await openFilterPanel(page);
      await panel.getByRole("button", { name: "Whole subtree", exact: true }).click();
      await panel.getByRole("searchbox", { name: "Parent", exact: true }).fill(root.key);
      await panel.getByRole("button", { name: "Set parent", exact: true }).click();
      await page.keyboard.press("Escape");
    });
    await apply(forms.filtered, async () => {
      const panel = await openFilterPanel(page);
      await panel.getByRole("button", { name: "Does not have label", exact: true }).click();
      await page.getByRole("combobox", { name: "Label name", exact: true }).fill("skip-hierarchy");
      await page.getByRole("option", { name: 'Add label "skip-hierarchy"', exact: true }).click();
      await page.keyboard.press("Escape");
    });
    await apply(forms.subtree, () => page.goBack());
    await apply(forms.filtered, () => page.goForward());
    for (const form of Object.values(forms)) {
      await apply(form, () => page.goto(form.address));
      await apply(form, () => page.reload());
    }

    async function checkOffsets(reader: typeof page.request, query: string, expected: string[]) {
      for (let offset = 0; offset < expected.length; offset += 100) {
        const path = `/api/v2/issues?open=true&sort=rank&${query}&limit=100&offset=${offset}`;
        const response = await reader.get(path);
        expect(response.status(), path).toBe(200);
        const answer = await response.json();
        expect(answer).toMatchObject({ total: expected.length, limit: 100, offset });
        expect(answer.items.map(({ key }: { key: string }) => key)).toEqual(expected.slice(offset, offset + 100));
      }
    }
    await checkOffsets(owner.request, forms.subtree.query, ownerSubtree);
    await checkOffsets(page.request, forms.subtree.query, subtree);
  } finally {
    await info.attach("hierarchy browser cursor pages", {
      body: JSON.stringify({ forms, receipts }, null, 2),
      contentType: "application/json",
    });
    await owner.close();
  }
});
