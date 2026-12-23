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
    await expect(rows).toHaveCount(2);
    await expect(rows.nth(0)).toHaveAccessibleName(`${first.key} First on the board`);
    await expect(rows.nth(1)).toHaveAccessibleName(`${second.key} Second on the board`);
    await expect(rows.nth(0).getByRole("cell", { name: "BB", exact: true })).toBeVisible();
    await expect(rows.nth(1).getByRole("cell", { name: "AA", exact: true })).toBeVisible();
    expect(reads.map((url) => Object.fromEntries(url.searchParams))).toEqual([
      { limit: "100", open: "true", sort: "rank" },
    ]);
    await expect(table.getByRole("row", { name: `${closed.key} Closed issue` })).toHaveCount(0);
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
  const first = await createIssue({ project: "AA", title: "Visible first" });
  const second = await createIssue({ project: "BB", title: "Visible second" });
  const closed = await createIssue({ project: "AA", title: "Already closed" });
  await patchIssue(closed.key, { status: "done" });
  const hidden = await createIssue({ project: "CC", title: "Unseen private work" });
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
    const pageTwo = await read(pageOne.next_cursor);
    expect(pageTwo.items.map((issue: { key: string }) => issue.key)).toEqual([second.key]);
    expect(pageTwo.total).toBe(2);
    expect(pageTwo.next_cursor).toBeUndefined();

    const page = await context.newPage();
    await page.goto("/issues");
    const rows = page
      .getByRole("table", { name: "Issues across projects" })
      .locator('[data-list-part="issue-row"]');
    await expect(rows).toHaveCount(2);
    await expect(rows.nth(0)).toHaveAccessibleName(`${first.key} Visible first`);
    await expect(rows.nth(1)).toHaveAccessibleName(`${second.key} Visible second`);
    await expect(page.getByRole("button", { name: "Load more issues" })).toHaveCount(0);
  } finally {
    await context.close();
  }
});
