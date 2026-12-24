/** @stack real The Issues page reads the signed-in person's issues from Dispatch. */
import { createIssue, createProject, patchIssue } from "./api";
import { sql } from "./psql";
import { expect, test } from "./test";
import { asUser } from "./users";

test("opens the cross-project Issues table in board order and opens an issue from it", async ({
  browser,
}, testInfo) => {
  await createProject({ key: "AA", name: "Alpha" });
  await createProject({ key: "BB", name: "Beta" });
  const second = await createIssue({ project: "AA", title: "Second on the board" });
  const first = await createIssue({ project: "BB", title: "First on the board" });
  await patchIssue(second.key, { status: "todo" });
  await patchIssue(first.key, { rank: { before: second.key } });
  const closed = await createIssue({ project: "BB", title: "Closed issue" });
  await patchIssue(closed.key, { status: "done" });

  const context = await asUser(browser, "alice", { viewport: { width: 1440, height: 900 } });
  try {
    const page = await context.newPage();
    const reads: URL[] = [];
    page.on("request", (request) => {
      const url = new URL(request.url());
      if (request.method() === "GET" && url.pathname === "/api/v2/issues") reads.push(url);
    });
    await page.goto("/issues");
    const table = page.getByRole("table", { name: "Issues across projects" });
    await expect(table).toBeVisible();
    const rows = table.locator('[data-list-part="issue-row"]');
    await expect(rows).toHaveCount(3);
    await expect(rows.nth(0)).toHaveAccessibleName(`${first.key} First on the board`);
    await expect(rows.nth(2)).toHaveAccessibleName(`${second.key} Second on the board`);
    await expect(rows.nth(0).getByRole("cell", { name: "BB", exact: true })).toBeVisible();
    await expect(rows.nth(2).getByRole("cell", { name: "AA", exact: true })).toBeVisible();
    expect(reads.map((url) => Object.fromEntries(url.searchParams))).toEqual([
      { limit: "100", sort: "rank" },
    ]);
    await expect(table.getByRole("row", { name: `${closed.key} Closed issue` })).toBeVisible();
    await page.screenshot({ path: testInfo.outputPath("issues-list.png") });
    await table.getByRole("link", { name: `${second.key} Second on the board` }).click();
    await expect(page).toHaveURL(new RegExp(`/issues/${second.key}(?:/|$)`));
    await page
      .getByRole("navigation", { name: "Navigation" })
      .getByRole("link", { name: /^Issues\b/ })
      .click();
    await expect(page).toHaveURL(/\/issues$/);
    await expect(table.getByRole("row", { name: `${first.key} First on the board` })).toBeVisible();
  } finally {
    await context.close();
  }
});

