/** @stack real Views, filters and hierarchy narrow the server's cross-project Issues list. */
import { createIssue, createProject, patchIssue } from "./api";
import { expect, test } from "./test";

test("Triage narrows the List and the address keeps the view across navigation", async ({
  page,
}) => {
  await createProject({ key: "AA", name: "Alpha" });
  await createProject({ key: "BB", name: "Beta" });
  const triage = await createIssue({ project: "AA", title: "Needs triage" });
  const todo = await createIssue({ project: "BB", title: "Ready to start" });
  await patchIssue(todo.key, { status: "todo" });
  await page.goto("/issues");
  const table = page.getByRole("table", { name: "Issues across projects" });
  const triageRow = table.getByRole("row", { name: `${triage.key} Needs triage` });
  const todoRow = table.getByRole("row", { name: `${todo.key} Ready to start` });
  await expect(triageRow).toBeVisible();
  await expect(todoRow).toBeVisible();

  const narrowed = page.waitForRequest((request) => {
    const url = new URL(request.url());
    return (
      url.pathname === "/api/v2/issues" && url.searchParams.getAll("status").includes("triage")
    );
  });
  await page.getByRole("button", { name: "Triage", exact: true }).click();
  await narrowed;
  await expect(page).toHaveURL(/\/issues\?view=triage$/);
  await expect(triageRow).toBeVisible();
  await expect(todoRow).toHaveCount(0);
  await page.reload();
  await expect(triageRow).toBeVisible();
  await expect(todoRow).toHaveCount(0);
  await page.goBack();
  await expect(todoRow).toBeVisible();
  await page.goForward();
  await expect(todoRow).toHaveCount(0);
});

test("a shared List link narrows by project, label and direct parent on the server", async ({
  page,
}) => {
  await createProject({ key: "AA", name: "Alpha" });
  await createProject({ key: "BB", name: "Beta" });
  const root = await createIssue({ project: "AA", title: "Root" });
  const wanted = await createIssue({
    project: "BB",
    title: "Selected child",
    labels: ["reviewable"],
    parent: root.key,
  });
  await createIssue({ project: "BB", title: "Other child", parent: root.key });
  await createIssue({
    project: "AA",
    title: "Child from another project",
    labels: ["reviewable"],
    parent: root.key,
  });
  await createIssue({
    project: "BB",
    title: "Grandchild",
    labels: ["reviewable"],
    parent: wanted.key,
  });

  await page.goto(`/issues?project=BB&label=reviewable&parent=${root.key}`);
  const rows = page
    .getByRole("table", { name: "Issues across projects" })
    .locator('[data-list-part="issue-row"]');
  await expect(rows).toHaveCount(1);
  await expect(rows.first()).toHaveAccessibleName(`${wanted.key} Selected child`);
});

test("Roots only and Whole subtree return different sets across project boundaries", async ({
  page,
}) => {
  await createProject({ key: "AA", name: "Alpha" });
  await createProject({ key: "BB", name: "Beta" });
  const root = await createIssue({ project: "AA", title: "Root" });
  const child = await createIssue({ project: "BB", title: "Child", parent: root.key });
  const grandchild = await createIssue({ project: "AA", title: "Grandchild", parent: child.key });
  await page.goto("/issues?roots=1");
  const table = page.getByRole("table", { name: "Issues across projects" });
  const rows = table.locator('[data-list-part="issue-row"]');
  await expect(rows).toHaveCount(1);
  await expect(table.getByRole("row", { name: `${root.key} Root` })).toBeVisible();

  await page.goto(`/issues?parent=${root.key}&subtree=1`);
  await expect(rows).toHaveCount(2);
  await expect(table.getByRole("row", { name: `${root.key} Root` })).toHaveCount(0);
  await expect(table.getByRole("row", { name: `${child.key} Child` })).toBeVisible();
  await expect(table.getByRole("row", { name: `${grandchild.key} Grandchild` })).toBeVisible();
});

test("Group by project gives interleaved ranked issues adjacent project groups", async ({
  page,
}) => {
  await createProject({ key: "AA", name: "Alpha" });
  await createProject({ key: "BB", name: "Beta" });
  const aFirst = await createIssue({ project: "AA", title: "Alpha first" });
  const bFirst = await createIssue({ project: "BB", title: "Beta first" });
  const aSecond = await createIssue({ project: "AA", title: "Alpha second" });
  const bSecond = await createIssue({ project: "BB", title: "Beta second" });
  const grouped = page.waitForResponse((response) => {
    const url = new URL(response.url());
    return url.pathname === "/api/v2/issues" && url.searchParams.get("group") === "project";
  });
  await page.goto("/issues?group=project");
  const response = await grouped;
  expect(response.status()).toBe(200);
  expect((await response.json()).items.map(({ key }: { key: string }) => key)).toEqual([
    aFirst.key,
    aSecond.key,
    bFirst.key,
    bSecond.key,
  ]);
  const rows = page
    .getByRole("table", { name: "Issues across projects" })
    .locator('[data-list-part="issue-row"]');
  await expect(rows.nth(0)).toHaveAccessibleName(`${aFirst.key} Alpha first`);
  await expect(rows.nth(1)).toHaveAccessibleName(`${aSecond.key} Alpha second`);
  await expect(rows.nth(2)).toHaveAccessibleName(`${bFirst.key} Beta first`);
  await expect(rows.nth(3)).toHaveAccessibleName(`${bSecond.key} Beta second`);
});