test("a restricted member's ranked Issues pages and totals include only their projects", async ({
  browser,
}) => {
  await createProject({ key: "AA", name: "Alpha" });
  await createProject({ key: "BB", name: "Beta" });
  await createProject({ key: "CC", name: "Private project" });
  await createProject({ key: "DD", name: "Unlisted public project" });
  const first = await createIssue({ project: "AA", title: "Visible first" });
  const second = await createIssue({ project: "BB", title: "Visible second" });
  const closed = await createIssue({ project: "AA", title: "Already closed" });
  await patchIssue(closed.key, { status: "done" });
  const hidden = await createIssue({ project: "CC", title: "Unseen private work" });
  const unlisted = await createIssue({ project: "DD", title: "Unlisted public work" });
  await patchIssue(first.key, { blocked_by: [hidden.key] });
  await patchIssue(second.key, { parent: hidden.key });
  await sql(
    "update projects set owner = 'alice', visibility = 'private' where key = 'CC'",
    "insert into people (email, member_kind) values ('bob', 'restricted') on conflict (email) do update set member_kind = excluded.member_kind",
    `insert into project_access (project_key, principal_kind, principal, added_by)
     values ('AA', 'person', 'bob', '{"kind":"user","id":"alice"}'),
            ('BB', 'person', 'bob', '{"kind":"user","id":"alice"}')`
  );

  const context = await asUser(browser, "bob", { viewport: { width: 1440, height: 900 } });
  try {
    expect((await context.request.get(`/api/v2/issues/${hidden.key}`)).status()).toBe(404);
    expect((await context.request.get(`/api/v2/issues/${unlisted.key}`)).status()).toBe(404);
    const read = async (cursor?: string) => {
      const response = await context.request.get("/api/v2/issues", {
        params: { limit: 1, open: true, sort: "rank", ...(cursor === undefined ? {} : { cursor }) },
      });
      expect(response.status(), "restricted reader can list their projects").toBe(200);
      return await response.json();
    };
    const pageOne = await read();
    expect(pageOne.items.map((issue: { key: string }) => issue.key)).toEqual([first.key]);
    expect(pageOne.total).toBe(2);
    expect(pageOne.next_cursor).toEqual(expect.any(String));
    expect(pageOne.items[0].blocked_by).toEqual([]);
    const refused = await context.request.get("/api/v2/issues", {
      params: { cursor: pageOne.next_cursor, limit: 1, offset: 1, open: true, sort: "rank" },
    });
    expect(refused.status()).toBe(400);
    const pageTwo = await read(pageOne.next_cursor);
    expect(pageTwo.items.map((issue: { key: string }) => issue.key)).toEqual([second.key]);
    expect(pageTwo.total).toBe(2);
    expect(pageTwo.next_cursor).toBeUndefined();
    expect(pageTwo.items[0].parent).toBeNull();
    const readChildren = async (parent: string, request = context.request) => {
      const response = await request.get("/api/v2/issues", {
        params: { parent, limit: 1, open: true, sort: "rank" },
      });
      expect(response.status()).toBe(200);
      return await response.json();
    };
    const missingParent = await readChildren("CC-9999");
    expect(missingParent).toEqual({ items: [], limit: 1, offset: 0, total: 0 });
    expect(await readChildren(hidden.key)).toEqual(missingParent);
    const owner = await asUser(browser, "alice");
    try {
      const visibleParent = await readChildren(hidden.key, owner.request);
      expect(visibleParent.items).toHaveLength(1);
      expect(visibleParent.items[0]).toMatchObject({ key: second.key, parent: hidden.key });
      expect(visibleParent.total).toBe(1);
    } finally {
      await owner.close();
    }
    const hiddenPage = await context.request.get("/api/v2/issues", {
      params: new URLSearchParams([
        ["project", "CC"],
        ["project", "DD"],
        ["open", "true"],
        ["sort", "rank"],
      ]),
    });
    expect(hiddenPage.status()).toBe(200);
    expect(await hiddenPage.json()).toMatchObject({ items: [], total: 0 });

    const page = await context.newPage();
    await page.goto("/");
    await page
      .getByRole("navigation", { name: "Navigation" })
      .getByRole("link", { name: /^Issues\b/ })
      .click();
    await expect(page).toHaveURL(/\/issues$/);
    const rows = page
      .getByRole("table", { name: "Issues across projects" })
      .locator('[data-list-part="issue-row"]');
    await expect(rows).toHaveCount(3);
    await expect(rows.nth(0)).toHaveAccessibleName(`${first.key} Visible first`);
    await expect(rows.nth(1)).toHaveAccessibleName(`${second.key} Visible second`);
    await expect(rows.nth(2)).toHaveAccessibleName(`${closed.key} Already closed`);
    await expect(page.getByRole("button", { name: "Show more" })).toHaveCount(0);
  } finally {
    await context.close();
  }
});

test("scrolling the ranked Issues list loads its next page from the server cursor", async ({
  page,
}) => {
  test.setTimeout(120_000);
  await createProject({ key: "AA", name: "Alpha" });
  for (let batch = 0; batch < 10; batch++) {
    await Promise.all(
      Array.from({ length: 10 }, (_, index) =>
        createIssue({ project: "AA", title: `Ranked issue ${batch * 10 + index + 1}` })
      )
    );
  }
  const last = await createIssue({ project: "AA", title: "Last ranked issue" });
  const reads: URL[] = [];
  page.on("request", (request) => {
    const url = new URL(request.url());
    if (request.method() === "GET" && url.pathname === "/api/v2/issues") reads.push(url);
  });
  await page.goto("/issues");
  await expect(page.getByText("Showing 100 of 101 issues in board order.")).toBeVisible();
  expect(reads).toHaveLength(1);
  const box = page.getByTestId("issues-across-scroll");
  await box.evaluate((element) => {
    element.scrollTop = element.scrollHeight;
  });
  await expect(page.getByText("101 issues in board order.", { exact: true })).toBeVisible();
  expect(reads).toHaveLength(2);
  expect(reads[1]?.searchParams.get("cursor")).toEqual(expect.any(String));
  expect(reads[1]?.searchParams.has("offset")).toBe(false);
  await box.evaluate((element) => {
    element.scrollTop = element.scrollHeight;
  });
  await expect(page.getByRole("row", { name: `${last.key} Last ranked issue` })).toBeVisible();

  const keys = new Set<string>();
  let cursor: string | undefined;
  for (const expectedLength of [40, 40, 21]) {
    const response = await page.request.get("/api/v2/issues", {
      params: { limit: 40, open: true, sort: "rank", ...(cursor === undefined ? {} : { cursor }) },
    });
    expect(response.status()).toBe(200);
    const result = await response.json();
    expect(result.items).toHaveLength(expectedLength);
    expect(result.total).toBe(101);
    for (const issue of result.items) keys.add(issue.key);
    cursor = result.next_cursor;
    if (expectedLength === 40) expect(cursor).toEqual(expect.any(String));
  }
  expect(cursor).toBeUndefined();
  expect(keys.size).toBe(101);
});
